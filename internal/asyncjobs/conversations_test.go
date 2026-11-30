package asyncjobs

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestConversationLinksAndResumesEachAgent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "jobs.sqlite")
	m := openTestManager(t, path, time.Second)
	var cwd string
	submit := func(in ConversationSubmission) ConversationReceipt {
		t.Helper()
		receipt, err := m.SubmitConversation(t.Context(), in)
		if err != nil {
			t.Fatal(err)
		}
		return receipt
	}
	const content = "a synthetic turn stays off disk"
	start := ConversationSubmission{
		ConversationRequest: ConversationRequest{Action: "start", Name: "Fixture"},
		Agent:               "codex", Model: "codex-model", Backend: "codex-profile", RequestID: "start-1", WorkKey: "start",
		Run: func(_ context.Context, turn ConversationTurn) (ConversationAnswer, error) {
			if turn.ThreadID != "" || turn.Model != "codex-model" || !filepath.IsAbs(turn.WorkDir) {
				return ConversationAnswer{}, fmt.Errorf("unexpected first turn: %+v", turn)
			}
			cwd = turn.WorkDir
			return ConversationAnswer{ThreadID: "codex-thread", Text: content}, nil
		},
	}
	first := submit(start)
	if retry := submit(start); retry != first {
		t.Fatalf("exact retry = %v, want %v", retry, first)
	}
	if job := awaitStatus(t, m, first.JobID, Succeeded); job.Result == nil || *job.Result != content {
		t.Fatal("first turn result was missing")
	}
	add := ConversationSubmission{
		ConversationRequest: ConversationRequest{Action: "add_agent", ID: first.ConversationID},
		Agent:               "claude", Model: "claude-model", Backend: "claude-profile", RequestID: "add-1", WorkKey: "add",
		ContainerDir: "/tmp",
		Run: func(_ context.Context, turn ConversationTurn) (ConversationAnswer, error) {
			if turn.ThreadID != "" || turn.Model != "claude-model" || turn.WorkDir != "/tmp" {
				return ConversationAnswer{}, fmt.Errorf("unexpected second agent turn: %+v", turn)
			}
			return ConversationAnswer{ThreadID: "claude-thread", Text: "separate history"}, nil
		},
	}
	second := submit(add)
	awaitStatus(t, m, second.JobID, Succeeded)
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	m = openTestManager(t, path, time.Second)
	prior, err := m.Get(t.Context(), first.JobID)
	if err != nil || prior.Result != nil || prior.ConversationID != first.ConversationID {
		t.Fatalf("reopened job = %+v, error = %v", prior, err)
	}
	list, err := m.ListConversations(t.Context())
	if err != nil || len(list) != 1 || !reflect.DeepEqual(list[0].Agents, []string{"claude", "codex"}) {
		t.Fatalf("conversation list = %+v, error = %v", list, err)
	}
	for _, agent := range []struct{ name, thread, model, dir string }{
		{"codex", "codex-thread", "codex-model", cwd},
		{"claude", "claude-thread", "claude-model", "/tmp"},
	} {
		resume := ConversationSubmission{
			ConversationRequest: ConversationRequest{Action: "resume", ID: first.ConversationID},
			Agent:               agent.name, Backend: agent.name + "-profile", RequestID: agent.name + "-resume", WorkKey: agent.name + "-resume",
			Run: func(_ context.Context, turn ConversationTurn) (ConversationAnswer, error) {
				if turn.ThreadID != agent.thread || turn.Model != agent.model || turn.WorkDir != agent.dir {
					return ConversationAnswer{}, fmt.Errorf("unexpected resumed turn: %+v", turn)
				}
				return ConversationAnswer{ThreadID: turn.ThreadID, Text: "resumed"}, nil
			},
		}
		if agent.name == "claude" {
			resume.ContainerDir = "/tmp"
		}
		job := submit(resume)
		awaitStatus(t, m, job.JobID, Succeeded)
	}
	detached, err := m.DetachConversation(t.Context(), first.ConversationID)
	if err != nil || !detached.AgentHistoryRetained || !reflect.DeepEqual(detached.DetachedAgents, []string{"claude", "codex"}) {
		t.Fatalf("detach = %+v, error = %v", detached, err)
	}
	if _, err := m.SubmitConversation(t.Context(), add); !errors.Is(err, ErrConversationNotFound) {
		t.Fatalf("retry after detach = %v", err)
	}
	if list, err := m.ListConversations(t.Context()); err != nil || len(list) != 0 {
		t.Fatalf("list after detach = %+v, error = %v", list, err)
	}
}

func TestConversationSerializesTurnsAndRejectsReplacementHistory(t *testing.T) {
	m := openTestManager(t, filepath.Join(t.TempDir(), "jobs.sqlite"), 2*time.Second)
	ctx := t.Context()
	started := make(chan struct{})
	release := make(chan struct{})
	defer close(release)
	input := ConversationSubmission{
		ConversationRequest: ConversationRequest{Action: "start"},
		Agent:               "codex", Model: "model", Backend: "profile", RequestID: "start", WorkKey: "start",
		Run: func(ctx context.Context, _ ConversationTurn) (ConversationAnswer, error) {
			close(started)
			select {
			case <-release:
				return ConversationAnswer{ThreadID: "first", Text: "answer"}, nil
			case <-ctx.Done():
				return ConversationAnswer{}, ctx.Err()
			}
		},
	}
	receipt, err := m.SubmitConversation(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	<-started
	resume := input
	resume.ConversationRequest = ConversationRequest{Action: "resume", ID: receipt.ConversationID}
	resume.RequestID, resume.WorkKey = "resume", "resume"
	if _, err := m.SubmitConversation(ctx, resume); !errors.Is(err, ErrSessionBusy) {
		t.Fatalf("overlapping turn = %v", err)
	}
	if _, err := m.DetachConversation(ctx, receipt.ConversationID); !errors.Is(err, ErrSessionBusy) {
		t.Fatalf("overlapping detach = %v", err)
	}
	// Let the first turn finish without closing the deferred cleanup channel.
	release <- struct{}{}
	awaitStatus(t, m, receipt.JobID, Succeeded)
	resume.Run = func(context.Context, ConversationTurn) (ConversationAnswer, error) {
		return ConversationAnswer{ThreadID: "different", Text: "must not replace the original"}, nil
	}
	job, err := m.SubmitConversation(ctx, resume)
	if err != nil {
		t.Fatal(err)
	}
	failed := awaitStatus(t, m, job.JobID, Failed)
	if failed.Result != nil || failed.FailureCode != ErrConversationHistory.Error() {
		t.Fatalf("replacement thread should fail: %+v", failed)
	}
}

func TestConversationRejectsChangedWorkspaceOrProfile(t *testing.T) {
	m := openTestManager(t, filepath.Join(t.TempDir(), "jobs.sqlite"), time.Second)
	ctx := t.Context()
	in := ConversationSubmission{
		ConversationRequest: ConversationRequest{Action: "start", Workspace: "drafts"},
		Agent:               "codex", Model: "model", Backend: "profile", RequestID: "start", WorkKey: "start",
		Run: func(context.Context, ConversationTurn) (ConversationAnswer, error) {
			return ConversationAnswer{ThreadID: "agent-thread", Text: "answer"}, nil
		},
	}
	if _, err := m.SubmitConversation(ctx, in); !errors.Is(err, ErrConversationWorkspace) {
		t.Fatalf("unregistered workspace = %v", err)
	}
	dir := t.TempDir()
	in.Workspaces = map[string]string{"drafts": dir}
	receipt, err := m.SubmitConversation(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	awaitStatus(t, m, receipt.JobID, Succeeded)
	in.ConversationRequest = ConversationRequest{Action: "resume", ID: receipt.ConversationID}
	in.RequestID, in.WorkKey = "resume", "resume"
	in.Workspaces["drafts"] = t.TempDir()
	if _, err := m.SubmitConversation(ctx, in); !errors.Is(err, ErrConversationWorkspace) {
		t.Fatalf("moved workspace = %v", err)
	}
	in.Workspaces["drafts"] = dir
	in.Backend = "other-profile"
	if _, err := m.SubmitConversation(ctx, in); !errors.Is(err, ErrConversationBackend) {
		t.Fatalf("changed profile = %v", err)
	}
}

func TestConversationWithUnconfirmedWorkerStaysBlocked(t *testing.T) {
	for _, scenario := range []string{"stop failure", "previous Hub left a running job"} {
		t.Run(scenario, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "jobs.sqlite")
			m := openTestManager(t, path, time.Second)
			ctx := t.Context()
			answer := func(context.Context, ConversationTurn) (ConversationAnswer, error) {
				return ConversationAnswer{ThreadID: "thread", Text: "answer"}, nil
			}
			start := ConversationSubmission{
				ConversationRequest: ConversationRequest{Action: "start"},
				RequestID:           "first", WorkKey: "first", Agent: "codex", Backend: "profile", Model: "model", Run: answer,
			}
			receipt, err := m.SubmitConversation(ctx, start)
			if err != nil {
				t.Fatal(err)
			}
			awaitStatus(t, m, receipt.JobID, Succeeded)
			resume := start
			resume.ConversationRequest = ConversationRequest{Action: "resume", ID: receipt.ConversationID}
			resume.RequestID, resume.WorkKey = "resume", "resume"
			if scenario == "stop failure" {
				resume.Run = func(context.Context, ConversationTurn) (ConversationAnswer, error) {
					return ConversationAnswer{}, ErrStopUnconfirmed
				}
			}
			turn, err := m.SubmitConversation(ctx, resume)
			if err != nil {
				t.Fatal(err)
			}
			assertBlocked := func() {
				t.Helper()
				resume.RequestID, resume.WorkKey, resume.Run = "try-again", "try-again", answer
				if _, err := m.SubmitConversation(ctx, resume); !errors.Is(err, ErrConversationStopUnconfirmed) {
					t.Fatalf("resume with an unconfirmed worker = %v", err)
				}
				add := resume
				add.Action, add.Agent, add.RequestID, add.WorkKey = "add_agent", "claude", "add-agent", "add-agent"
				if _, err := m.SubmitConversation(ctx, add); !errors.Is(err, ErrConversationStopUnconfirmed) {
					t.Fatalf("link agent with an unconfirmed worker = %v", err)
				}
			}
			wantStatus := Failed
			if scenario == "stop failure" {
				awaitStatus(t, m, turn.JobID, Failed)
				assertBlocked()
			} else {
				wantStatus = Interrupted
				awaitStatus(t, m, turn.JobID, Succeeded)
				// Reproduce a persisted running row left by an abrupt exit, with no live fixture goroutine.
				if _, err := m.store.conn.ExecContext(ctx, `UPDATE delegate_jobs SET status='running', finished_at=NULL WHERE id=?`, turn.JobID); err != nil {
					t.Fatal(err)
				}
			}
			if err := m.Close(); err != nil {
				t.Fatal(err)
			}
			m = openTestManager(t, path, time.Second)
			job := awaitStatus(t, m, turn.JobID, wantStatus)
			if job.FailureCode != ErrConversationStopUnconfirmed.Error() || job.Result != nil {
				t.Fatalf("job after restart = %+v", job)
			}
			assertBlocked()

			start.RequestID, start.WorkKey = "other", "other"
			other, err := m.SubmitConversation(ctx, start)
			if err != nil {
				t.Fatal(err)
			}
			awaitStatus(t, m, other.JobID, Succeeded)
			if detached, err := m.DetachConversation(ctx, receipt.ConversationID); err != nil || !detached.AgentHistoryRetained {
				t.Fatalf("detach blocked conversation = %+v, %v", detached, err)
			}
		})
	}
}

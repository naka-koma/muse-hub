package asyncjobs

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestSessionSummaryFreezesSourceAndLeavesItResumable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "jobs.sqlite")
	m := openTestManager(t, path, time.Second)
	ctx := t.Context()
	turn := ConversationSubmission{
		ConversationRequest: ConversationRequest{Action: "start"},
		RequestID:           "start", WorkKey: "start", Agent: "codex", Backend: "profile", Model: "model",
		Run: func(context.Context, ConversationTurn) (ConversationAnswer, error) {
			return ConversationAnswer{ThreadID: "source", Text: "answer"}, nil
		},
	}
	start, err := m.SubmitConversation(ctx, turn)
	if err != nil {
		t.Fatal(err)
	}
	awaitStatus(t, m, start.JobID, Succeeded)
	started, release := make(chan struct{}), make(chan struct{})
	summary := SummarySubmission{RequestID: "summary", SessionID: start.ConversationID, Backend: "profile",
		Run: func(ctx context.Context, thread, model string, scope SessionSummaryScope) (SessionSummaryResult, error) {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
				return SessionSummaryResult{}, ctx.Err()
			}
			if thread != "source" || model != "model" || scope.SessionID != start.ConversationID {
				return SessionSummaryResult{}, ErrSummaryHistory
			}
			return SessionSummaryResult{}, ErrSummaryFormat
		},
	}
	id, err := m.SubmitSessionSummary(ctx, summary)
	if err != nil {
		t.Fatal(err)
	}
	<-started
	if repeat, err := m.SubmitSessionSummary(ctx, summary); err != nil || repeat != id {
		t.Fatalf("retry = %q, %v", repeat, err)
	}
	turn.RequestID, turn.WorkKey = "resume", "resume"
	turn.ConversationRequest = ConversationRequest{Action: "resume", ID: start.ConversationID}
	if _, err := m.SubmitConversation(ctx, turn); !errors.Is(err, ErrSessionBusy) {
		t.Fatalf("concurrent turn = %v", err)
	}
	close(release)
	if job := awaitStatus(t, m, id, Failed); job.FailureCode != ErrSummaryFormat.Error() || !job.SummaryJob {
		t.Fatalf("failed summary = %+v", job)
	}
	// A crash during an isolated summary must not quarantine the source conversation.
	if _, err := m.store.conn.ExecContext(ctx, `UPDATE delegate_jobs SET status='running',finished_at=NULL WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	m = openTestManager(t, path, time.Second)
	awaitStatus(t, m, id, Interrupted)
	resumed, err := m.SubmitConversation(ctx, turn)
	if err != nil {
		t.Fatal(err)
	}
	awaitStatus(t, m, resumed.JobID, Succeeded)
}

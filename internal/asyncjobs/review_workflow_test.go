package asyncjobs

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestCancelWorkflowStopsChildAndProtectsOwnedConversation(t *testing.T) {
	m := openTestManager(t, filepath.Join(t.TempDir(), "jobs.sqlite"), 5*time.Second)
	receipts := make(chan ConversationReceipt, 1)
	input := ConversationSubmission{ConversationRequest: ConversationRequest{Action: "start"},
		RequestID: "child-start", WorkKey: "child-start", Agent: "codex", Backend: "profile", Model: "model",
		Run: func(context.Context, ConversationTurn) (ConversationAnswer, error) {
			return ConversationAnswer{ThreadID: "fixture", Text: "draft"}, nil
		}}
	parent, err := m.SubmitReviewWorkflow(t.Context(), "workflow", "workflow", func(ctx context.Context, id string) (string, error) {
		start := input
		start.ParentJobID = id
		child, err := m.SubmitConversation(ctx, start)
		if err != nil {
			return "", err
		}
		if _, err := m.AwaitWorkflowChild(ctx, child.JobID); err != nil {
			return "", err
		}
		receipts <- child
		next := start
		next.RequestID, next.WorkKey = "child-next", "child-next"
		next.ConversationRequest = ConversationRequest{Action: "resume", ID: child.ConversationID}
		next.Run = func(ctx context.Context, _ ConversationTurn) (ConversationAnswer, error) {
			<-ctx.Done()
			return ConversationAnswer{}, ctx.Err()
		}
		receipt, err := m.SubmitConversation(ctx, next)
		if err != nil {
			return "", err
		}
		receipts <- receipt
		_, err = m.AwaitWorkflowChild(ctx, receipt.JobID)
		return "", err
	})
	if err != nil {
		t.Fatal(err)
	}
	wait := func() ConversationReceipt {
		t.Helper()
		select {
		case child := <-receipts:
			return child
		case <-time.After(3 * time.Second):
			t.Fatal("child not started")
			return ConversationReceipt{}
		}
	}
	first, second := wait(), wait()
	if _, err := m.DetachConversation(t.Context(), first.ConversationID); !errors.Is(err, ErrSessionBusy) {
		t.Fatalf("detach owned conversation = %v", err)
	}
	job, err := m.Cancel(t.Context(), parent)
	if err != nil || job.Status != Cancelled {
		t.Fatalf("parent = %+v, %v", job, err)
	}
	child, err := m.Get(t.Context(), second.JobID)
	if err != nil || child.Status != Cancelled || child.ParentJobID != parent {
		t.Fatalf("child = %+v, %v", child, err)
	}
}

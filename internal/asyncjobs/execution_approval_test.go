package asyncjobs

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestExecutionApprovalLifecycle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "jobs.sqlite")
	m := openTestManager(t, path, time.Second)
	var executions atomic.Int32
	start := func(request string) (string, ExecutionDecision) {
		t.Helper()
		id := submit(t, m, Submission{RequestID: request, WorkKey: request, Unverified: true, ApprovalGate: true, Run: func(ctx context.Context) (string, error) {
			if err := AwaitExecutionApproval(ctx, "produce_text", "approved fixture"); err != nil {
				return "", err
			}
			executions.Add(1)
			return "5", nil
		}})
		job := awaitStatus(t, m, id, AwaitingApproval)
		if job.Approval == nil || job.Approval.Plan != "approved fixture" || len(job.Approval.Digest) != 64 || job.Result != nil {
			t.Fatalf("pending job = %+v", job)
		}
		return id, ExecutionDecision{JobID: id, ID: job.Approval.ID}
	}

	first, approval := start("approve")
	if executions.Load() != 0 {
		t.Fatal("executed before approval")
	}
	approval.Decision = "approve"
	stale := approval
	stale.ID = "00000000000000000000000000000000"
	if _, err := m.ResolveExecutionApproval(t.Context(), stale); !errors.Is(err, ErrApprovalUnavailable) {
		t.Fatalf("stale approval = %v", err)
	}
	for i := 0; i < 2; i++ {
		if _, err := m.ResolveExecutionApproval(t.Context(), approval); err != nil {
			t.Fatal(err)
		}
	}
	awaitStatus(t, m, first, Succeeded)
	approval.Decision = "reject"
	if _, err := m.ResolveExecutionApproval(t.Context(), approval); !errors.Is(err, ErrApprovalConflict) {
		t.Fatalf("conflicting decision = %v", err)
	}
	second, rejection := start("reject")
	rejection.Decision = "reject"
	if _, err := m.ResolveExecutionApproval(t.Context(), rejection); err != nil {
		t.Fatal(err)
	}
	awaitStatus(t, m, second, Cancelled)
	third, cancelled := start("cancel")
	if _, err := m.Cancel(t.Context(), third); err != nil {
		t.Fatal(err)
	}
	cancelled.Decision = "approve"
	if _, err := m.ResolveExecutionApproval(t.Context(), cancelled); !errors.Is(err, ErrApprovalUnavailable) {
		t.Fatalf("cancelled approval = %v", err)
	}
	fourth, interrupted := start("interrupt")
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	m = openTestManager(t, path, time.Second)
	awaitStatus(t, m, fourth, Interrupted)
	interrupted.Decision = "approve"
	if _, err := m.ResolveExecutionApproval(t.Context(), interrupted); !errors.Is(err, ErrApprovalUnavailable) {
		t.Fatalf("approval after restart = %v", err)
	}
	if executions.Load() != 1 {
		t.Fatalf("execution count = %d", executions.Load())
	}
}

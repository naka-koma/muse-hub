package asyncjobs

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

func TestProgressCursorRetentionAndJobIsolation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "jobs.sqlite")
	m := openTestManager(t, path, 5*time.Second)
	started := make(chan struct{})
	first := submit(t, m, Submission{RequestID: "first", Session: "shared", WorkKey: "first", Agent: "codex",
		Run: func(ctx context.Context) (string, error) {
			for i := 0; i <= MaxProgressPage; i++ {
				ReportProgress(ctx, fmt.Sprintf("message %d", i))
			}
			close(started)
			<-ctx.Done()
			return "", ctx.Err()
		},
	})
	<-started
	one, err := m.ReadProgress(t.Context(), first, 0, 1)
	if err != nil || one.Status != Running || !one.HasMore || !one.Truncated || len(one.Events) != 1 || one.Events[0].Text != "queued" {
		t.Fatalf("first progress page = %+v, %v", one, err)
	}
	two, err := m.ReadProgress(t.Context(), first, one.NextCursor, 2)
	if err != nil || len(two.Events) != 2 || two.Events[0].Text != "running" || two.Events[1].Text != "message 1" {
		t.Fatalf("second progress page = %+v, %v", two, err)
	}
	if _, err := m.ReadProgress(t.Context(), first, 999, 1); !errors.Is(err, ErrProgressCursor) {
		t.Fatalf("future cursor = %v", err)
	}
	if job, err := m.Cancel(t.Context(), first); err != nil || job.Status != Cancelled {
		t.Fatalf("cancellation = %+v, %v", job, err)
	}
	second := submit(t, m, Submission{RequestID: "second", Session: "shared", WorkKey: "second",
		Run: func(context.Context) (string, error) { return "final only", nil },
	})
	awaitStatus(t, m, second, Succeeded)
	page, err := m.ReadProgress(t.Context(), second, 0, 0)
	if err != nil || page.Truncated || page.OutputMode != "status_only" || len(page.Events) != 3 || page.Events[2].Text != "succeeded" {
		t.Fatalf("independent job = %+v, %v", page, err)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	m = openTestManager(t, path, time.Second)
	page, err = m.ReadProgress(t.Context(), first, two.NextCursor, 0)
	if err != nil || !page.Truncated || page.HasMore || len(page.Events) != 1 || page.Events[0].Text != "cancelled" {
		t.Fatalf("progress after restart = %+v, %v", page, err)
	}
}

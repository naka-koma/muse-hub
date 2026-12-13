package localops

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"github.com/nakakoma/muse-hub/internal/asyncjobs"
)

type result struct {
	Queued   *int   `json:"queued"`
	Running  *int   `json:"running"`
	Decision string `json:"decision"`
}

// The only implementation lives in tests. A future trusted supervisor must
// retain the previous release and consume the same verified bytes at switch.
type executor interface {
	approvedCandidate() ([]byte, [32]byte, bool)
	switchHub([]byte) error
	healthy() bool
	restoreHub() error
}
type controller struct {
	jobs     *asyncjobs.Manager
	executor executor
}

func (c controller) operate(ctx context.Context, action string) result {
	if c.jobs == nil {
		return result{Decision: "unknown"}
	}
	decision := "executor_disabled"
	var apply func() error
	if action != "status" {
		apply = func() error {
			if c.executor == nil {
				return nil
			}
			candidate, approved, ok := c.executor.approvedCandidate()
			candidate = bytes.Clone(candidate)
			if !ok || len(candidate) == 0 || sha256.Sum256(candidate) != approved {
				decision = "release_rejected"
				return nil
			}
			if action == "preview" {
				decision = "eligible"
				return nil
			}
			if err := c.executor.switchHub(candidate); err == nil && c.executor.healthy() {
				decision = "updated"
				return nil
			}
			decision = "recovery_failed"
			if c.executor.restoreHub() == nil && c.executor.healthy() {
				decision = "rolled_back"
				return nil
			}
			return asyncjobs.ErrMaintenanceRecovery
		}
	}
	q, r, err := c.jobs.InspectIdle(ctx, apply)
	switch {
	case errors.Is(err, asyncjobs.ErrMaintenanceBusy):
		decision = "busy"
	case errors.Is(err, asyncjobs.ErrMaintenanceRecovery):
		decision = "recovery_failed"
	case err != nil:
		return result{Decision: "unknown"}
	case q+r > 0:
		decision = "busy"
	case action == "status" && c.executor != nil:
		decision = "preview_required"
	}
	return result{&q, &r, decision}
}

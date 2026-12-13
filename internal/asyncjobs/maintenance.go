package asyncjobs

import (
	"context"
	"errors"
)

var ErrMaintenanceRecovery = errors.New("maintenance_recovery_failed")
var ErrMaintenanceBusy = errors.New("maintenance_busy")

// InspectIdle samples every durable job under the admission lock. When fn is
// supplied it reserves an empty queue before releasing the lock. No new work
// can enter either the image or delegation queue until fn returns.
func (m *Manager) InspectIdle(ctx context.Context, fn func() error) (queued, running int, err error) {
	m.mu.Lock()
	if m.closed || m.fault || m.stopUnknown {
		m.mu.Unlock()
		return 0, 0, ErrUnavailable
	}
	var unknown int
	err = m.store.conn.QueryRowContext(ctx, `SELECT
 (SELECT count(*) FROM delegate_jobs WHERE status='queued')+(SELECT count(*) FROM image_jobs WHERE status='queued'),
 (SELECT count(*) FROM delegate_jobs WHERE status='running')+(SELECT count(*) FROM image_jobs WHERE status='running'),
 EXISTS(SELECT 1 FROM delegate_jobs WHERE status='interrupted' OR failure_code='conversation_stop_unconfirmed') OR
 EXISTS(SELECT 1 FROM image_jobs WHERE status NOT IN ('queued','running','succeeded','failed'))`).Scan(&queued, &running, &unknown)
	if err != nil || unknown != 0 || len(m.active) > queued+running {
		m.mu.Unlock()
		return 0, 0, ErrUnavailable
	}
	if m.maintenance || (fn != nil && queued+running != 0) {
		m.mu.Unlock()
		return queued, running, ErrMaintenanceBusy
	}
	if fn == nil {
		m.mu.Unlock()
		return queued, running, nil
	}
	m.maintenance = true
	m.mu.Unlock()
	defer func() { m.mu.Lock(); m.maintenance = errors.Is(err, ErrMaintenanceRecovery); m.mu.Unlock() }()
	return queued, running, fn()
}

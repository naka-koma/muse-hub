package asyncjobs

import (
	"context"
	"crypto/sha256"
	"errors"
	"time"
)

func (m *Manager) SubmitReviewWorkflow(ctx context.Context, requestID, workKey string, run func(context.Context, string) (string, error)) (string, error) {
	if !idPattern.MatchString(requestID) || workKey == "" || run == nil {
		return "", ErrInvalidInput
	}
	key := sha256.Sum256([]byte(requestID))
	fingerprint := sha256.Sum256([]byte("review-workflow-v1\x00" + workKey))
	m.mu.Lock()
	defer m.mu.Unlock()
	if prior, err := m.findRetry(ctx, key, fingerprint); prior != "" || err != nil {
		return prior, err
	}
	for _, job := range m.active {
		if job.workflow {
			return "", ErrAtCapacity
		}
	}
	if err := m.checkCapacity(""); err != nil {
		return "", err
	}
	id, err := newID()
	if err != nil {
		return "", err
	}
	if _, err := m.store.conn.ExecContext(ctx, `INSERT INTO delegate_jobs
		(id,request_key,fingerprint,status,created_at,unverified,review_workflow)
		VALUES (?,?,?,'queued',?,1,1)`, id, key[:], fingerprint[:], m.now().UnixMilli()); err != nil {
		return "", ErrUnavailable
	}
	m.startJob(id, &activeJob{workflow: true, workflowSessions: make(map[string]struct{})}, func(ctx context.Context) (string, error) { return run(ctx, id) })
	return id, nil
}

// workflowOwnsSession must be called with the manager locked.
func (m *Manager) workflowOwnsSession(sessionID, owner string) bool {
	for id, job := range m.active {
		if _, ok := job.workflowSessions[sessionID]; ok && id != owner {
			return true
		}
	}
	return false
}

func (m *Manager) SaveWorkflowResult(ctx context.Context, id, result string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if job := m.active[id]; job == nil || !job.workflow {
		return ErrNotFound
	}
	tx, err := m.store.conn.BeginTx(ctx, nil)
	if err != nil {
		return ErrUnavailable
	}
	defer tx.Rollback()
	if err := bufferConversationResult(ctx, tx, id, result); err != nil {
		return ErrUnavailable
	}
	if err := tx.Commit(); err != nil {
		return ErrUnavailable
	}
	return nil
}

func (m *Manager) AwaitWorkflowChild(ctx context.Context, id string) (Snapshot, error) {
	m.mu.Lock()
	job := m.active[id]
	m.mu.Unlock()
	if job != nil {
		select {
		case <-job.done:
		case <-ctx.Done():
			wait, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			if child, err := m.Cancel(wait, id); err != nil || child.FailureCode == ErrConversationStopUnconfirmed.Error() {
				return Snapshot{}, ErrStopUnconfirmed
			}
			return Snapshot{}, ctx.Err()
		}
	}
	child, err := m.Get(ctx, id)
	if child.FailureCode == ErrConversationStopUnconfirmed.Error() {
		return child, ErrStopUnconfirmed
	}
	return child, err
}

func (s *store) finishWorkflow(ctx context.Context, id string, state Status, cause error, result string, now time.Time) error {
	var failure string
	if errors.Is(cause, ErrStopUnconfirmed) {
		failure = ErrCancelWait.Error()
	}
	tx, err := s.conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE delegate_jobs SET status=?,finished_at=?,failure_code=? WHERE id=?`, state, now.UnixMilli(), failure, id); err != nil {
		return err
	}
	if result != "" {
		if err := bufferConversationResult(ctx, tx, id, result); err != nil {
			return err
		}
	}
	return tx.Commit()
}

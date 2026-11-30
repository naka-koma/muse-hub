package asyncjobs

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"strings"
	"time"
)

const approvalWindow = 5 * time.Minute

var (
	ErrApprovalUnavailable = errors.New("approval_not_pending")
	ErrApprovalConflict    = errors.New("approval_decision_conflict")
	errApprovalRejected    = errors.New("approval_rejected")
	errApprovalExpired     = errors.New("approval_expired")
)

type ExecutionApproval struct {
	ID        string    `json:"approval_id"`
	Operation string    `json:"operation"`
	Plan      string    `json:"plan"`
	Digest    string    `json:"digest"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

type ExecutionDecision struct {
	JobID    string `json:"job_id"`
	ID       string `json:"approval_id"`
	Decision string `json:"decision"`
	Comment  string `json:"comment,omitempty"`
}

type pendingExecutionApproval struct {
	ExecutionApproval
	resolved chan struct{}
	decision string
}

type executionGateKey struct{}
type executionGate struct {
	manager *Manager
	id      string
}

func ExecutionTurnContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if gate, ok := ctx.Value(executionGateKey{}).(*executionGate); ok {
		return context.WithTimeout(ctx, gate.manager.timeout)
	}
	return context.WithCancel(ctx)
}

func AwaitExecutionApproval(ctx context.Context, operation, plan string) error {
	gate, ok := ctx.Value(executionGateKey{}).(*executionGate)
	if !ok || operation != "produce_text" || strings.TrimSpace(plan) == "" || len(plan) > 4096 {
		return ErrInvalidInput
	}
	approval, err := gate.manager.openApproval(ctx, gate.id, operation, plan)
	if err != nil {
		return err
	}
	timer := time.NewTimer(approvalWindow)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
	case <-approval.resolved:
	}
	gate.manager.mu.Lock()
	defer gate.manager.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	switch approval.decision {
	case "approve":
		return nil
	case "reject":
		return errApprovalRejected
	case "pending", "expired":
		return errApprovalExpired
	default:
		return ErrApprovalUnavailable
	}
}

func (m *Manager) openApproval(ctx context.Context, jobID, operation, plan string) (*pendingExecutionApproval, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	job := m.active[jobID]
	if job == nil || !job.gated || job.approval != nil || ctx.Err() != nil || m.fault {
		return nil, ErrApprovalUnavailable
	}
	id, err := newID()
	if err != nil {
		return nil, err
	}
	digest := sha256.Sum256([]byte(operation + "\x00" + plan))
	now := m.now().UTC()
	a := &pendingExecutionApproval{ExecutionApproval: ExecutionApproval{
		ID: id, Operation: operation, Plan: plan, Digest: hex.EncodeToString(digest[:]), CreatedAt: now, ExpiresAt: now.Add(approvalWindow),
	}, resolved: make(chan struct{}), decision: "pending"}
	if _, err := m.store.conn.ExecContext(ctx, `INSERT INTO execution_approvals(job_id,id,operation,digest,created_at,expires_at,decision)
		VALUES (?,?,?,?,?,?,'pending')`, jobID, id, operation, a.Digest, now.UnixMilli(), a.ExpiresAt.UnixMilli()); err != nil {
		return nil, ErrUnavailable
	}
	job.approval = a
	return a, nil
}

func (m *Manager) ResolveExecutionApproval(ctx context.Context, input ExecutionDecision) (ExecutionDecision, error) {
	if !isHex(input.JobID, 32) || !isHex(input.ID, 32) || (input.Decision != "approve" && input.Decision != "reject") || len(input.Comment) > 512 {
		return ExecutionDecision{}, ErrInvalidInput
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.ready(ctx); err != nil {
		return ExecutionDecision{}, err
	}
	var decision, comment string
	err := m.store.conn.QueryRowContext(ctx, `SELECT decision,comment FROM execution_approvals WHERE job_id=? AND id=?`, input.JobID, input.ID).Scan(&decision, &comment)
	if errors.Is(err, sql.ErrNoRows) {
		return ExecutionDecision{}, ErrApprovalUnavailable
	}
	if err != nil {
		return ExecutionDecision{}, ErrUnavailable
	}
	if decision == "approve" || decision == "reject" {
		if decision != input.Decision || comment != input.Comment {
			return ExecutionDecision{}, ErrApprovalConflict
		}
		return input, nil
	}
	job := m.active[input.JobID]
	if decision != "pending" || job == nil || job.ctx.Err() != nil || job.approval == nil || !m.now().Before(job.approval.ExpiresAt) {
		return ExecutionDecision{}, ErrApprovalUnavailable
	}
	if _, err := m.store.conn.ExecContext(ctx, `UPDATE execution_approvals SET decision=?,comment=? WHERE id=? AND decision='pending'`, input.Decision, input.Comment, input.ID); err != nil {
		return ExecutionDecision{}, ErrUnavailable
	}
	job.approval.decision = input.Decision
	close(job.approval.resolved)
	return input, nil
}

// setApprovalDecision closes a still-pending approval when its job ends.
func (m *Manager) setApprovalDecision(ctx context.Context, a *pendingExecutionApproval, decision string) error {
	if _, err := m.store.conn.ExecContext(ctx, `UPDATE execution_approvals SET decision=? WHERE id=? AND decision='pending'`, decision, a.ID); err != nil {
		return err
	}
	a.decision = decision
	close(a.resolved)
	return nil
}

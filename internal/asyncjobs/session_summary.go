package asyncjobs

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

var (
	ErrSummaryAgent       = errors.New("summary_agent_unsupported")
	ErrSummaryEmpty       = errors.New("summary_history_empty")
	ErrSummaryHistory     = errors.New("summary_history_unavailable")
	ErrSummaryHistorySize = errors.New("summary_history_too_large")
	ErrSummaryFormat      = errors.New("summary_invalid_format")
)

type SessionSummaryScope struct {
	SessionID string    `json:"session_id"`
	Agent     string    `json:"agent"`
	Turns     int       `json:"completed_turns"`
	AsOf      time.Time `json:"as_of"`
}

type SessionSummaryResult struct {
	Scope SessionSummaryScope `json:"scope"`
	Text  string              `json:"text"`
}

type HistoryMessage struct {
	Role string `json:"role"`
	Text string `json:"text"`
}

type SessionHistory struct {
	Messages []HistoryMessage
	Turns    int
}

const MaxSummaryHistoryBytes = 64 * 1024

type SummarySubmission struct {
	RequestID, SessionID, Agent, Backend string
	ArtifactOwner                        string
	Run                                  func(ctx context.Context, threadID, model string, scope SessionSummaryScope) (SessionSummaryResult, error)
}

func (m *Manager) SubmitSessionSummary(ctx context.Context, in SummarySubmission) (string, error) {
	if !isHex(in.SessionID, 32) || (in.RequestID != "" && !idPattern.MatchString(in.RequestID)) || in.Run == nil {
		return "", ErrInvalidInput
	}
	if in.Agent != "" && in.Agent != "codex" {
		return "", ErrSummaryAgent
	}
	if in.RequestID == "" {
		id, err := newID()
		if err != nil {
			return "", err
		}
		in.RequestID = id
	}
	key := sha256.Sum256([]byte(in.RequestID))
	workKey := "session-summary-v1\x00" + in.SessionID + "\x00" + in.Agent
	if in.ArtifactOwner != "" {
		workKey += "\x00" + in.ArtifactOwner
	}
	fingerprint := sha256.Sum256([]byte(workKey))
	m.mu.Lock()
	defer m.mu.Unlock()
	if prior, err := m.findRetry(ctx, key, fingerprint); prior != "" || err != nil {
		return prior, err
	}
	if err := m.checkCapacity(in.SessionID); err != nil {
		return "", err
	}
	if m.workflowOwnsSession(in.SessionID, "") {
		return "", ErrSessionBusy
	}
	var blocked bool
	var count int
	var owner string
	err := m.store.conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM conversation_stop_blocks WHERE conversation_id=c.id),
		(SELECT COUNT(*) FROM conversation_agents WHERE conversation_id=c.id),
		COALESCE((SELECT owner FROM conversation_artifact_owners WHERE conversation_id=c.id),'') FROM conversations c WHERE id=?`, in.SessionID).Scan(&blocked, &count, &owner)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrConversationNotFound
	}
	if err != nil {
		return "", ErrUnavailable
	}
	if blocked {
		return "", ErrConversationStopUnconfirmed
	}
	if owner != "" && owner != in.ArtifactOwner {
		return "", ErrArtifactNotFound
	}
	if in.Agent == "" && count != 1 {
		return "", ErrSummaryAgent
	}
	var thread, model, backend string
	err = m.store.conn.QueryRowContext(ctx, `SELECT thread_id,model,backend FROM conversation_agents WHERE conversation_id=? AND agent='codex'`, in.SessionID).Scan(&thread, &model, &backend)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrSummaryAgent
	}
	if err != nil {
		return "", ErrUnavailable
	}
	if in.Backend != backend {
		return "", ErrConversationBackend
	}
	id, err := newID()
	if err != nil {
		return "", err
	}
	now := m.now().UTC()
	tx, err := m.store.conn.BeginTx(ctx, nil)
	if err != nil {
		return "", ErrUnavailable
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO delegate_jobs
		(id,request_key,fingerprint,status,created_at,unverified,delegation_agent,delegation_model,conversation_id,artifact_owner)
		VALUES (?,?,?,'queued',?,1,'codex',?,?,?)`, id, key[:], fingerprint[:], now.UnixMilli(), model, in.SessionID, owner); err != nil {
		return "", ErrUnavailable
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO session_summary_jobs(job_id) VALUES (?)`, id); err != nil {
		return "", ErrUnavailable
	}
	if err := tx.Commit(); err != nil {
		return "", ErrUnavailable
	}
	// Keeping the conversation busy prevents a turn from changing the snapshot
	// between accepting the request and reading the agent history.
	m.startJob(id, &activeJob{session: in.SessionID, summary: true}, func(ctx context.Context) (string, error) {
		result, err := in.Run(ctx, thread, model, SessionSummaryScope{SessionID: in.SessionID, Agent: "codex", AsOf: now})
		if err != nil {
			return "", err
		}
		data, err := json.Marshal(result)
		return string(data), err
	})
	return id, nil
}

func (s *store) finishSummary(ctx context.Context, id string, status Status, cause error, result string, now time.Time) error {
	var failure string
	if status == Failed {
		failure = "summary_failed"
		for _, code := range []error{ErrSummaryEmpty, ErrSummaryHistory, ErrSummaryHistorySize, ErrSummaryFormat} {
			if errors.Is(cause, code) {
				failure = code.Error()
				break
			}
		}
	}
	tx, err := s.conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE delegate_jobs SET status=?,finished_at=?,failure_code=? WHERE id=?`, status, now.UnixMilli(), failure, id); err != nil {
		return err
	}
	if status == Succeeded {
		if err := bufferConversationResult(ctx, tx, id, result); err != nil {
			return err
		}
	}
	return tx.Commit()
}

package asyncjobs

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

const MaxProgressPage = 64
const MaxProgressBytes = 2048

var ErrProgressCursor = errors.New("invalid_progress_cursor")

type ProgressEvent struct {
	Seq       int       `json:"seq"`
	Timestamp time.Time `json:"timestamp"`
	Type      string    `json:"type"`
	Text      string    `json:"text"`
}

type ProgressPage struct {
	Status     Status          `json:"status"`
	Events     []ProgressEvent `json:"events"`
	NextCursor int             `json:"next_cursor"`
	HasMore    bool            `json:"has_more"`
	OutputMode string          `json:"output_mode"`
	Truncated  bool            `json:"truncated"`
}

func (m *Manager) ReadProgress(ctx context.Context, id string, cursor, limit int) (ProgressPage, error) {
	if limit == 0 {
		limit = MaxProgressPage
	}
	if cursor < 0 || limit < 0 || limit > MaxProgressPage {
		return ProgressPage{}, ErrProgressCursor
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.ready(ctx); err != nil {
		return ProgressPage{}, err
	}
	job, err := m.progressSnapshot(ctx, id)
	if err != nil {
		return ProgressPage{}, err
	}
	var seq int
	if err := m.store.conn.QueryRowContext(ctx, `SELECT progress_seq FROM delegate_jobs WHERE id=?`, id).Scan(&seq); err != nil {
		return ProgressPage{}, ErrUnavailable
	}
	events := []ProgressEvent{{Seq: 1, Timestamp: job.CreatedAt, Type: "state", Text: string(Queued)}}
	if job.StartedAt != nil {
		events = append(events, ProgressEvent{Seq: 2, Timestamp: *job.StartedAt, Type: "state", Text: string(Running)})
	}
	rows, err := m.store.conn.QueryContext(ctx, `SELECT seq, timestamp, text FROM progress_events WHERE job_id=? AND seq>? ORDER BY seq`, id, cursor)
	if err != nil {
		return ProgressPage{}, ErrUnavailable
	}
	defer rows.Close()
	var returned int
	for rows.Next() {
		event := ProgressEvent{Type: "output"}
		var at int64
		if err := rows.Scan(&event.Seq, &at, &event.Text); err != nil {
			return ProgressPage{}, ErrUnavailable
		}
		event.Timestamp = time.UnixMilli(at).UTC()
		events = append(events, event)
		returned++
	}
	if rows.Err() != nil {
		return ProgressPage{}, ErrUnavailable
	}
	last := 1
	if job.StartedAt != nil {
		last = 2 + seq
	}
	if job.FinishedAt != nil {
		last++
		events = append(events, ProgressEvent{Seq: last, Timestamp: *job.FinishedAt, Type: "state", Text: string(job.Status)})
	}
	if cursor > last {
		return ProgressPage{}, ErrProgressCursor
	}
	page := ProgressPage{Status: job.Status, Events: []ProgressEvent{}, NextCursor: cursor, OutputMode: "status_only"}
	if job.Agent == "codex" && !job.SummaryJob && job.ArtifactOwner == "" {
		page.OutputMode = "agent_messages"
	}
	page.Truncated = returned < seq-max(0, cursor-2)
	for _, event := range events {
		if event.Seq <= cursor {
			continue
		}
		if len(page.Events) == limit {
			page.HasMore = true
			break
		}
		page.Events = append(page.Events, event)
		page.NextCursor = event.Seq
	}
	if !page.HasMore {
		page.NextCursor = last
	}
	return page, nil
}

func (m *Manager) GetProgress(ctx context.Context, id string) (Snapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.ready(ctx); err != nil {
		return Snapshot{}, err
	}
	return m.progressSnapshot(ctx, id)
}

func (m *Manager) progressSnapshot(ctx context.Context, id string) (Snapshot, error) {
	if len(id) != 32 {
		return Snapshot{}, ErrNotFound
	}
	// The progress path never loads final answer bodies.
	return readSnapshot(m.store.conn.QueryRowContext(ctx, `SELECT `+summaryColumns+`
		FROM delegate_jobs j LEFT JOIN review_jobs r ON r.job_id=j.id WHERE j.id=?`, id))
}

type progressKey struct{}

// ReportProgress is for user-facing adapter messages only.
func ReportProgress(ctx context.Context, text string) {
	if report, ok := ctx.Value(progressKey{}).(func(string)); ok {
		report(text)
	}
}

func (m *Manager) recordProgress(ctx context.Context, id, text string) {
	text = strings.TrimSpace(text)
	if len(text) > MaxProgressBytes {
		text = text[:MaxProgressBytes]
		for !utf8.ValidString(text) {
			_, size := utf8.DecodeLastRuneInString(text)
			text = text[:len(text)-size]
		}
	}
	if text == "" || ctx.Err() != nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	tx, err := m.store.conn.BeginTx(ctx, nil)
	if err != nil {
		return
	}
	defer tx.Rollback()
	var seq int
	if err := tx.QueryRowContext(ctx, `UPDATE delegate_jobs SET progress_seq=progress_seq+1 WHERE id=? AND status='running' RETURNING progress_seq`, id).Scan(&seq); err != nil {
		return
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO progress_events(job_id, seq, timestamp, text) VALUES (?,?,?,?)`, id, seq+2, m.now().UnixMilli(), text); err != nil {
		return
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM progress_events WHERE job_id=? AND seq<=?`, id, seq+2-MaxProgressPage); err != nil {
		return
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM progress_events WHERE rowid IN (SELECT rowid FROM progress_events ORDER BY rowid DESC LIMIT -1 OFFSET 1024)`); err != nil {
		return
	}
	_ = tx.Commit()
}

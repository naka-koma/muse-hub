package asyncjobs

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

var (
	ErrConversationNotFound        = errors.New("conversation_not_found")
	ErrConversationAgent           = errors.New("conversation_agent_not_linked")
	ErrConversationLinked          = errors.New("conversation_agent_already_linked")
	ErrConversationWorkspace       = errors.New("conversation_workspace_unavailable")
	ErrConversationBackend         = errors.New("conversation_backend_changed")
	ErrConversationHistory         = errors.New("conversation_history_unavailable")
	ErrConversationStopUnconfirmed = errors.New("conversation_stop_unconfirmed")
)

type ConversationRequest struct {
	Action    string `json:"action" jsonschema:"start, add_agent, or resume"`
	ID        string `json:"id,omitempty" jsonschema:"Hub conversation ID for add_agent or resume"`
	Name      string `json:"name,omitempty" jsonschema:"optional display label for start"`
	Workspace string `json:"workspace,omitempty" jsonschema:"optional configured workspace alias for start"`
}

type ConversationTurn struct {
	WorkDir  string
	Model    string
	ThreadID string
}

type ConversationAnswer struct {
	ThreadID string
	Text     string
}

type ConversationRunner func(context.Context, string, string, ConversationTurn) (ConversationAnswer, error)

type ConversationSubmission struct {
	ConversationRequest
	RequestID, WorkKey, Agent, Backend, Model string
	ParentJobID                               string
	ApprovalGate                              bool
	ArtifactOwner                             string
	Workspaces                                map[string]string
	// A container uses its own stable directory and cannot open a host workspace.
	ContainerDir string
	SelectModel  func(context.Context) (string, error)
	Run          func(context.Context, ConversationTurn) (ConversationAnswer, error)
}

type ConversationReceipt struct {
	JobID          string `json:"job_id"`
	ConversationID string `json:"conversation_id"`
}

type ConversationSummary struct {
	ID       string    `json:"id"`
	Name     string    `json:"name,omitempty"`
	Agents   []string  `json:"agents"`
	LastUsed time.Time `json:"last_used"`
}

type DetachedConversation struct {
	ID                   string   `json:"id"`
	DetachedAgents       []string `json:"detached_agents"`
	AgentHistoryRetained bool     `json:"agent_history_retained"`
}

type conversationJob struct {
	id, name, workspace, workDir string
	agent, backend               string
	create                       bool
	artifactOwner                string
	turn                         ConversationTurn
	answer                       ConversationAnswer
}

func (m *Manager) SubmitConversation(ctx context.Context, in ConversationSubmission) (ConversationReceipt, error) {
	if !idPattern.MatchString(in.RequestID) || in.Run == nil || in.Backend == "" || in.WorkKey == "" ||
		(in.Agent != "codex" && in.Agent != "claude") {
		return ConversationReceipt{}, ErrInvalidInput
	}
	switch in.Action {
	case "start":
		if in.ID != "" || len(in.Name) > 128 ||
			(in.Workspace != "" && !idPattern.MatchString(in.Workspace)) {
			return ConversationReceipt{}, ErrInvalidInput
		}
	case "resume", "add_agent":
		if !isHex(in.ID, 32) || in.Name != "" || in.Workspace != "" {
			return ConversationReceipt{}, ErrInvalidInput
		}
	default:
		return ConversationReceipt{}, ErrInvalidInput
	}
	key := sha256.Sum256([]byte(in.RequestID))
	fingerprint := sha256.Sum256([]byte("conversation-v1\x00" + in.WorkKey))
	if in.SelectModel != nil {
		m.mu.Lock()
		prior, err := m.conversationRetry(ctx, key, fingerprint)
		m.mu.Unlock()
		if err != nil || prior.JobID != "" {
			return prior, err
		}
		model, err := in.SelectModel(ctx)
		if err != nil {
			return ConversationReceipt{}, err
		}
		in.Model = model
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	prior, err := m.conversationRetry(ctx, key, fingerprint)
	if err != nil || prior.JobID != "" {
		return prior, err
	}
	if err := m.checkCapacity(in.ID); err != nil {
		return ConversationReceipt{}, err
	}
	if m.workflowOwnsSession(in.ID, in.ParentJobID) {
		return ConversationReceipt{}, ErrSessionBusy
	}
	if in.ParentJobID != "" {
		parent := m.active[in.ParentJobID]
		if parent == nil || !parent.workflow {
			return ConversationReceipt{}, ErrInvalidInput
		}
	}
	job, err := m.prepareConversation(ctx, in)
	if err != nil {
		return ConversationReceipt{}, err
	}
	id, err := newID()
	if err != nil {
		return ConversationReceipt{}, err
	}
	if _, err := m.store.conn.ExecContext(ctx, `INSERT INTO delegate_jobs
		(id, request_key, fingerprint, status, created_at, unverified, delegation_agent, delegation_model, conversation_id,parent_job_id,artifact_owner)
		VALUES (?, ?, ?, 'queued', ?, 1, ?, ?, ?, ?, ?)`, id, key[:], fingerprint[:], m.now().UnixMilli(), job.agent, job.turn.Model, job.id, in.ParentJobID, in.ArtifactOwner); err != nil {
		return ConversationReceipt{}, ErrUnavailable
	}
	if in.ParentJobID != "" {
		m.active[in.ParentJobID].workflowSessions[job.id] = struct{}{}
	}
	m.startJob(id, &activeJob{session: job.id, conversation: job, gated: in.ApprovalGate, artifactOwner: in.ArtifactOwner}, func(ctx context.Context) (string, error) {
		answer, err := in.Run(ctx, job.turn)
		if err != nil {
			return "", err
		}
		if answer.ThreadID == "" || len(answer.ThreadID) > 128 ||
			(job.turn.ThreadID != "" && answer.ThreadID != job.turn.ThreadID) {
			return "", ErrConversationHistory
		}
		job.answer = answer
		return answer.Text, nil
	})
	return ConversationReceipt{JobID: id, ConversationID: job.id}, nil
}

func (m *Manager) conversationRetry(ctx context.Context, key, fingerprint [32]byte) (ConversationReceipt, error) {
	prior, err := m.findRetry(ctx, key, fingerprint)
	if err != nil || prior == "" {
		return ConversationReceipt{}, err
	}
	var id string
	if err := m.store.conn.QueryRowContext(ctx, `SELECT conversation_id FROM delegate_jobs WHERE id=?`, prior).Scan(&id); err != nil {
		return ConversationReceipt{}, ErrUnavailable
	}
	if id == "" {
		return ConversationReceipt{}, ErrConversationNotFound
	}
	return ConversationReceipt{JobID: prior, ConversationID: id}, nil
}

func (m *Manager) prepareConversation(ctx context.Context, in ConversationSubmission) (*conversationJob, error) {
	job := &conversationJob{id: in.ID, name: in.Name, workspace: in.Workspace, agent: in.Agent, backend: in.Backend,
		create: in.Action == "start", artifactOwner: in.ArtifactOwner, turn: ConversationTurn{Model: in.Model}}
	if job.create {
		var err error
		job.id, err = newID()
		if err != nil {
			return nil, err
		}
	} else {
		var blocked bool
		var owner string
		err := m.store.conn.QueryRowContext(ctx, `SELECT workspace, work_dir,
			EXISTS(SELECT 1 FROM conversation_stop_blocks b WHERE b.conversation_id=c.id),
			COALESCE((SELECT owner FROM conversation_artifact_owners WHERE conversation_id=c.id),'')
			FROM conversations c WHERE c.id=?`, job.id).Scan(&job.workspace, &job.workDir, &blocked, &owner)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrConversationNotFound
		}
		if err != nil {
			return nil, ErrUnavailable
		}
		if owner == "" && in.ArtifactOwner != "" {
			return nil, ErrArtifactConversationKey
		}
		if owner != in.ArtifactOwner {
			return nil, ErrArtifactNotFound
		}
		if blocked {
			return nil, ErrConversationStopUnconfirmed
		}
	}
	dir, err := m.conversationDir(job.workspace, in.Workspaces, job.create)
	if err != nil || (!job.create && dir != job.workDir) || (in.ContainerDir != "" && job.workspace != "") {
		return nil, ErrConversationWorkspace
	}
	job.workDir = dir
	job.turn.WorkDir = dir
	if in.ContainerDir != "" {
		job.turn.WorkDir = in.ContainerDir
	}
	if job.create {
		return job, nil
	}
	var backend, thread, model, workDir string
	err = m.store.conn.QueryRowContext(ctx, `SELECT backend, thread_id, model, work_dir FROM conversation_agents WHERE conversation_id=? AND agent=?`,
		job.id, job.agent).Scan(&backend, &thread, &model, &workDir)
	if in.Action == "add_agent" {
		if errors.Is(err, sql.ErrNoRows) {
			return job, nil
		}
		if err == nil {
			return nil, ErrConversationLinked
		}
	} else if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrConversationAgent
	}
	if err != nil {
		return nil, ErrUnavailable
	}
	if backend != job.backend || workDir != job.turn.WorkDir {
		return nil, ErrConversationBackend
	}
	job.turn.ThreadID = thread
	if job.turn.Model == "" {
		job.turn.Model = model
	}
	return job, nil
}

func (m *Manager) conversationDir(alias string, workspaces map[string]string, create bool) (string, error) {
	dir := m.workspace
	if alias != "" {
		dir = workspaces[alias]
		if !filepath.IsAbs(dir) {
			return "", ErrConversationWorkspace
		}
	} else if create {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return "", ErrConversationWorkspace
		}
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", ErrConversationWorkspace
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		return "", ErrConversationWorkspace
	}
	return resolved, nil
}

func (s *store) finishConversation(ctx context.Context, id string, status Status, runErr error, job *conversationJob, result string, now time.Time) error {
	tx, err := s.conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	failure := artifactFailureCode(status, runErr)
	if status == Failed {
		switch {
		case errors.Is(runErr, ErrStopUnconfirmed):
			failure = ErrConversationStopUnconfirmed.Error()
			// A failed first turn has no published conversation to block.
			if !job.create {
				if _, err := tx.ExecContext(ctx, `INSERT INTO conversation_stop_blocks(conversation_id) VALUES (?)`, job.id); err != nil {
					return err
				}
			}
		case errors.Is(runErr, ErrConversationHistory):
			failure = ErrConversationHistory.Error()
		}
	}
	at := now.UnixMilli()
	if _, err = tx.ExecContext(ctx, `UPDATE delegate_jobs SET status=?, finished_at=?, failure_code=? WHERE id=?`, status, at, failure, id); err != nil {
		return err
	}
	if status != Succeeded {
		return tx.Commit()
	}
	if job.create {
		_, err = tx.ExecContext(ctx, `INSERT INTO conversations(id, name, workspace, work_dir, updated_at) VALUES (?,?,?,?,?)`,
			job.id, job.name, job.workspace, job.workDir, at)
	} else {
		_, err = tx.ExecContext(ctx, `UPDATE conversations SET updated_at=? WHERE id=?`, at, job.id)
	}
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO conversation_agents(conversation_id, agent, backend, thread_id, model, work_dir)
		VALUES (?,?,?,?,?,?) ON CONFLICT(conversation_id, agent) DO UPDATE SET model=excluded.model`,
		job.id, job.agent, job.backend, job.answer.ThreadID, job.turn.Model, job.turn.WorkDir); err != nil {
		return err
	}
	if job.create && job.artifactOwner != "" {
		if _, err := tx.ExecContext(ctx, `INSERT INTO conversation_artifact_owners(conversation_id,owner) VALUES (?,?)`, job.id, job.artifactOwner); err != nil {
			return err
		}
	}
	if err := bufferConversationResult(ctx, tx, id, result); err != nil {
		return err
	}
	return tx.Commit()
}

func bufferConversationResult(ctx context.Context, tx *sql.Tx, id, result string) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO conversation_results(job_id,result) VALUES (?,?)
		ON CONFLICT(job_id) DO UPDATE SET result=excluded.result`, id, result); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM conversation_results WHERE rowid IN (
		SELECT rowid FROM conversation_results ORDER BY rowid DESC LIMIT -1 OFFSET ?)`, HistoryLimit)
	return err
}

func (m *Manager) ListConversations(ctx context.Context, owners ...string) ([]ConversationSummary, error) {
	owner := ""
	if len(owners) > 0 {
		owner = owners[0]
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.ready(ctx); err != nil {
		return nil, err
	}
	rows, err := m.store.conn.QueryContext(ctx, `SELECT c.id, c.name, c.updated_at,
		(SELECT group_concat(agent, ',' ORDER BY agent) FROM conversation_agents WHERE conversation_id=c.id)
		FROM conversations c WHERE NOT EXISTS(SELECT 1 FROM conversation_artifact_owners o WHERE o.conversation_id=c.id AND o.owner<>?)
		ORDER BY c.updated_at DESC, c.id DESC LIMIT ?`, owner, HistoryLimit)
	if err != nil {
		return nil, ErrUnavailable
	}
	defer rows.Close()
	out := []ConversationSummary{}
	for rows.Next() {
		var row ConversationSummary
		var last int64
		var agents string
		if err := rows.Scan(&row.ID, &row.Name, &last, &agents); err != nil {
			return nil, ErrUnavailable
		}
		row.Agents = strings.Split(agents, ",")
		row.LastUsed = time.UnixMilli(last).UTC()
		out = append(out, row)
	}
	if rows.Err() != nil {
		return nil, ErrUnavailable
	}
	return out, nil
}

func (m *Manager) DetachConversation(ctx context.Context, id string, owners ...string) (DetachedConversation, error) {
	if !isHex(id, 32) {
		return DetachedConversation{}, ErrInvalidInput
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.ready(ctx); err != nil {
		return DetachedConversation{}, err
	}
	owner := ""
	if len(owners) > 0 {
		owner = owners[0]
	}
	var private bool
	if err := m.store.conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM conversation_artifact_owners WHERE conversation_id=? AND owner<>?)`, id, owner).Scan(&private); err != nil {
		return DetachedConversation{}, ErrUnavailable
	}
	if private {
		return DetachedConversation{}, ErrArtifactNotFound
	}
	if m.workflowOwnsSession(id, "") {
		return DetachedConversation{}, ErrSessionBusy
	}
	for _, job := range m.active {
		if job.session == id {
			return DetachedConversation{}, ErrSessionBusy
		}
	}
	tx, err := m.store.conn.BeginTx(ctx, nil)
	if err != nil {
		return DetachedConversation{}, ErrUnavailable
	}
	defer tx.Rollback()
	var agentNames sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT group_concat(agent, ',' ORDER BY agent) FROM conversation_agents WHERE conversation_id=?`, id).
		Scan(&agentNames); err != nil {
		return DetachedConversation{}, ErrUnavailable
	}
	if !agentNames.Valid {
		return DetachedConversation{}, ErrConversationNotFound
	}
	for _, query := range []string{
		`DELETE FROM conversation_results WHERE job_id IN (SELECT id FROM delegate_jobs WHERE conversation_id=?)`,
		`DELETE FROM progress_events WHERE job_id IN (SELECT id FROM delegate_jobs WHERE conversation_id=?)`,
		`UPDATE delegate_jobs SET conversation_id='' WHERE conversation_id=?`,
		`DELETE FROM conversations WHERE id=?`,
	} {
		if _, err := tx.ExecContext(ctx, query, id); err != nil {
			return DetachedConversation{}, ErrUnavailable
		}
	}
	if err := tx.Commit(); err != nil {
		return DetachedConversation{}, ErrUnavailable
	}
	return DetachedConversation{ID: id, DetachedAgents: strings.Split(agentNames.String, ","), AgentHistoryRetained: true}, nil
}

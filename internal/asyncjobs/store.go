package asyncjobs

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

const schema = `CREATE TABLE IF NOT EXISTS image_jobs (
 id TEXT PRIMARY KEY, body BLOB NOT NULL, owner TEXT NOT NULL, status TEXT NOT NULL,
 nove_id INTEGER NOT NULL DEFAULT 0, prompt_id TEXT NOT NULL DEFAULT '', actual BLOB,
 artifact_id TEXT NOT NULL DEFAULT '', detail TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS delegate_jobs (
	id TEXT PRIMARY KEY,
	request_key BLOB NOT NULL UNIQUE,
	fingerprint BLOB NOT NULL,
	status TEXT NOT NULL CHECK(status IN ('queued','running','succeeded','failed','cancelled','timed_out','interrupted')),
	created_at INTEGER NOT NULL,
	started_at INTEGER,
	finished_at INTEGER,
	result TEXT,
	agent TEXT NOT NULL DEFAULT 'dummy' CHECK(agent IN ('dummy', 'codex')),
	unverified INTEGER NOT NULL DEFAULT 0 CHECK(unverified IN (0, 1)),
	codex_text_result TEXT,
	delegation_agent TEXT,
	delegation_model TEXT NOT NULL DEFAULT '',
	conversation_id TEXT NOT NULL DEFAULT '',
	failure_code TEXT NOT NULL DEFAULT '',
	progress_seq INTEGER NOT NULL DEFAULT 0,
	parent_job_id TEXT NOT NULL DEFAULT '',
	review_workflow INTEGER NOT NULL DEFAULT 0,
	artifact_owner TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS delegate_jobs_history ON delegate_jobs(created_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS delegate_jobs_retention ON delegate_jobs(finished_at);
CREATE TABLE IF NOT EXISTS artifacts (
	id TEXT PRIMARY KEY, owner TEXT NOT NULL, request_id TEXT,
	name TEXT NOT NULL, mime_type TEXT NOT NULL, size INTEGER NOT NULL,
	sha256 TEXT NOT NULL, received INTEGER NOT NULL, ready INTEGER NOT NULL,
	job_id TEXT NOT NULL DEFAULT '', expires_at INTEGER NOT NULL,
	UNIQUE(owner,request_id)
);
CREATE TABLE IF NOT EXISTS artifact_chunks (
	artifact_id TEXT NOT NULL REFERENCES artifacts(id) ON DELETE CASCADE,
	offset INTEGER NOT NULL, data BLOB NOT NULL, PRIMARY KEY(artifact_id,offset)
);
CREATE TABLE IF NOT EXISTS conversations (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL,
	workspace TEXT NOT NULL,
	work_dir TEXT NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS conversation_agents (
	conversation_id TEXT NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
	agent TEXT NOT NULL,
	backend TEXT NOT NULL,
	thread_id TEXT NOT NULL,
	model TEXT NOT NULL,
	work_dir TEXT NOT NULL,
	PRIMARY KEY(conversation_id, agent)
);
CREATE TABLE IF NOT EXISTS conversation_artifact_owners (
	conversation_id TEXT PRIMARY KEY REFERENCES conversations(id) ON DELETE CASCADE,
	owner TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS conversation_stop_blocks (
	conversation_id TEXT PRIMARY KEY REFERENCES conversations(id) ON DELETE CASCADE
);
CREATE TABLE IF NOT EXISTS session_summary_jobs (
	job_id TEXT PRIMARY KEY REFERENCES delegate_jobs(id) ON DELETE CASCADE
);
CREATE TABLE IF NOT EXISTS execution_approvals (
	job_id TEXT PRIMARY KEY REFERENCES delegate_jobs(id) ON DELETE CASCADE,
	id TEXT NOT NULL UNIQUE,
	operation TEXT NOT NULL,
	digest TEXT NOT NULL,
	created_at INTEGER NOT NULL,
	expires_at INTEGER NOT NULL,
	decision TEXT NOT NULL,
	comment TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS policy_audit (
	id INTEGER PRIMARY KEY,
	timestamp INTEGER NOT NULL,
	event TEXT NOT NULL,
	revision TEXT NOT NULL,
	category TEXT NOT NULL,
	level TEXT NOT NULL,
	outcome TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS review_sessions (
	id TEXT PRIMARY KEY,
	revision TEXT NOT NULL,
	used_grant INTEGER NOT NULL DEFAULT 0,
	revoked INTEGER NOT NULL DEFAULT 0,
	proposer_id TEXT NOT NULL,
	reviewer_id TEXT NOT NULL,
	completed_rounds INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS review_jobs (
	job_id TEXT PRIMARY KEY REFERENCES delegate_jobs(id) ON DELETE CASCADE,
	session_id TEXT NOT NULL REFERENCES review_sessions(id)
);
CREATE TABLE IF NOT EXISTS managed_policy (
	id INTEGER PRIMARY KEY CHECK(id=1),
	generation INTEGER NOT NULL,
	revision TEXT NOT NULL,
	config BLOB NOT NULL
);
CREATE TABLE IF NOT EXISTS policy_proposals (
	id TEXT PRIMARY KEY,
	base_generation INTEGER NOT NULL,
	base_revision TEXT NOT NULL,
	revision TEXT NOT NULL,
	config BLOB NOT NULL,
	reason TEXT NOT NULL,
	status TEXT NOT NULL CHECK(status IN ('pending','approved','auto_applied','rejected','expired','superseded')),
	created_at INTEGER NOT NULL,
	expires_at INTEGER NOT NULL,
	decided_at INTEGER
);`

const snapshotMetadata = "r.session_id, COALESCE(j.delegation_agent, j.agent), j.unverified, j.delegation_model, j.conversation_id, j.failure_code, EXISTS(SELECT 1 FROM session_summary_jobs s WHERE s.job_id=j.id), j.parent_job_id, j.review_workflow"
const jobStateColumns = "j.id, CASE WHEN EXISTS(SELECT 1 FROM execution_approvals a WHERE a.job_id=j.id AND a.decision='pending') THEN 'awaiting_approval' ELSE j.status END, j.created_at, j.started_at, j.finished_at, "
const pendingApprovalColumns = ", COALESCE((SELECT a.id FROM execution_approvals a WHERE a.job_id=j.id AND a.decision='pending'), ''), j.artifact_owner"
const snapshotColumns = jobStateColumns + "COALESCE(c.result, j.codex_text_result, j.result), " + snapshotMetadata + pendingApprovalColumns
const summaryColumns = jobStateColumns + "NULL, " + snapshotMetadata + pendingApprovalColumns

type store struct {
	db   *sql.DB
	conn *sql.Conn
}

func openStore(ctx context.Context, path string, now time.Time) (*store, error) {
	if path == "" {
		return nil, ErrUnavailable
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, ErrUnavailable
	}
	db, err := sql.Open("sqlite", absolute)
	if err != nil {
		return nil, ErrUnavailable
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		_ = db.Close()
		return nil, ErrUnavailable
	}
	s := &store{db: db, conn: conn}
	// Keep the exclusive SQLite lock on this connection until shutdown. Another
	// Hub must not mark this process's queued or running jobs as interrupted.
	for _, sql := range []string{"PRAGMA locking_mode=EXCLUSIVE", "PRAGMA synchronous=FULL", "PRAGMA foreign_keys=ON", schema,
		"PRAGMA temp_store=MEMORY", "CREATE TEMP TABLE conversation_results (job_id TEXT PRIMARY KEY, result TEXT NOT NULL)",
		"CREATE TEMP TABLE progress_events (job_id TEXT NOT NULL, seq INTEGER NOT NULL, timestamp INTEGER NOT NULL, text TEXT NOT NULL, UNIQUE(job_id,seq))"} {
		if _, err := conn.ExecContext(ctx, sql); err != nil {
			_ = s.close()
			return nil, ErrUnavailable
		}
	}
	for _, column := range []struct{ name, definition string }{
		{"agent", "agent TEXT NOT NULL DEFAULT 'dummy' CHECK(agent IN ('dummy', 'codex'))"},
		{"unverified", "unverified INTEGER NOT NULL DEFAULT 0 CHECK(unverified IN (0, 1))"},
		{"codex_text_result", "codex_text_result TEXT"},
		{"delegation_agent", "delegation_agent TEXT"},
		{"delegation_model", "delegation_model TEXT NOT NULL DEFAULT ''"},
		{"conversation_id", "conversation_id TEXT NOT NULL DEFAULT ''"},
		{"failure_code", "failure_code TEXT NOT NULL DEFAULT ''"},
		{"progress_seq", "progress_seq INTEGER NOT NULL DEFAULT 0"},
		{"parent_job_id", "parent_job_id TEXT NOT NULL DEFAULT ''"},
		{"review_workflow", "review_workflow INTEGER NOT NULL DEFAULT 0"},
		{"artifact_owner", "artifact_owner TEXT NOT NULL DEFAULT ''"},
	} {
		var existing int
		if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('delegate_jobs') WHERE name=?`, column.name).Scan(&existing); err != nil {
			_ = s.close()
			return nil, ErrUnavailable
		}
		if existing == 0 {
			if _, err := conn.ExecContext(ctx, "ALTER TABLE delegate_jobs ADD COLUMN "+column.definition); err != nil {
				_ = s.close()
				return nil, ErrUnavailable
			}
		}
	}
	if err := s.interruptJobs(ctx, now); err != nil {
		_ = s.close()
		return nil, ErrUnavailable
	}
	if err := s.prune(ctx, now); err != nil {
		_ = s.close()
		return nil, ErrUnavailable
	}
	return s, nil
}

func (s *store) close() error { return errors.Join(s.conn.Close(), s.db.Close()) }

func (s *store) interruptJobs(ctx context.Context, now time.Time) error {
	tx, err := s.conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// A running job left by the previous Hub may still have a worker.
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO conversation_stop_blocks(conversation_id)
		SELECT c.id FROM delegate_jobs j JOIN conversations c ON c.id=j.conversation_id WHERE j.status='running'
		AND NOT EXISTS(SELECT 1 FROM session_summary_jobs s WHERE s.job_id=j.id)
		AND NOT EXISTS(SELECT 1 FROM execution_approvals a WHERE a.job_id=j.id AND a.decision<>'approve')`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE delegate_jobs SET status='interrupted', finished_at=?,
		failure_code=CASE WHEN status='running' AND conversation_id<>'' AND
			NOT EXISTS(SELECT 1 FROM session_summary_jobs s WHERE s.job_id=delegate_jobs.id) AND
			NOT EXISTS(SELECT 1 FROM execution_approvals a WHERE a.job_id=delegate_jobs.id AND a.decision<>'approve') THEN ? ELSE failure_code END
		WHERE status IN ('queued','running')`, now.UnixMilli(), ErrConversationStopUnconfirmed.Error()); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE execution_approvals SET decision='interrupted' WHERE decision='pending'`); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *store) prune(ctx context.Context, now time.Time) error {
	if _, err := s.conn.ExecContext(ctx, `DELETE FROM artifacts WHERE expires_at<=? OR EXISTS(
		SELECT 1 FROM delegate_jobs j WHERE j.id=artifacts.job_id AND j.status NOT IN ('queued','running','succeeded'))`, now.UnixMilli()); err != nil {
		return err
	}
	if _, err := s.conn.ExecContext(ctx, `DELETE FROM delegate_jobs WHERE finished_at <= ?`, now.Add(-Retention).UnixMilli()); err != nil {
		return err
	}
	if _, err := s.conn.ExecContext(ctx, `DELETE FROM conversation_results WHERE job_id NOT IN (SELECT id FROM delegate_jobs)`); err != nil {
		return err
	}
	_, err := s.conn.ExecContext(ctx, `DELETE FROM progress_events WHERE timestamp<=?`, now.Add(-Retention).UnixMilli())
	return err
}

type scanner interface{ Scan(...any) error }

func readSnapshot(row scanner) (Snapshot, error) {
	var job Snapshot
	var created int64
	var started, finished sql.NullInt64
	var result, session sql.NullString
	err := row.Scan(&job.JobID, &job.Status, &created, &started, &finished, &result, &session, &job.Agent, &job.Unverified, &job.Model,
		&job.ConversationID, &job.FailureCode, &job.SummaryJob, &job.ParentJobID, &job.ReviewWorkflow, &job.ApprovalID, &job.ArtifactOwner)
	if errors.Is(err, sql.ErrNoRows) {
		return Snapshot{}, ErrNotFound
	}
	if err != nil {
		return Snapshot{}, ErrUnavailable
	}
	job.CreatedAt = time.UnixMilli(created).UTC()
	job.ReviewSession = session.String
	if started.Valid {
		timestamp := time.UnixMilli(started.Int64).UTC()
		job.StartedAt = &timestamp
	}
	if finished.Valid {
		timestamp := time.UnixMilli(finished.Int64).UTC()
		job.FinishedAt = &timestamp
	}
	if result.Valid {
		job.Result = &result.String
	}
	return job, nil
}

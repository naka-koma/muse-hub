package asyncjobs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"mime"
	"regexp"
	"strings"
	"time"
)

const ArtifactChunkBytes = 64 * 1024
const MaxArtifactBytes = 10 * 1024 * 1024
const maxArtifactStorage = 128 * 1024 * 1024
const maxArtifactCount = 512

var (
	ErrArtifactNotFound        = errors.New("artifact_not_found")
	ErrArtifactInvalid         = errors.New("invalid_artifact_input")
	ErrArtifactOffset          = errors.New("artifact_offset_conflict")
	ErrArtifactChecksum        = errors.New("artifact_checksum_mismatch")
	ErrArtifactCapacity        = errors.New("artifact_capacity_reached")
	ErrArtifactConversationKey = errors.New("artifact_key_required_at_conversation_start")
	ErrArtifactTextInput       = errors.New("artifact_text_input_required")
	ErrArtifactAdapterSize     = errors.New("artifact_adapter_input_too_large")
	ErrArtifactOutputInvalid   = errors.New("artifact_output_invalid")
	artifactName               = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
)

func artifactFailureCode(status Status, runErr error) string {
	if status == Failed {
		for _, known := range []error{ErrArtifactNotFound, ErrArtifactInvalid, ErrArtifactTextInput, ErrArtifactAdapterSize, ErrArtifactOutputInvalid, ErrArtifactCapacity} {
			if errors.Is(runErr, known) {
				return known.Error()
			}
		}
	}
	return ""
}

type Artifact struct {
	ID        string    `json:"artifact_id"`
	Name      string    `json:"name"`
	MIME      string    `json:"mime_type"`
	Size      int       `json:"size"`
	SHA256    string    `json:"sha256"`
	JobID     string    `json:"job_id,omitempty"`
	ExpiresAt time.Time `json:"expires_at"`
}

type ArtifactUpload struct {
	ID        string `json:"artifact_id,omitempty"`
	Name      string `json:"name,omitempty"`
	MIME      string `json:"mime_type,omitempty"`
	Size      int    `json:"size,omitempty"`
	SHA256    string `json:"sha256,omitempty"`
	RequestID string `json:"request_id,omitempty"`
	Key       string `json:"artifact_key"`
	Offset    int    `json:"offset,omitempty"`
	Data      string `json:"data_b64"`
}

type UploadState struct {
	Artifact
	NextOffset int  `json:"next_offset"`
	Complete   bool `json:"complete"`
}

type ArtifactDownload struct {
	Artifact
	Data       string `json:"data_b64"`
	NextOffset int    `json:"next_offset"`
	Complete   bool   `json:"complete"`
}

func ArtifactOwner(key string) (string, error) {
	if len(key) != 43 {
		return "", ErrArtifactInvalid
	}
	data, err := base64.RawURLEncoding.Strict().DecodeString(key)
	if err != nil || len(data) != 32 {
		return "", ErrArtifactInvalid
	}
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:]), nil
}

func ValidArtifactName(name string) bool { return artifactName.MatchString(name) }

const artifactFields = "id,name,mime_type,size,sha256,job_id,expires_at"

func scanArtifact(row scanner) (UploadState, error) {
	var out UploadState
	var expiry int64
	err := row.Scan(&out.ID, &out.Name, &out.MIME, &out.Size, &out.SHA256, &out.JobID, &expiry, &out.NextOffset, &out.Complete)
	out.ExpiresAt = time.UnixMilli(expiry).UTC()
	return out, err
}

func (m *Manager) UploadArtifact(ctx context.Context, in ArtifactUpload) (UploadState, error) {
	owner, err := ArtifactOwner(in.Key)
	if err != nil || in.Offset < 0 || len(in.Data) > base64.StdEncoding.EncodedLen(ArtifactChunkBytes) {
		return UploadState{}, ErrArtifactInvalid
	}
	chunk, err := base64.StdEncoding.Strict().DecodeString(in.Data)
	if err != nil {
		return UploadState{}, ErrArtifactInvalid
	}
	if in.ID == "" {
		_, _, mimeErr := mime.ParseMediaType(in.MIME)
		if !idPattern.MatchString(in.RequestID) || !ValidArtifactName(in.Name) || len(in.MIME) > 128 || mimeErr != nil ||
			in.Size < 0 || in.Size > MaxArtifactBytes || !isHex(in.SHA256, 64) || in.Offset != 0 {
			return UploadState{}, ErrArtifactInvalid
		}
		in.SHA256 = strings.ToLower(in.SHA256)
	} else if !isHex(in.ID, 32) || in.RequestID != "" || in.Name != "" || in.MIME != "" || in.SHA256 != "" || in.Size != 0 {
		return UploadState{}, ErrArtifactInvalid
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.ready(ctx); err != nil {
		return UploadState{}, err
	}
	tx, err := m.store.conn.BeginTx(ctx, nil)
	if err != nil {
		return UploadState{}, ErrUnavailable
	}
	defer tx.Rollback()
	var state UploadState
	if in.ID == "" {
		state, err = scanArtifact(tx.QueryRowContext(ctx, `SELECT `+artifactFields+`,received,ready FROM artifacts WHERE owner=? AND request_id=?`, owner, in.RequestID))
		if errors.Is(err, sql.ErrNoRows) {
			if err = reserveArtifacts(ctx, tx, 1, in.Size); err != nil {
				return UploadState{}, err
			}
			in.ID, err = newID()
			if err != nil {
				return UploadState{}, err
			}
			expiry := m.now().UTC().Add(Retention).Truncate(time.Millisecond)
			if _, err = tx.ExecContext(ctx, `INSERT INTO artifacts(id,owner,request_id,name,mime_type,size,sha256,received,ready,expires_at)
				VALUES (?,?,?,?,?,?,?,0,0,?)`, in.ID, owner, in.RequestID, in.Name, in.MIME, in.Size, in.SHA256, expiry.UnixMilli()); err != nil {
				return UploadState{}, ErrUnavailable
			}
			state.Artifact = Artifact{ID: in.ID, Name: in.Name, MIME: in.MIME, Size: in.Size, SHA256: in.SHA256, ExpiresAt: expiry}
		} else if err != nil {
			return UploadState{}, ErrUnavailable
		} else if state.Name != in.Name || state.MIME != in.MIME || state.Size != in.Size || state.SHA256 != in.SHA256 {
			return UploadState{}, ErrConflict
		}
	} else {
		state, err = scanArtifact(tx.QueryRowContext(ctx, `SELECT `+artifactFields+`,received,ready FROM artifacts WHERE id=? AND owner=? AND job_id=''`, in.ID, owner))
		if errors.Is(err, sql.ErrNoRows) {
			return UploadState{}, ErrArtifactNotFound
		}
		if err != nil {
			return UploadState{}, ErrUnavailable
		}
	}
	if in.Offset < state.NextOffset || state.Complete {
		var old []byte
		if state.Size == 0 && in.Offset == 0 && len(chunk) == 0 {
			return state, nil
		}
		if tx.QueryRowContext(ctx, `SELECT data FROM artifact_chunks WHERE artifact_id=? AND offset=?`, state.ID, in.Offset).Scan(&old) == nil && bytes.Equal(old, chunk) {
			return state, nil
		}
		return UploadState{}, ErrArtifactOffset
	}
	if in.Offset != state.NextOffset {
		return UploadState{}, ErrArtifactOffset
	}
	if len(chunk) != min(ArtifactChunkBytes, state.Size-in.Offset) {
		return UploadState{}, ErrArtifactInvalid
	}
	if len(chunk) > 0 {
		if err := insertArtifactChunk(ctx, tx, state.ID, in.Offset, chunk); err != nil {
			return UploadState{}, err
		}
	}
	state.NextOffset += len(chunk)
	state.Complete = state.NextOffset == state.Size
	if state.Complete {
		if err := verifyArtifactHash(ctx, tx, state.Artifact); err != nil {
			return UploadState{}, err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE artifacts SET received=?,ready=? WHERE id=?`, state.NextOffset, state.Complete, state.ID); err != nil {
		return UploadState{}, ErrUnavailable
	}
	if err := tx.Commit(); err != nil {
		return UploadState{}, ErrUnavailable
	}
	return state, nil
}

func insertArtifactChunk(ctx context.Context, tx *sql.Tx, id string, offset int, data []byte) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO artifact_chunks(artifact_id,offset,data) VALUES (?,?,?)`, id, offset, data); err != nil {
		return ErrUnavailable
	}
	return nil
}

func verifyArtifactHash(ctx context.Context, tx *sql.Tx, artifact Artifact) error {
	hash := sha256.New()
	rows, err := tx.QueryContext(ctx, `SELECT data FROM artifact_chunks WHERE artifact_id=? ORDER BY offset`, artifact.ID)
	if err != nil {
		return ErrUnavailable
	}
	defer rows.Close()
	for rows.Next() {
		var data []byte
		if rows.Scan(&data) != nil {
			return ErrUnavailable
		}
		_, _ = hash.Write(data)
	}
	if rows.Err() != nil {
		return ErrUnavailable
	}
	if hex.EncodeToString(hash.Sum(nil)) != artifact.SHA256 {
		return ErrArtifactChecksum
	}
	return nil
}

func reserveArtifacts(ctx context.Context, tx *sql.Tx, count, bytes int) error {
	var files, total int
	if tx.QueryRowContext(ctx, `SELECT count(*),COALESCE(sum(size),0) FROM artifacts`).Scan(&files, &total) != nil {
		return ErrUnavailable
	}
	if files+count > maxArtifactCount || total+bytes > maxArtifactStorage {
		return ErrArtifactCapacity
	}
	return nil
}

func (m *Manager) DownloadArtifact(ctx context.Context, owner, id string, offset int) (ArtifactDownload, error) {
	if !isHex(id, 32) || offset < 0 {
		return ArtifactDownload{}, ErrArtifactInvalid
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.ready(ctx); err != nil {
		return ArtifactDownload{}, err
	}
	state, err := scanArtifact(m.store.conn.QueryRowContext(ctx, `SELECT `+artifactFields+`,received,ready FROM artifacts a
		WHERE id=? AND owner=? AND ready=1 AND (job_id='' OR EXISTS(SELECT 1 FROM delegate_jobs WHERE id=a.job_id AND status='succeeded'))`, id, owner))
	if errors.Is(err, sql.ErrNoRows) {
		return ArtifactDownload{}, ErrArtifactNotFound
	}
	if err != nil {
		return ArtifactDownload{}, ErrUnavailable
	}
	if offset > state.Size || offset%ArtifactChunkBytes != 0 && offset != state.Size {
		return ArtifactDownload{}, ErrArtifactOffset
	}
	var data []byte
	if offset < state.Size {
		if err := m.store.conn.QueryRowContext(ctx, `SELECT data FROM artifact_chunks WHERE artifact_id=? AND offset=?`, id, offset).Scan(&data); err != nil {
			return ArtifactDownload{}, ErrUnavailable
		}
	}
	return ArtifactDownload{Artifact: state.Artifact, Data: base64.StdEncoding.EncodeToString(data), NextOffset: offset + len(data), Complete: offset+len(data) == state.Size}, nil
}

func (m *Manager) JobArtifacts(ctx context.Context, jobID, owner string) ([]Artifact, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.ready(ctx); err != nil {
		return nil, err
	}
	rows, err := m.store.conn.QueryContext(ctx, `SELECT `+artifactFields+`,received,ready FROM artifacts a WHERE job_id=? AND owner=? AND ready=1
		AND EXISTS(SELECT 1 FROM delegate_jobs WHERE id=a.job_id AND status='succeeded') ORDER BY name`, jobID, owner)
	if err != nil {
		return nil, ErrUnavailable
	}
	defer rows.Close()
	var result []Artifact
	for rows.Next() {
		info, err := scanArtifact(rows)
		if err != nil {
			return nil, ErrUnavailable
		}
		result = append(result, info.Artifact)
	}
	if rows.Err() != nil {
		return nil, ErrUnavailable
	}
	return result, nil
}

type ArtifactOutput struct {
	Name, MIME string
	Data       []byte
}
type artifactWriterKey struct{}
type artifactWriter struct {
	manager      *Manager
	jobID, owner string
}

func SaveJobArtifacts(ctx context.Context, files []ArtifactOutput) error {
	writer, ok := ctx.Value(artifactWriterKey{}).(*artifactWriter)
	if !ok || len(files) == 0 || len(files) > 5 {
		return ErrArtifactInvalid
	}
	total := 0
	for _, f := range files {
		if !ValidArtifactName(f.Name) || len(f.Data) > MaxArtifactBytes {
			return ErrArtifactInvalid
		}
		total += len(f.Data)
	}
	m := writer.manager
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.ready(ctx); err != nil {
		return err
	}
	tx, err := m.store.conn.BeginTx(ctx, nil)
	if err != nil {
		return ErrUnavailable
	}
	defer tx.Rollback()
	if err := reserveArtifacts(ctx, tx, len(files), total); err != nil {
		return err
	}
	expiry := m.now().Add(Retention).UnixMilli()
	for _, f := range files {
		id, err := newID()
		if err != nil {
			return err
		}
		hash := sha256.Sum256(f.Data)
		if _, err := tx.ExecContext(ctx, `INSERT INTO artifacts(id,owner,name,mime_type,size,sha256,received,ready,job_id,expires_at)
			VALUES (?,?,?,?,?,?,?,1,?,?)`, id, writer.owner, f.Name, f.MIME, len(f.Data), hex.EncodeToString(hash[:]), len(f.Data), writer.jobID, expiry); err != nil {
			return ErrUnavailable
		}
		for off := 0; off < len(f.Data); off += ArtifactChunkBytes {
			if err := insertArtifactChunk(ctx, tx, id, off, f.Data[off:min(off+ArtifactChunkBytes, len(f.Data))]); err != nil {
				return err
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return ErrUnavailable
	}
	return nil
}

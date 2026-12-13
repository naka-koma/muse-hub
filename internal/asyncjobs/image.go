package asyncjobs

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type ImageLora struct {
	File     string  `json:"file"`
	Strength float64 `json:"strength"`
}
type ImageInput struct {
	InitImage *ImageReference `json:"init_image,omitempty"`
	MaskImage *ImageReference `json:"mask_image,omitempty"`
	Denoise   *float64        `json:"denoise,omitempty"`
	Prompt    string          `json:"prompt"`
	Negative  string          `json:"negative_prompt,omitempty"`
	Model     string          `json:"model,omitempty"`
	Lora      string          `json:"lora,omitempty"`
	Loras     []ImageLora     `json:"loras,omitempty"`
	Seed      *int64          `json:"seed,omitempty"`
	Width     *int            `json:"width,omitempty"`
	Height    *int            `json:"height,omitempty"`
	Steps     *int            `json:"steps,omitempty"`
}
type ImageTicket struct {
	ID     string `json:"job_id"`
	Key    string `json:"artifact_key"`
	Status string `json:"status"`
}
type AppliedLora struct {
	Name        string  `json:"lora_name"`
	ModelWeight float64 `json:"strength_model"`
	ClipWeight  float64 `json:"strength_clip"`
}
type ImageSettings struct {
	Denoise    *float64      `json:"denoise,omitempty"`
	MaskUsed   *bool         `json:"mask_used,omitempty"`
	Checkpoint string        `json:"checkpoint"`
	Loras      []AppliedLora `json:"loras"`
	Seed       int64         `json:"seed"`
	Steps      int           `json:"steps"`
	Width      int           `json:"width"`
	Height     int           `json:"height"`
}
type ImageResult struct {
	ID         string         `json:"job_id"`
	Status     string         `json:"status"`
	NoveID     int            `json:"nove_id,omitempty"`
	Actual     *ImageSettings `json:"actual,omitempty"`
	ArtifactID string         `json:"artifact_id,omitempty"`
	Detail     string         `json:"detail,omitempty"`
}

func (m *Manager) SubmitImage(ctx context.Context, in ImageInput) (ImageTicket, error) {
	if strings.TrimSpace(in.Prompt) == "" || len(in.Prompt) > 4000 || len(in.Negative) > 16000 || strings.ContainsAny(in.Lora, "/\\:") || strings.Contains(in.Lora, "..") {
		return ImageTicket{}, ErrInvalidInput
	}
	body := map[string]any{"character_prompt_override": in.Prompt, "position": "", "include_actual": true}
	if in.Model != "" {
		body["engine"] = in.Model
	}
	if in.Lora != "" {
		body["style_file"] = in.Lora
	}
	if len(in.Loras) > 3 {
		return ImageTicket{}, ErrInvalidInput
	}
	if len(in.Loras) > 0 {
		body["loras"] = in.Loras
	}
	if in.Negative != "" {
		body["negative_override"] = in.Negative
	}
	if in.Seed != nil {
		body["seed"] = *in.Seed
	}
	if in.Width != nil {
		body["width"] = *in.Width
	}
	if in.Height != nil {
		body["height"] = *in.Height
	}
	if in.Steps != nil {
		body["steps"] = *in.Steps
	}
	if err := m.addImageSources(ctx, in, body); err != nil {
		return ImageTicket{}, err
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return ImageTicket{}, err
	}
	id, err := newID()
	if err != nil {
		return ImageTicket{}, err
	}
	keyBytes := make([]byte, 32)
	if _, err = rand.Read(keyBytes); err != nil {
		return ImageTicket{}, err
	}
	key := base64.RawURLEncoding.EncodeToString(keyBytes)
	owner, _ := ArtifactOwner(key)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.maintenance {
		return ImageTicket{}, ErrMaintenanceBusy
	}
	if err = m.ready(ctx); err != nil {
		return ImageTicket{}, err
	}
	if in.InitImage != nil {
		var stored int64
		if err := m.store.conn.QueryRowContext(ctx, "SELECT COALESCE(SUM(length(body)),0) FROM image_jobs WHERE status IN ('queued','running')").Scan(&stored); err != nil {
			return ImageTicket{}, ErrUnavailable
		}
		if stored+int64(len(payload)) > maxArtifactStorage {
			return ImageTicket{}, ErrArtifactCapacity
		}
	}
	_, err = m.store.conn.ExecContext(ctx, "INSERT INTO image_jobs(id,body,owner,status) VALUES(?,?,?,'queued')", id, payload, owner)
	return ImageTicket{id, key, "queued"}, err
}
func (m *Manager) ImageResult(ctx context.Context, id string) (ImageResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := ImageResult{ID: id}
	var actual []byte
	err := m.store.conn.QueryRowContext(ctx, "SELECT status,nove_id,actual,artifact_id,detail FROM image_jobs WHERE id=?", id).Scan(&r.Status, &r.NoveID, &actual, &r.ArtifactID, &r.Detail)
	if err == nil && len(actual) > 0 {
		err = json.Unmarshal(actual, &r.Actual)
	}
	return r, err
}

var errImageTooLarge = errors.New("image exceeds artifact size limit")

var noveClient = &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func noveRequest(ctx context.Context, method, path string, body []byte, limit int64) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, method, "http://127.0.0.1:8799"+path, bytes.NewReader(body))
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := noveClient.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if int64(len(data)) > limit {
		return nil, res.StatusCode, errImageTooLarge
	}
	return data, res.StatusCode, err
}
func (m *Manager) StartImageWorker() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.imageCancel != nil || m.closed {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.imageCancel = cancel
	m.workers.Add(1)
	go func() {
		defer m.workers.Done()
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				m.advanceImage(ctx)
			}
		}
	}()
}
func (m *Manager) imageUpdate(ctx context.Context, query string, args ...any) {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, _ = m.store.conn.ExecContext(ctx, query, args...)
}

// Record dispatch before the network call. An interrupted POST without a receipt
// blocks this FIFO until an operator reconciles it with the local generator.
func (m *Manager) advanceImage(ctx context.Context) {
	var id, status, owner string
	var body []byte
	var noveID int
	m.mu.Lock()
	err := m.store.conn.QueryRowContext(ctx, "SELECT id,status,owner,body,nove_id FROM image_jobs WHERE status IN ('queued','running') ORDER BY rowid LIMIT 1").Scan(&id, &status, &owner, &body, &noveID)
	if err == nil && status == "queued" {
		_, err = m.store.conn.ExecContext(ctx, "UPDATE image_jobs SET status='running',detail='submission unconfirmed; automatic resubmission disabled' WHERE id=?", id)
	}
	m.mu.Unlock()
	if err != nil {
		return
	}
	fail := func(msg string) {
		m.imageUpdate(ctx, "UPDATE image_jobs SET status='failed',body='',detail=? WHERE id=?", msg, id)
	}
	if status == "queued" {
		endpoint := "/api/generate"
		var route struct {
			Init json.RawMessage `json:"init_png"`
		}
		if json.Unmarshal(body, &route) != nil {
			fail("invalid stored generation request")
			return
		}
		if route.Init != nil {
			endpoint += "/artifact-edit"
		}
		data, code, err := noveRequest(ctx, "POST", endpoint, body, 65536)
		if code == 404 && endpoint != "/api/generate" {
			fail("Nove artifact edit endpoint unavailable")
			return
		}
		if code == 400 || code == 422 || code == 409 {
			fail(fmt.Sprintf("Nove rejected request (HTTP %d)", code))
			return
		}
		var receipt struct {
			ID       int
			Actual   json.RawMessage
			PromptID string `json:"prompt_id"`
		}
		if err != nil || code != 200 || json.Unmarshal(data, &receipt) != nil || receipt.ID <= 0 {
			return
		}
		m.imageUpdate(ctx, "UPDATE image_jobs SET nove_id=?,prompt_id=?,actual=?,detail='' WHERE id=?", receipt.ID, receipt.PromptID, []byte(receipt.Actual), id)
		return
	}
	if noveID == 0 {
		return
	}
	data, code, err := noveRequest(ctx, "GET", fmt.Sprintf("/api/jobs/image/%d", noveID), nil, 65536)
	if code == 404 {
		m.imageUpdate(ctx, "UPDATE image_jobs SET detail='Nove ID missing; awaiting reconciliation' WHERE id=?", id)
		return
	}
	if err != nil || code != 200 {
		return
	}
	var state struct{ Status, Filename string }
	if json.Unmarshal(data, &state) != nil {
		return
	}
	switch state.Status {
	case "done":
	case "error", "failed", "cancelled":
		fail("Nove " + state.Status)
		return
	default:
		return
	}
	if !fs.ValidPath(state.Filename) || strings.ContainsAny(state.Filename, "\\:%?#") {
		fail("invalid output name")
		return
	}
	address := url.URL{Path: "/output/" + state.Filename}
	data, code, err = noveRequest(ctx, "GET", address.EscapedPath(), nil, MaxArtifactBytes)
	if errors.Is(err, errImageTooLarge) || code == 404 {
		fail("Nove output missing or exceeds artifact size limit")
		return
	}
	if err != nil || code != 200 {
		return
	}
	if _, err = png.DecodeConfig(bytes.NewReader(data)); err != nil {
		fail("invalid output PNG")
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	tx, err := m.store.conn.BeginTx(ctx, nil)
	if err != nil {
		return
	}
	defer tx.Rollback()
	if err = reserveArtifacts(ctx, tx, 1, len(data)); err != nil {
		return
	}
	artifact, err := newID()
	if err != nil {
		return
	}
	hash := sha256.Sum256(data)
	_, err = tx.ExecContext(ctx, "INSERT INTO artifacts(id,owner,name,mime_type,size,sha256,received,ready,expires_at) VALUES(?,?,'image.png','image/png',?,?,?,1,?)", artifact, owner, len(data), hex.EncodeToString(hash[:]), len(data), m.now().Add(Retention).UnixMilli())
	if err != nil {
		return
	}
	for off := 0; off < len(data); off += ArtifactChunkBytes {
		if insertArtifactChunk(ctx, tx, artifact, off, data[off:min(off+ArtifactChunkBytes, len(data))]) != nil {
			return
		}
	}
	if _, err = tx.ExecContext(ctx, "UPDATE image_jobs SET status='succeeded',artifact_id=?,body='' WHERE id=?", artifact, id); err == nil {
		_ = tx.Commit()
	}
}

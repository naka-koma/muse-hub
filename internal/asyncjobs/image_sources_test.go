package asyncjobs

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAuthorizedEditSnapshotAndReceipt(t *testing.T) {
	ctx := t.Context()
	db := filepath.Join(t.TempDir(), "jobs.db")
	m, e := Open(ctx, db, time.Minute)
	if e != nil {
		t.Fatal(e)
	}
	var picture bytes.Buffer
	if e = png.Encode(&picture, image.NewRGBA(image.Rect(0, 0, 8, 8))); e != nil {
		t.Fatal(e)
	}
	key := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{3}, 32))
	sum := sha256.Sum256(picture.Bytes())
	data := base64.StdEncoding.EncodeToString(picture.Bytes())
	state, e := m.UploadArtifact(ctx, ArtifactUpload{Name: "fixture.png", MIME: "image/png", Size: picture.Len(), SHA256: hex.EncodeToString(sum[:]), Key: key, RequestID: "example", Data: data})
	if e != nil {
		t.Fatal(e)
	}
	ref := &ImageReference{ID: state.ID, Key: key}
	zero := 0.0
	ticket, e := m.SubmitImage(ctx, ImageInput{Prompt: "teapot", InitImage: ref, MaskImage: ref, Denoise: &zero})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = m.store.conn.ExecContext(ctx, "DELETE FROM artifacts WHERE id=?", ref.ID); e != nil {
		t.Fatal(e)
	}
	if e = m.Close(); e != nil {
		t.Fatal(e)
	}
	m, e = Open(ctx, db, time.Minute)
	if e != nil {
		t.Fatal(e)
	}
	defer m.Close()
	old := noveClient
	defer func() { noveClient = old }()
	calls := 0
	noveClient = &http.Client{Transport: imageTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Path != "/api/generate/artifact-edit" {
			t.Fatal(r.URL.Path)
		}
		var body map[string]any
		if e := json.NewDecoder(r.Body).Decode(&body); e != nil {
			t.Fatal(e)
		}
		if body["denoise"] != float64(0) || body["mask_png"] != data || body["init_png"] != data || body["width"] != float64(8) {
			t.Fatal("invalid snapshot")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"id":1,"prompt_id":"fixed","actual":{"denoise":0,"mask_used":true,"seed":88}}`))}, nil
	})}
	m.advanceImage(ctx)
	result, e := m.ImageResult(ctx, ticket.ID)
	if e != nil || calls != 1 || result.Actual == nil || result.Actual.Denoise == nil || *result.Actual.Denoise != 0 || result.Actual.MaskUsed == nil || !*result.Actual.MaskUsed {
		t.Fatal("missing actual settings", e)
	}
}

package tools

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nakakoma/muse-hub/internal/asyncjobs"
	"image"
	"image/png"
	"path/filepath"
	"testing"
	"time"
)

func TestMCPArtifactImageValidation(t *testing.T) {
	m, err := asyncjobs.Open(t.Context(), filepath.Join(t.TempDir(), "jobs.db"), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	// Register the actual tool handler. Every submitted case below is rejected
	// before enqueue, so the periodic worker has nothing to dispatch.
	srv := mcp.NewServer(&mcp.Implementation{Name: "fixture", Version: "1"}, nil)
	registerImageTools(srv, m)
	cs := connectModelTest(t, srv)
	var b bytes.Buffer
	png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 8, 8)))
	sum := sha256.Sum256(b.Bytes())
	key := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32))
	state, err := m.UploadArtifact(t.Context(), asyncjobs.ArtifactUpload{Name: "fixture.png", MIME: "image/png", Size: b.Len(), SHA256: hex.EncodeToString(sum[:]), Key: key, RequestID: "fixture", Data: base64.StdEncoding.EncodeToString(b.Bytes())})
	if err != nil {
		t.Fatal(err)
	}
	ref := map[string]any{"artifact_id": state.ID, "artifact_key": key}
	for _, args := range []map[string]any{{"mask_image": ref}, {"init_image": "https://example.invalid/"}, {"init_image": ref, "denoise": 1.1}, {"init_image": ref, "height": 16}, {"init_image": map[string]any{"artifact_id": state.ID, "artifact_key": base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{2}, 32))}}} {
		args["prompt"] = "test"
		res, e := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "generate_image", Arguments: args})
		if e == nil && !res.IsError {
			t.Fatal("unexpected acceptance")
		}
	}
}

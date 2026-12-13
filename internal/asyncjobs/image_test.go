package asyncjobs

import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"image/png"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type imageTransport func(*http.Request) (*http.Response, error)

func (f imageTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestImageResumeAndDownload(t *testing.T) {
	const receipt = `{"id":7,"prompt_id":"abc","actual":{"checkpoint":"example","seed":123,"steps":4,"width":1,"height":1,"loras":[]}}`
	ctx := context.Background()
	var picture bytes.Buffer
	if err := png.Encode(&picture, image.NewRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	calls := 0
	client := noveClient
	defer func() { noveClient = client }()
	noveClient = &http.Client{Transport: imageTransport(func(r *http.Request) (*http.Response, error) {
		var body io.Reader
		switch r.URL.Path {
		case "/api/generate":
			calls++
			body = strings.NewReader(receipt)
		case "/api/jobs/image/7":
			body = strings.NewReader(`{"status":"done","filename":"demo/image.png"}`)
		case "/output/demo/image.png":
			body = bytes.NewReader(picture.Bytes())
		default:
			t.Fatalf("unexpected request %v", r.URL)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(body)}, nil
	})}
	db := filepath.Join(t.TempDir(), "jobs.db")
	m, err := Open(ctx, db, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	ticket, err := m.SubmitImage(ctx, ImageInput{Prompt: "teapot"})
	if err != nil {
		t.Fatal(err)
	}
	m.advanceImage(ctx)
	if err = m.Close(); err != nil {
		t.Fatal(err)
	}
	m, err = Open(ctx, db, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	m.advanceImage(ctx)
	result, err := m.ImageResult(ctx, ticket.ID)
	if err != nil || result.Status != "succeeded" || calls != 1 || result.Actual.Seed != 123 {
		t.Fatalf("%+v %v POSTs=%d", result, err, calls)
	}
	owner, _ := ArtifactOwner(ticket.Key)
	chunk, err := m.DownloadArtifact(ctx, owner, result.ArtifactID, 0)
	if err != nil || chunk.Data != base64.StdEncoding.EncodeToString(picture.Bytes()) {
		t.Fatalf("download %v", err)
	}
}

func TestUnconfirmedImageBlocksFollowingJobAfterRestart(t *testing.T) {
	ctx := context.Background()
	db := filepath.Join(t.TempDir(), "jobs.db")
	m, err := Open(ctx, db, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	first, err := m.SubmitImage(ctx, ImageInput{Prompt: "first"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := m.SubmitImage(ctx, ImageInput{Prompt: "second"})
	if err != nil {
		t.Fatal(err)
	}
	// Simulate termination after the durable dispatch marker and before the receipt.
	if _, err = m.store.conn.ExecContext(ctx, "UPDATE image_jobs SET status='running' WHERE id=?", first.ID); err != nil {
		t.Fatal(err)
	}
	if err = m.Close(); err != nil {
		t.Fatal(err)
	}
	m, err = Open(ctx, db, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	old := noveClient
	defer func() { noveClient = old }()
	noveClient = &http.Client{Transport: imageTransport(func(*http.Request) (*http.Response, error) {
		t.Fatal("unconfirmed job was resubmitted")
		return nil, nil
	})}
	m.advanceImage(ctx)
	r, err := m.ImageResult(ctx, second.ID)
	if err != nil || r.Status != "queued" {
		t.Fatalf("%+v %v", r, err)
	}
}

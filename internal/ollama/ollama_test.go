package ollama

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nakakoma/muse-hub/internal/asyncjobs"
)

func TestWorkerUsesLocalModelWithoutTools(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		var input map[string]json.RawMessage
		if err := json.Unmarshal(body, &input); err != nil {
			t.Error(err)
		}
		if string(input["model"]) != `"fixture:latest:local"` || r.Header.Get("Authorization") != "" {
			t.Error("expected a local model reference and no credential")
		}
		switch r.URL.Path {
		case "/api/show":
			_, _ = io.WriteString(w, `{"capabilities":["completion","thinking"]}`)
		case "/api/chat":
			if _, exists := input["tools"]; exists || string(input["think"]) != "false" || string(input["stream"]) != "false" ||
				!strings.Contains(string(input["messages"]), "水色") {
				t.Error("unexpected generation request")
			}
			_, _ = io.WriteString(w, `{"done":true,"message":{"role":"assistant","content":"水色"}}`)
		default:
			t.Error("unexpected request")
		}
	}))
	defer server.Close()
	worker, err := New(t.Context(), server.URL, "fixture:latest")
	if err != nil {
		t.Fatal(err)
	}
	answer, err := worker.Run(t.Context(), "Return the color.", "色は水色")
	if err != nil || answer != "水色" {
		t.Fatalf("answer = %q, error = %v", answer, err)
	}
}

func TestRejectsRemoteEndpointOrModel(t *testing.T) {
	if _, err := New(t.Context(), "http://192.0.2.10:11434", "fixture"); err == nil {
		t.Fatal("accepted a non-loopback endpoint")
	}
	if _, err := New(t.Context(), "", "fixture:cloud"); err == nil {
		t.Fatal("accepted an explicit cloud model")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"capabilities":["completion"],"remote_host":"https://example.com"}`)
	}))
	defer server.Close()
	if _, err := New(t.Context(), server.URL, "fixture"); err == nil {
		t.Fatal("accepted a model that reported a remote backend")
	}
}

func TestCancelReportsUnconfirmedInferenceStop(t *testing.T) {
	started := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if r.URL.Path == "/api/show" {
			_, _ = io.WriteString(w, `{"capabilities":["completion"]}`)
			return
		}
		close(started)
		<-r.Context().Done()
	}))
	defer server.Close()
	worker, err := New(t.Context(), server.URL, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := worker.Run(ctx, "2 + 3", "")
		done <- err
	}()
	<-started
	cancel()
	if err := <-done; !errors.Is(err, asyncjobs.ErrStopUnconfirmed) {
		t.Fatalf("expected unconfirmed stop, got %v", err)
	}
}

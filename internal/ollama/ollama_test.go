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
		if r.Header.Get("Authorization") != "" {
			t.Error("Ollama request included a credential")
		}
		if r.Method == http.MethodGet && r.URL.Path == "/api/tags" {
			_, _ = io.WriteString(w, `{"models":[{"name":"fixture:latest","capabilities":["completion"]},{"name":"alternate:latest","capabilities":["completion"]},{"name":"remote","remote_host":"https://example.com","capabilities":["completion"]},{"name":"embedding","capabilities":["embedding"]}]}`)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		var input map[string]json.RawMessage
		if err := json.Unmarshal(body, &input); err != nil {
			t.Error(err)
		}
		switch r.URL.Path {
		case "/api/show":
			switch string(input["model"]) {
			case `"fixture:latest:local"`:
				_, _ = io.WriteString(w, `{"capabilities":["completion","thinking"]}`)
			case `"alternate:latest:local"`:
				_, _ = io.WriteString(w, `{"capabilities":["completion"]}`)
			case `"remote:local"`:
				_, _ = io.WriteString(w, `{"capabilities":["completion"],"remote_host":"https://example.com"}`)
			default:
				t.Error("expected a local model reference")
			}
		case "/api/chat":
			if _, exists := input["tools"]; exists || string(input["stream"]) != "false" || !strings.Contains(string(input["messages"]), "水色") {
				t.Error("unexpected generation request")
			}
			switch string(input["model"]) {
			case `"fixture:latest:local"`:
				if string(input["think"]) != "false" {
					t.Error("thinking was not disabled")
				}
				_, _ = io.WriteString(w, `{"done":true,"message":{"role":"assistant","content":"水色"}}`)
			case `"alternate:latest:local"`:
				if _, exists := input["think"]; exists {
					t.Error("alternate model received an unsupported thinking option")
				}
				_, _ = io.WriteString(w, `{"done":true,"message":{"role":"assistant","content":"alternate response"}}`)
			default:
				t.Error("unexpected model for generation")
			}
		default:
			t.Error("unexpected request")
		}
	}))
	defer server.Close()
	worker, err := New(t.Context(), server.URL, "fixture:latest")
	if err != nil {
		t.Fatal(err)
	}
	answer, err := worker.Run(t.Context(), "Return the color.", "色は水色", "")
	if err != nil || answer != "水色" {
		t.Fatalf("answer = %q, error = %v", answer, err)
	}
	if models, err := worker.Models(t.Context()); err != nil || len(models) != 2 || models[0].ID != "fixture:latest" || !models[0].Default ||
		models[1].ID != "alternate:latest" || models[1].Default {
		t.Fatalf("models = %v, error = %v", models, err)
	}
	answer, err = worker.Run(t.Context(), "Return the color.", "色は水色", "alternate:latest")
	if err != nil || answer != "alternate response" {
		t.Fatalf("alternate answer = %q, error = %v", answer, err)
	}
	if _, err := worker.Run(t.Context(), "Return the color.", "色は水色", "remote"); err == nil {
		t.Fatal("configured a selected model that reports a remote backend")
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
		_, err := worker.Run(ctx, "2 + 3", "", "")
		done <- err
	}()
	<-started
	cancel()
	if err := <-done; !errors.Is(err, asyncjobs.ErrStopUnconfirmed) {
		t.Fatalf("expected unconfirmed stop, got %v", err)
	}
}

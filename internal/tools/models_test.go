package tools

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nakakoma/muse-hub/internal/modelcatalog"
)

func TestListModelsFiltersAgentsAndKeepsPartialResults(t *testing.T) {
	server := mcp.NewServer(&mcp.Implementation{Name: "model-test", Version: "1"}, nil)
	run := func(context.Context, string, string) (string, error) { return "5", nil }
	registerModels(server, slog.New(slog.DiscardHandler), map[string]DelegationAgent{
		"codex": {Run: run, AllowText: true, Models: func(context.Context) ([]modelcatalog.Model, error) {
			return nil, errors.New("provider offline")
		}},
		"ollama": {Run: run, AllowText: true, ConfiguredModel: "local-model", Models: func(context.Context) ([]modelcatalog.Model, error) {
			return []modelcatalog.Model{{ID: "local-model", Default: true}}, nil
		}},
	}, true)
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	ss, err := server.Connect(t.Context(), serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	cs, err := client.Connect(t.Context(), clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	list := func(args map[string]any) []any {
		t.Helper()
		res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "list_models", Arguments: args})
		if err != nil || res.IsError {
			t.Fatalf("tool failed: %v, %v", res, err)
		}
		return res.StructuredContent.(map[string]any)["agents"].([]any)
	}
	if entries := list(map[string]any{}); len(entries) != 2 || entries[0].(map[string]any)["status"] != "unavailable" {
		t.Fatal("failed lookup was not reported alongside the usable catalog")
	}
	entries := list(map[string]any{"agent": "ollama"})
	if len(entries) != 1 {
		t.Fatal("agent filter did not narrow the result")
	}
	entry := entries[0].(map[string]any)
	if entry["configured_model"] != "local-model" || entry["status"] != "available" || entry["text_requests"] != false {
		t.Fatalf("unexpected model availability: %v", entry)
	}
}

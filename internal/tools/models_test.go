package tools

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nakakoma/muse-hub/internal/asyncjobs"
	"github.com/nakakoma/muse-hub/internal/modelcatalog"
)

func TestListModelsFiltersAgentsAndKeepsPartialResults(t *testing.T) {
	server := mcp.NewServer(&mcp.Implementation{Name: "model-test", Version: "1"}, nil)
	run := func(context.Context, string, string, string) (string, error) { return "5", nil }
	registerModels(server, slog.New(slog.DiscardHandler), map[string]DelegationAgent{
		"codex": {Run: run, AllowText: true, Models: func(context.Context) ([]modelcatalog.Model, error) {
			return nil, errors.New("provider offline")
		}},
		"ollama": {Run: run, AllowText: true, ConfiguredModel: "local-model", Models: func(context.Context) ([]modelcatalog.Model, error) {
			return []modelcatalog.Model{{ID: "local-model", Default: true}}, nil
		}},
	}, true)
	cs := connectModelTest(t, server)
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
	if entry["configured_model"] != "local-model" || entry["status"] != "available" || entry["inference"] != "local" || entry["text_requests"] != false {
		t.Fatalf("unexpected model availability: %v", entry)
	}
}

func TestDelegateAppliesSelectableModel(t *testing.T) {
	manager, err := asyncjobs.Open(t.Context(), filepath.Join(t.TempDir(), "jobs.sqlite"), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close() })
	server := mcp.NewServer(&mcp.Implementation{Name: "model-test", Version: "1"}, nil)
	RegisterDelegation(server, manager, slog.New(slog.DiscardHandler), nil, false, nil, map[string]DelegationAgent{
		"ollama": {
			AllowText: true,
			Models: func(context.Context) ([]modelcatalog.Model, error) {
				return []modelcatalog.Model{{ID: "sample:latest"}}, nil
			},
			Run: func(_ context.Context, _, _, model string) (string, error) { return "selected " + model, nil },
		},
	}, nil)
	cs := connectModelTest(t, server)
	args := map[string]any{"agent": "ollama", "model": "unlisted:latest", "task": "Sample task", "data_category": []string{"code"}, "request_id": "model-selection"}
	call := func(name string, input map[string]any) *mcp.CallToolResult {
		t.Helper()
		res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: input})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	assertToolError := func(res *mcp.CallToolResult, want string) {
		t.Helper()
		if !res.IsError || res.Content[0].(*mcp.TextContent).Text != want {
			t.Fatalf("response = %+v, want %s", res, want)
		}
	}
	assertToolError(call("delegate", args), "model_not_available")
	args["model"] = "sample:latest"
	res := call("delegate", args)
	if res.IsError {
		t.Fatalf("selected model was refused: %+v", res)
	}
	id := res.StructuredContent.(map[string]any)["job_id"]
	args["model"] = "unlisted:latest"
	assertToolError(call("delegate", args), "request_id_conflict")

	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		result := call("get_result", map[string]any{"job_id": id}).StructuredContent.(map[string]any)
		if result["status"] == "succeeded" {
			if result["model"] != "sample:latest" || result["result"] != "selected sample:latest" {
				t.Fatalf("selected model was not passed to the worker: %v", result)
			}
			return
		}
	}
	t.Fatal("job did not succeed")
}

func connectModelTest(t *testing.T, server *mcp.Server) *mcp.ClientSession {
	t.Helper()
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	ss, err := server.Connect(t.Context(), serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	cs, err := client.Connect(t.Context(), clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

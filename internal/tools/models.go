package tools

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nakakoma/muse-hub/internal/asyncjobs"
	"github.com/nakakoma/muse-hub/internal/modelcatalog"
)

type ListModelsInput struct {
	Agent string `json:"agent,omitempty" jsonschema:"optional filter for codex, claude, or ollama"`
}

type AgentModels struct {
	Agent           string               `json:"agent"`
	ConfiguredModel string               `json:"configured_model,omitempty"`
	TextRequests    bool                 `json:"text_requests"`
	Inference       string               `json:"inference"`
	Conversations   bool                 `json:"conversations"`
	ApprovalGate    bool                 `json:"approval_gate"`
	Artifacts       bool                 `json:"artifacts"`
	Status          string               `json:"status"`
	Models          []modelcatalog.Model `json:"models"`
}

type ListModelsOutput struct {
	Agents []AgentModels `json:"agents"`
}

func registerModels(server *mcp.Server, logger *slog.Logger, agents map[string]DelegationAgent, policyEnabled bool) {
	mcp.AddTool(server, &mcp.Tool{
		Name: "list_models", Description: "List enabled agents and their selectable models. Choose an agent and a model ID from the same entry, then pass both to delegate. Inference is local for Ollama and cloud for Claude and Codex.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, input ListModelsInput) (*mcp.CallToolResult, ListModelsOutput, error) {
		started := time.Now()
		filter := strings.TrimSpace(input.Agent)
		if filter != "" && agents[filter].Run == nil {
			logCall(logger, "list_models", "rejected", "", started)
			return nil, ListModelsOutput{}, asyncjobs.ErrInvalidInput
		}
		lookups := make([]chan AgentModels, 0, len(agents))
		for _, name := range delegationAgentNames {
			agent := agents[name]
			if agent.Run == nil || (filter != "" && name != filter) {
				continue
			}
			done := make(chan AgentModels, 1)
			lookups = append(lookups, done)
			go func() {
				inference := "cloud"
				if name == "ollama" {
					inference = "local"
				}
				list := AgentModels{Agent: name, ConfiguredModel: agent.ConfiguredModel, Inference: inference,
					TextRequests: agent.AllowText && !policyEnabled, Conversations: agent.AllowText && !policyEnabled && agent.Conversation != nil,
					ApprovalGate: name == "codex" && agent.AllowText && !policyEnabled && agent.Conversation != nil,
					Artifacts:    name == "codex" && agent.AllowText && !policyEnabled,
					Status:       "unavailable", Models: []modelcatalog.Model{}}
				if agent.Models != nil {
					lookup, cancel := context.WithTimeout(ctx, 5*time.Second)
					models, err := agent.Models(lookup)
					cancel()
					if err == nil {
						list.Status = "available"
						if models != nil {
							list.Models = models
						}
					}
				}
				done <- list
			}()
		}
		out := ListModelsOutput{Agents: make([]AgentModels, 0, len(lookups))}
		for _, done := range lookups {
			select {
			case result := <-done:
				out.Agents = append(out.Agents, result)
			case <-ctx.Done():
				return nil, ListModelsOutput{}, ctx.Err()
			}
		}
		logCall(logger, "list_models", "allowed", "", started)
		return nil, out, nil
	})
}

package server

import (
	"context"
	"log/slog"
	"net/http"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nakakoma/muse-hub/internal/asyncjobs"
	"github.com/nakakoma/muse-hub/internal/auth"
	"github.com/nakakoma/muse-hub/internal/jobs"
	"github.com/nakakoma/muse-hub/internal/modelcatalog"
	"github.com/nakakoma/muse-hub/internal/policy"
	"github.com/nakakoma/muse-hub/internal/tools"
)

type Features struct {
	Ask                    *tools.Ask
	Jobs                   *asyncjobs.Manager
	Policy                 *policy.Policy
	Approvals              bool
	DelegateRunner         func(context.Context) (string, error)
	CodexRunner            func(context.Context, string, string, string) (string, error)
	CodexText              bool
	CodexModels            func(context.Context) ([]modelcatalog.Model, error)
	CodexConversation      *tools.ConversationWorker
	ClaudeRunner           func(context.Context, string, string, string) (string, error)
	ClaudeText             bool
	ClaudeModels           func(context.Context) ([]modelcatalog.Model, error)
	ClaudeConversation     *tools.ConversationWorker
	OllamaRunner           func(context.Context, string, string, string) (string, error)
	OllamaText             bool
	OllamaModels           func(context.Context) ([]modelcatalog.Model, error)
	OllamaModel            string
	ConversationWorkspaces map[string]string
}

func NewHandler(authConfig auth.Config, tailscaleHost string, logger *slog.Logger, features Features) http.Handler {
	var options mcp.ServerOptions
	if features.Jobs != nil {
		options.Instructions = "For delegation, call list_models first. Select an available agent and one of its model IDs for the task. " +
			"Use an agent with text_requests enabled for general prompts. When the user requires local inference, select an agent with inference=local or report that none is available. " +
			"Pass the chosen agent and model to delegate, then use get_result with the returned job ID. " +
			"For an explicitly requested saved conversation, use an agent advertising conversations. Keep the returned conversation_id. Resume only if the current conversation identifies it unambiguously."
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "muse-hub", Version: "0.1.0"}, &options)
	if features.Jobs != nil {
		tools.Register(server, nil, logger)
		agents := map[string]tools.DelegationAgent{
			"codex":  {Run: features.CodexRunner, AllowText: features.CodexText, Models: features.CodexModels, Conversation: features.CodexConversation},
			"claude": {Run: features.ClaudeRunner, AllowText: features.ClaudeText, Models: features.ClaudeModels, Conversation: features.ClaudeConversation},
			"ollama": {Run: features.OllamaRunner, AllowText: features.OllamaText, Models: features.OllamaModels, ConfiguredModel: features.OllamaModel},
		}
		tools.RegisterDelegation(server, features.Jobs, logger, features.Policy, features.Approvals, features.DelegateRunner, agents, features.ConversationWorkspaces)
	} else {
		tools.Register(server, jobs.NewManager(), logger)
		if features.Ask != nil {
			features.Ask.Register(server, logger)
		}
	}
	mcpHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
	var handler http.Handler = mcpHandler
	if tailscaleHost != "" {
		originProtection := http.NewCrossOriginProtection()
		handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.EqualFold(r.Host, tailscaleHost) {
				if err := originProtection.Check(r); err != nil {
					http.Error(w, "forbidden origin", http.StatusForbidden)
					return
				}
				// Tailscale Serve preserves Host. Normalize only the configured authority
				// so the SDK's localhost guard still checks every other request.
				r = r.WithContext(r.Context())
				r.Host = "localhost"
			}
			mcpHandler.ServeHTTP(w, r)
		})
	}
	return authConfig.Middleware(handler, logger)
}

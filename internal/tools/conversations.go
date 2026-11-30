package tools

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nakakoma/muse-hub/internal/asyncjobs"
	"github.com/nakakoma/muse-hub/internal/modelcatalog"
)

func submitConversation(ctx context.Context, manager *asyncjobs.Manager, agent DelegationAgent, input DelegateInput,
	workspaces map[string]string, textAllowed bool, parentJobID string) (asyncjobs.ConversationReceipt, error) {
	if !textAllowed || input.Session != "" || (input.Model != "" && !modelcatalog.ValidID(input.Model)) {
		return asyncjobs.ConversationReceipt{}, asyncjobs.ErrInvalidInput
	}
	worker := agent.Conversation
	if worker == nil {
		return asyncjobs.ConversationReceipt{}, errors.New("conversation_agent_unsupported")
	}
	fingerprint, err := json.Marshal(input)
	if err != nil {
		return asyncjobs.ConversationReceipt{}, asyncjobs.ErrInvalidInput
	}
	submission := asyncjobs.ConversationSubmission{
		ConversationRequest: *input.Conversation,
		ParentJobID:         parentJobID,
		ApprovalGate:        input.ApprovalGate != nil,
		RequestID:           input.RequestID, WorkKey: string(fingerprint), Agent: input.Agent,
		Backend: worker.Backend, Model: input.Model, Workspaces: workspaces, ContainerDir: worker.ContainerDir,
		Run: func(ctx context.Context, turn asyncjobs.ConversationTurn) (asyncjobs.ConversationAnswer, error) {
			if input.ApprovalGate != nil {
				return runApprovedConversation(ctx, worker, input.Task, input.Context, turn)
			}
			return worker.Run(ctx, input.Task, input.Context, turn)
		},
	}
	if input.Conversation.Action != "resume" || input.Model != "" {
		submission.SelectModel = func(ctx context.Context) (string, error) { return selectModel(ctx, agent, input.Model) }
	}
	return manager.SubmitConversation(ctx, submission)
}

func selectModel(ctx context.Context, agent DelegationAgent, requested string) (string, error) {
	if agent.Models == nil {
		return "", errors.New("model_catalog_unavailable")
	}
	lookup, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	models, err := agent.Models(lookup)
	if err != nil {
		return "", errors.New("model_catalog_unavailable")
	}
	index := slices.IndexFunc(models, func(model modelcatalog.Model) bool {
		return (requested == "" && model.Default) || model.ID == requested
	})
	if index >= 0 {
		return models[index].ID, nil
	}
	if requested == "" {
		return "", errors.New("conversation_model_required")
	}
	return "", errors.New("model_not_available")
}

type listConversationsOutput struct {
	Conversations []asyncjobs.ConversationSummary `json:"conversations"`
}

type detachConversationInput struct {
	ID string `json:"conversation_id" jsonschema:"Hub conversation ID returned by delegate"`
}

func registerConversations(server *mcp.Server, manager *asyncjobs.Manager, logger *slog.Logger) {
	mcp.AddTool(server, &mcp.Tool{Name: "list_conversations", Description: "List saved conversations by most recent successful turn. Use the ID to continue an unambiguous match.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, listConversationsOutput, error) {
			started := time.Now()
			conversations, err := manager.ListConversations(ctx)
			logDelegation(logger, "list_conversations", "", started, err)
			return nil, listConversationsOutput{Conversations: conversations}, err
		})
	mcp.AddTool(server, &mcp.Tool{Name: "detach_conversation", Description: "Remove the Hub conversation and its agent links after the user asks. Agent profile histories remain.",
		Annotations: &mcp.ToolAnnotations{IdempotentHint: true}},
		func(ctx context.Context, _ *mcp.CallToolRequest, in detachConversationInput) (*mcp.CallToolResult, asyncjobs.DetachedConversation, error) {
			started := time.Now()
			out, err := manager.DetachConversation(ctx, in.ID)
			logDelegation(logger, "detach_conversation", "", started, err)
			return nil, out, err
		})
}

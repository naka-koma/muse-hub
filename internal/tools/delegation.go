package tools

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nakakoma/muse-hub/internal/asyncjobs"
	"github.com/nakakoma/muse-hub/internal/modelcatalog"
	"github.com/nakakoma/muse-hub/internal/policy"
)

type DelegateInput struct {
	Agent           string                         `json:"agent" jsonschema:"use dummy, codex, claude, or ollama when configured"`
	Model           string                         `json:"model,omitempty" jsonschema:"optional model ID from list_models for the selected agent"`
	Task            string                         `json:"task" jsonschema:"use 2 + 3 for the arithmetic probe, or up to 4096 UTF-8 bytes in text mode"`
	Context         string                         `json:"context,omitempty" jsonschema:"optional reference text, up to 16384 UTF-8 bytes in text mode"`
	DataCategory    []string                       `json:"data_category" jsonschema:"use [code]"`
	RequestID       string                         `json:"request_id" jsonschema:"a unique ID for the request; reuse it only when retrying the same request"`
	Session         string                         `json:"session,omitempty" jsonschema:"optional session ID; only one job can run in a session at a time"`
	Resource        string                         `json:"resource,omitempty" jsonschema:"optional resource alias; use arithmetic for the synthetic probe"`
	Conversation    *asyncjobs.ConversationRequest `json:"conversation,omitempty" jsonschema:"opt in to a saved conversation or continue an existing one"`
	ApprovalGate    *approvalGateInput             `json:"approval_gate,omitempty" jsonschema:"pause before producing the requested text"`
	InputArtifacts  []string                       `json:"input_artifacts,omitempty"`
	OutputArtifacts []artifactOutputSpec           `json:"output_artifacts,omitempty"`
	ArtifactKey     string                         `json:"artifact_key,omitempty"`
}

const maxAgentTask, maxAgentContext = 4 * 1024, 16 * 1024

type DelegatedJobInput struct {
	JobID       string `json:"job_id" jsonschema:"job ID returned by delegate"`
	ArtifactKey string `json:"artifact_key,omitempty"`
}

type ListJobsOutput struct {
	Jobs []asyncjobs.Snapshot `json:"jobs"`
}

type DelegationAgent struct {
	Run             func(context.Context, string, string, string) (string, error)
	AllowText       bool
	ConfiguredModel string
	Models          func(context.Context) ([]modelcatalog.Model, error)
	Conversation    *ConversationWorker
}

type ConversationWorker struct {
	Run          asyncjobs.ConversationRunner
	Backend      string
	ContainerDir string
	ReadHistory  func(context.Context, string) (asyncjobs.SessionHistory, error)
}

var delegationAgentNames = [...]string{"codex", "claude", "ollama"}

func RegisterDelegation(server *mcp.Server, manager *asyncjobs.Manager, logger *slog.Logger, rules *policy.Policy, approvals bool,
	dummyRunner func(context.Context) (string, error), agents map[string]DelegationAgent, workspaces map[string]string) {
	if dummyRunner == nil {
		dummyRunner = runDummyDelegation
	}
	description := "Start an asynchronous dummy job and return its ID. Use agent dummy, task 2 + 3, empty context, and data_category [code]."
	enabled := false
	conversations := false
	for _, name := range delegationAgentNames {
		agent := agents[name]
		if agent.Run == nil {
			continue
		}
		enabled = true
		if agent.Models != nil {
			agent.Models = modelcatalog.Cached(agent.Models)
			agents[name] = agent
		}
		if agent.AllowText && rules == nil {
			description += " Use agent " + name + " with a text task and optional reference context. Send only text approved for sharing."
			conversations = conversations || agent.Conversation != nil
		} else {
			description += " Use agent " + name + " for the same fixed arithmetic probe."
		}
	}
	if enabled {
		description += " Call list_models to choose an agent and an optional model for the task. Use a new request_id if the chosen agent or model changes."
	}
	if conversations {
		description += " Use the optional conversation object only for an explicitly requested continuation: action start creates a conversation, add_agent links a new agent, and resume continues the selected agent's history. Omit model on resume to keep that agent's saved model."
		registerConversations(server, manager, logger)
		registerReviewWorkflow(server, manager, logger, agents, workspaces)
	}
	if codex := agents["codex"]; rules == nil && codex.AllowText && codex.Run != nil && codex.Conversation != nil && codex.Conversation.ReadHistory != nil {
		registerSessionSummary(server, manager, logger, codex)
	}
	gate := policyGate{policy: rules, manager: manager}
	if rules == nil {
		description += " Opt into approval_gate with operation produce_text for Codex or the dummy fixture. Use resolve_approval to approve or reject the pending plan."
		registerExecutionApproval(server, manager, logger)
		registerArtifacts(server, manager, logger)
		registerImageTools(server, manager)
	}
	registerModels(server, logger, agents, rules != nil)
	if rules != nil {
		gate.register(server)
		gate.registerReview(server, logger)
		if approvals {
			gate.registerProposals(server)
		}
	}
	mcp.AddTool(server, &mcp.Tool{
		Name:        "delegate",
		Description: description,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, input DelegateInput) (*mcp.CallToolResult, StartJobOutput, error) {
		started := time.Now()
		resource := input.Resource
		if resource == "" {
			resource = arithmeticResource
		}
		runner, workKey := dummyRunner, "synthetic-sum-v1"
		agent := agents[input.Agent]
		hasAgent := agent.Run != nil
		if hasAgent {
			runner = func(ctx context.Context) (string, error) {
				return agent.Run(ctx, input.Task, input.Context, input.Model)
			}
			workKey = input.Agent + "-synthetic-sum-v1"
		}
		codeInput := len(input.DataCategory) == 1 && input.DataCategory[0] == "code" && resource == arithmeticResource
		verified := (input.Agent == "dummy" || hasAgent) && codeInput &&
			strings.TrimSpace(input.Task) == "2 + 3" && input.Context == ""
		textInput := agent.AllowText && hasAgent && codeInput && strings.TrimSpace(input.Task) != "" &&
			len(input.Task) <= maxAgentTask && len(input.Context) <= maxAgentContext
		if err := gate.check(ctx, "delegate", policy.Access{
			Agent: input.Agent, Operation: "consult", Resource: resource,
			Portions: []policy.Portion{{Categories: input.DataCategory, Level: policy.Full}},
		}, verified && input.Conversation == nil && input.ApprovalGate == nil && input.ArtifactKey == "" && len(input.InputArtifacts) == 0 && len(input.OutputArtifacts) == 0); err != nil {
			return nil, StartJobOutput{}, err
		}
		if !verified && !textInput {
			logCall(logger, "delegate", "rejected", "", started)
			return nil, StartJobOutput{}, asyncjobs.ErrInvalidInput
		}
		if input.ApprovalGate != nil {
			if err := prepareApproval(&input, agent); err != nil {
				logCall(logger, "delegate", "rejected", "", started)
				return nil, StartJobOutput{}, err
			}
		}
		owner, err := validateArtifactDelegate(input, agent)
		if err != nil {
			return nil, StartJobOutput{}, err
		}
		if input.Conversation != nil {
			receipt, err := submitConversation(ctx, manager, agent, input, workspaces, textInput, "")
			logDelegation(logger, "delegate", receipt.JobID, started, err)
			return nil, StartJobOutput{JobID: receipt.JobID, ConversationID: receipt.ConversationID}, err
		}
		if !verified {
			// The task length separates the two fields without ambiguous delimiters.
			workKey = input.Agent + "-text-v1:" + strconv.Itoa(len(input.Task)) + ":" + input.Task + input.Context
		}
		if input.ApprovalGate != nil {
			workKey = "execution-gate-v1:" + workKey
			runner = gatedDummyRunner(runner)
		}
		if owner != "" {
			copy := input
			copy.ArtifactKey = owner
			data, _ := json.Marshal(copy)
			workKey = "artifact-job-v1:" + string(data)
			runner = func(ctx context.Context) (string, error) {
				return runWithArtifacts(ctx, manager, input, owner, func(ctx context.Context, task, reference string) (string, error) {
					return agent.Run(ctx, task, reference, input.Model)
				})
			}
		}
		var validate func(context.Context) error
		if input.Model != "" {
			if !hasAgent || agent.Models == nil || !modelcatalog.ValidID(input.Model) {
				logCall(logger, "delegate", "rejected", "", started)
				return nil, StartJobOutput{}, asyncjobs.ErrInvalidInput
			}
			modelID := input.Model
			workKey = "model:" + strconv.Itoa(len(modelID)) + ":" + modelID + workKey
			validate = func(ctx context.Context) error {
				_, err := selectModel(ctx, agent, modelID)
				return err
			}
		}
		id, err := manager.Submit(ctx, asyncjobs.Submission{
			RequestID: input.RequestID, Session: input.Session, Agent: input.Agent, Model: input.Model,
			WorkKey: workKey, Unverified: !verified || input.ApprovalGate != nil || owner != "", ApprovalGate: input.ApprovalGate != nil,
			ArtifactOwner: owner, Validate: validate, Run: runner,
		})
		logDelegation(logger, "delegate", id, started, err)
		return nil, StartJobOutput{JobID: id}, err
	})
	mcp.AddTool(server, &mcp.Tool{
		Name: "get_result", Description: "Return the status and completed result of a delegated job.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, input DelegatedJobInput) (*mcp.CallToolResult, JobResultOutput, error) {
		started := time.Now()
		job, err := manager.Get(ctx, input.JobID)
		if err != nil {
			logDelegation(logger, "get_result", "", started, err)
			return nil, JobResultOutput{}, err
		}
		if err := authorizeArtifactJob(job, input.ArtifactKey); err != nil {
			return nil, JobResultOutput{}, err
		}
		out := JobResultOutput{Snapshot: job}
		if job.ReviewSession != "" {
			if err := gate.checkReviewRead(ctx, "get_review_result"); err != nil {
				return nil, JobResultOutput{}, err
			}
			if job.Result != nil {
				var summary ReviewSummary
				if err := json.Unmarshal([]byte(*job.Result), &summary); err != nil {
					return nil, JobResultOutput{}, asyncjobs.ErrUnavailable
				}
				out.Result, out.Review = nil, &summary
			}
		} else if err := gate.check(ctx, "get_result", arithmeticRead(job.Agent), !job.Unverified); err != nil {
			return nil, JobResultOutput{}, err
		}
		if job.SummaryJob && job.Result != nil {
			var summary asyncjobs.SessionSummaryResult
			if err := json.Unmarshal([]byte(*job.Result), &summary); err != nil {
				return nil, JobResultOutput{}, asyncjobs.ErrUnavailable
			}
			out.Result, out.SummaryScope = &summary.Text, &summary.Scope
		}
		if job.ReviewWorkflow {
			out.Workflow = &reviewWorkflowResult{}
			if job.Result != nil && json.Unmarshal([]byte(*job.Result), out.Workflow) != nil {
				return nil, JobResultOutput{}, asyncjobs.ErrUnavailable
			}
			switch job.Status {
			case asyncjobs.Cancelled, asyncjobs.TimedOut, asyncjobs.Interrupted:
				out.Workflow.Reason = string(job.Status)
			}
			if out.Workflow.Reason == "" {
				out.Workflow.Reason = string(job.Status)
			}
			out.Result = nil
		}
		out.Approval = job.Approval
		if job.Status == asyncjobs.Succeeded && job.ArtifactOwner != "" {
			out.Artifacts, err = manager.JobArtifacts(ctx, job.JobID, job.ArtifactOwner)
			if err != nil {
				return nil, JobResultOutput{}, err
			}
		}
		logDelegation(logger, "get_result", job.JobID, started, err)
		return nil, out, nil
	})
	mcp.AddTool(server, &mcp.Tool{
		Name: "get_progress", Description: "Poll a delegated job's state changes without waiting. Pass next_cursor to read subsequent events. Use get_result for the final answer.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, input progressInput) (*mcp.CallToolResult, asyncjobs.ProgressPage, error) {
		started := time.Now()
		job, err := manager.GetProgress(ctx, input.JobID)
		if err == nil {
			err = authorizeArtifactJob(job, input.ArtifactKey)
		}
		if err == nil {
			if job.ReviewSession != "" {
				err = gate.checkReviewRead(ctx, "get_review_result")
			} else {
				err = gate.check(ctx, "get_progress", arithmeticRead(job.Agent), !job.Unverified)
			}
		}
		var page asyncjobs.ProgressPage
		if err == nil {
			page, err = manager.ReadProgress(ctx, input.JobID, input.Cursor, input.Limit)
		}
		logDelegation(logger, "get_progress", job.JobID, started, err)
		return nil, page, err
	})
	mcp.AddTool(server, &mcp.Tool{
		Name: "cancel_job", Description: "Request cancellation and return the job status once its worker has stopped.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, input DelegatedJobInput) (*mcp.CallToolResult, asyncjobs.Snapshot, error) {
		started := time.Now()
		wait, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		before, err := manager.GetProgress(ctx, input.JobID)
		if err != nil {
			return nil, asyncjobs.Snapshot{}, err
		}
		if err := authorizeArtifactJob(before, input.ArtifactKey); err != nil {
			return nil, asyncjobs.Snapshot{}, err
		}
		job, err := manager.Cancel(wait, input.JobID)
		if rules != nil || job.ReviewSession != "" || job.SummaryJob || job.ReviewWorkflow {
			job.Result = nil
			job.ReviewSession = ""
		}
		if rules != nil {
			job.ConversationID, job.FailureCode, job.ParentJobID, job.ApprovalID = "", "", "", ""
		}
		logDelegation(logger, "cancel_job", job.JobID, started, err)
		return nil, job, err
	})
	mcp.AddTool(server, &mcp.Tool{
		Name: "list_jobs", Description: "Return the latest 100 delegated job summaries without their result bodies.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, input artifactKeyInput) (*mcp.CallToolResult, ListJobsOutput, error) {
		started := time.Now()
		if err := gate.check(ctx, "list_jobs", arithmeticRead("dummy"), true); err != nil {
			return nil, ListJobsOutput{}, err
		}
		list, err := manager.List(ctx)
		owner, keyErr := optionalArtifactOwner(input.ArtifactKey)
		if keyErr != nil {
			return nil, ListJobsOutput{}, keyErr
		}
		list = slices.DeleteFunc(list, func(job asyncjobs.Snapshot) bool { return job.ArtifactOwner != "" && job.ArtifactOwner != owner })
		if rules != nil {
			list = slices.DeleteFunc(list, func(job asyncjobs.Snapshot) bool { return job.Unverified })
		}
		for _, name := range delegationAgentNames {
			isAgent := func(job asyncjobs.Snapshot) bool { return job.Agent == name }
			if err == nil && slices.ContainsFunc(list, isAgent) {
				if err := gate.check(ctx, "list_jobs", arithmeticRead(name), true); err != nil {
					list = slices.DeleteFunc(list, isAgent)
				}
			}
		}
		if err == nil && slices.ContainsFunc(list, func(job asyncjobs.Snapshot) bool { return job.ReviewSession != "" }) {
			if err := gate.checkReviewRead(ctx, "list_review_jobs"); err != nil {
				list = slices.DeleteFunc(list, func(job asyncjobs.Snapshot) bool { return job.ReviewSession != "" })
			}
		}
		logDelegation(logger, "list_jobs", "", started, err)
		return nil, ListJobsOutput{Jobs: list}, err
	})
}

func runDummyDelegation(ctx context.Context) (string, error) {
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-timer.C:
		return "5", nil
	}
}

func logDelegation(logger *slog.Logger, tool, id string, started time.Time, err error) {
	if err != nil {
		logCall(logger, tool, "failed", "", started)
		return
	}
	logCall(logger, tool, "allowed", id, started)
}

type progressInput struct {
	JobID       string `json:"job_id" jsonschema:"job ID returned by delegate"`
	Cursor      int    `json:"cursor,omitempty" jsonschema:"next_cursor from an earlier check of this job"`
	Limit       int    `json:"limit,omitempty" jsonschema:"return at most this many events (1 to 64)"`
	ArtifactKey string `json:"artifact_key,omitempty"`
}

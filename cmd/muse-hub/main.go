package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/nakakoma/muse-hub/internal/asyncjobs"
	"github.com/nakakoma/muse-hub/internal/auth"
	"github.com/nakakoma/muse-hub/internal/claude"
	"github.com/nakakoma/muse-hub/internal/dummyworker"
	"github.com/nakakoma/muse-hub/internal/localops"
	"github.com/nakakoma/muse-hub/internal/modelcatalog"
	"github.com/nakakoma/muse-hub/internal/ollama"
	"github.com/nakakoma/muse-hub/internal/policy"
	"github.com/nakakoma/muse-hub/internal/server"
	"github.com/nakakoma/muse-hub/internal/tools"
)

func main() {
	if code, handled := dummyworker.Command(os.Args[1:]); handled {
		os.Exit(code)
	}
	if len(os.Args) > 1 {
		if os.Args[1] == "ops" {
			if err := localops.Command(context.Background(), os.Args[2:], os.Stdout); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			return
		}
		if os.Args[1] != "policy" {
			fmt.Fprintln(os.Stderr, errPolicyUsage)
			os.Exit(1)
		}
		if err := runPolicyCommand(context.Background(), os.Args[2:], os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	cfg, err := loadConfig()
	if err != nil {
		logger.Error("configuration rejected", "error", err.Error())
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var features server.Features
	if cfg.policyFile != "" {
		features.Policy, err = policy.Load(cfg.policyFile)
		if err != nil {
			logger.Error("policy configuration rejected", "error", err.Error())
			os.Exit(1)
		}
	}
	if cfg.claudeAskVolume != "" {
		startup, cancel := context.WithTimeout(ctx, 30*time.Second)
		adapter, err := claude.NewClaude(startup, cfg.claudeAskVolume)
		cancel()
		if err != nil {
			logger.Error("Claude ask startup rejected", "error", err.Error())
			os.Exit(1)
		}
		features.Ask, err = tools.NewAsk("claude", 35*time.Second, adapter.Ask)
		if err != nil {
			logger.Error("Claude ask startup rejected", "error", err.Error())
			os.Exit(1)
		}
	}
	if cfg.jobsDB != "" {
		if cfg.dummySubprocess {
			features.DelegateRunner = dummyworker.Run
		}
		if cfg.codexExe != "" {
			codexRunner, err := dummyworker.NewCodex(cfg.codexExe, cfg.codexHome)
			if err != nil {
				logger.Error("Codex startup rejected", "error", err.Error())
				os.Exit(1)
			}
			features.CodexRunner = func(ctx context.Context, task, reference, model string) (string, error) {
				result, err := codexRunner(ctx, task, reference, model)
				if err != nil && ctx.Err() == nil {
					logger.Warn("Codex job failed", "stage", err.Error())
				}
				return result, err
			}
			features.CodexModels = func(ctx context.Context) ([]modelcatalog.Model, error) {
				return dummyworker.ListCodexModels(ctx, cfg.codexExe, cfg.codexHome)
			}
			features.CodexConversation = &tools.ConversationWorker{
				Backend: conversationBackendKey("codex", cfg.codexHome),
				ReadHistory: func(ctx context.Context, threadID string) (asyncjobs.SessionHistory, error) {
					return dummyworker.ReadCodexHistory(ctx, cfg.codexExe, cfg.codexHome, threadID)
				},
				Run: func(ctx context.Context, task, reference string, turn asyncjobs.ConversationTurn) (asyncjobs.ConversationAnswer, error) {
					out, err := dummyworker.RunCodexConversation(ctx, cfg.codexExe, cfg.codexHome, task, reference, turn)
					if err != nil && ctx.Err() == nil {
						logger.Warn("Codex conversation job failed", "stage", err.Error())
					}
					return out, err
				},
			}
		}
		features.CodexText = cfg.codexText
		if cfg.claudeBackend != "" {
			startup, cancel := context.WithTimeout(ctx, 20*time.Second)
			agent, err := cfg.claudeAgent(startup)
			cancel()
			if err != nil {
				logger.Error("Claude startup rejected", "error", err.Error())
				os.Exit(1)
			}
			features.ClaudeRunner = func(ctx context.Context, task, reference, model string) (string, error) {
				result, err := agent.Run(ctx, task, reference, model)
				if err != nil && ctx.Err() == nil {
					logger.Warn("Claude job failed", "stage", err.Error())
				}
				return result, err
			}
			features.ClaudeText = cfg.claudeText
			features.ClaudeModels = agent.Models
			features.ClaudeConversation = agent.Conversation
		}
		if cfg.ollamaModel != "" {
			startup, cancel := context.WithTimeout(ctx, 8*time.Second)
			worker, err := ollama.New(startup, cfg.ollamaURL, cfg.ollamaModel)
			cancel()
			if err != nil {
				logger.Error("Ollama startup rejected", "error", err.Error())
				os.Exit(1)
			}
			features.OllamaRunner = worker.Run
			features.OllamaText = cfg.ollamaText
			features.OllamaModels = worker.Models
			features.OllamaModel = strings.TrimSuffix(cfg.ollamaModel, ":local")
		}
		startup, cancel := context.WithTimeout(ctx, 5*time.Second)
		features.ConversationWorkspaces = cfg.conversationWorkspaces
		features.Jobs, err = asyncjobs.Open(startup, cfg.jobsDB, 30*time.Second)
		if err == nil {
			features.Approvals = cfg.policyApprovals
			if cfg.policyApprovals {
				features.Policy, err = features.Jobs.InitializePolicy(startup, features.Policy)
			} else {
				var managed bool
				managed, err = features.Jobs.HasManagedPolicy(startup)
				if err == nil && managed {
					err = errors.New("managed policy database requires MUSE_HUB_POLICY_APPROVALS=1")
				}
			}
		}
		if err == nil && features.Policy != nil {
			err = features.Jobs.InvalidateReviewSessions(startup, features.Policy.Revision())
		}
		cancel()
		if err != nil {
			if features.Jobs != nil {
				_ = features.Jobs.Close()
			}
			logger.Error("job database startup rejected", "error", err.Error())
			os.Exit(1)
		}
		defer features.Jobs.Close()
	}

	listener, err := net.Listen("tcp", listenAddress(cfg.port))
	if err != nil {
		logger.Error("listen failed", "error", err.Error())
		os.Exit(1)
	}
	defer listener.Close()
	if os.Getenv("MUSE_HUB_LOCAL_OPS") == "1" {
		closeOps, err := localops.Start(features.Jobs)
		if err != nil {
			logger.Error("local operator endpoint startup failed")
			os.Exit(1)
		}
		defer closeOps()
	}
	logger.Info("server started", "address", listener.Addr().String(), "endpoint", "/mcp")

	httpServer := &http.Server{
		Handler:           server.NewHandler(cfg.auth, cfg.tailscaleHost, logger, features),
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(shutdownCtx)
	}()
	if err := httpServer.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Error("server stopped", "error", err.Error())
		os.Exit(1)
	}
}

type config struct {
	auth                   auth.Config
	port                   int
	tailscaleHost          string
	claudeAskVolume        string
	jobsDB                 string
	dummySubprocess        bool
	codexExe               string
	codexHome              string
	codexText              bool
	claudeVolume           string
	claudeBackend          string
	claudeExe              string
	claudeConfigDir        string
	claudeText             bool
	ollamaModel            string
	ollamaURL              string
	ollamaText             bool
	policyFile             string
	policyApprovals        bool
	conversationWorkspaces map[string]string
}

func conversationBackendKey(agent, profile string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(agent+"\x00"+profile)))
}

var tailscaleDNSName = regexp.MustCompile(`(?i)^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.ts\.net$`)

func validTailscaleHost(value string) bool {
	host, port, hasPort := strings.Cut(value, ":")
	if !tailscaleDNSName.MatchString(host) {
		return false
	}
	if !hasPort {
		return true
	}
	n, err := strconv.Atoi(port)
	return err == nil && n >= 1 && n <= 65535 && strconv.Itoa(n) == port
}

func listenAddress(port int) string {
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
}

func loadConfig() (config, error) {
	token := os.Getenv("MUSE_HUB_TOKEN")
	if token == "" {
		return config{}, fmt.Errorf("MUSE_HUB_TOKEN is required; generate one with the PowerShell command in README.md")
	}
	header := envOr("MUSE_HUB_AUTH_HEADER", "Authorization")
	scheme := envOr("MUSE_HUB_AUTH_SCHEME", "Bearer")
	authConfig := auth.Config{HeaderName: header, Scheme: scheme, Token: token}
	if err := authConfig.Validate(); err != nil {
		return config{}, err
	}
	port := 8787
	if raw := os.Getenv("MUSE_HUB_PORT"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 65535 {
			return config{}, fmt.Errorf("MUSE_HUB_PORT must be an integer from 1 to 65535")
		}
		port = parsed
	}
	tailscaleHost := strings.TrimSpace(os.Getenv("MUSE_HUB_TAILSCALE_HOST"))
	if tailscaleHost != "" && !validTailscaleHost(tailscaleHost) {
		return config{}, fmt.Errorf("MUSE_HUB_TAILSCALE_HOST must be a Tailscale DNS name, optionally followed by :port")
	}
	askVolume, err := settingWithAlias("MUSE_HUB_CLAUDE_ASK_VOLUME", "MUSE_HUB_PHASE1_AUTH_VOLUME")
	if err != nil {
		return config{}, err
	}
	if askVolume != "" && !claude.ValidVolumeName(askVolume) {
		return config{}, errors.New("MUSE_HUB_CLAUDE_ASK_VOLUME must be a Docker volume name")
	}
	jobsDB, err := jobsDBSetting()
	if err != nil {
		return config{}, err
	}
	if askVolume != "" && jobsDB != "" {
		return config{}, errors.New("configure either MUSE_HUB_CLAUDE_ASK_VOLUME for ask or MUSE_HUB_JOBS_DB for delegate")
	}
	dummySubprocess, err := settingWithAlias("MUSE_HUB_DUMMY_SUBPROCESS", "MUSE_HUB_PHASE2_SUBPROCESS")
	if err != nil {
		return config{}, err
	}
	if dummySubprocess != "" && dummySubprocess != "1" {
		return config{}, errors.New("MUSE_HUB_DUMMY_SUBPROCESS must be unset or 1")
	}
	if dummySubprocess == "1" && (jobsDB == "" || !dummyworker.Supported) {
		return config{}, errors.New("dummy subprocess mode requires Windows and MUSE_HUB_JOBS_DB")
	}
	codexExe := strings.TrimSpace(os.Getenv("MUSE_HUB_CODEX_EXE"))
	codexHome := strings.TrimSpace(os.Getenv("MUSE_HUB_CODEX_HOME"))
	if (codexExe == "") != (codexHome == "") {
		return config{}, errors.New("set both MUSE_HUB_CODEX_EXE and MUSE_HUB_CODEX_HOME to enable Codex")
	}
	if codexExe != "" && (jobsDB == "" || !dummyworker.Supported) {
		return config{}, errors.New("Codex delegation requires Windows and the job database")
	}
	codexText := strings.TrimSpace(os.Getenv("MUSE_HUB_CODEX_TEXT"))
	if codexText != "" && (codexText != "1" || codexExe == "") {
		return config{}, errors.New("MUSE_HUB_CODEX_TEXT requires configured Codex delegation and must be unset or 1")
	}
	claudeVolume := strings.TrimSpace(os.Getenv("MUSE_HUB_CLAUDE_AUTH_VOLUME"))
	claudeExe := strings.TrimSpace(os.Getenv("MUSE_HUB_CLAUDE_EXE"))
	claudeConfigDir := strings.TrimSpace(os.Getenv("MUSE_HUB_CLAUDE_CONFIG_DIR"))
	claudeBackend, err := selectClaudeBackend(strings.TrimSpace(os.Getenv("MUSE_HUB_CLAUDE_BACKEND")), claudeVolume, claudeExe, claudeConfigDir, jobsDB)
	if err != nil {
		return config{}, err
	}
	claudeText := strings.TrimSpace(os.Getenv("MUSE_HUB_CLAUDE_TEXT"))
	if claudeText != "" && (claudeText != "1" || claudeBackend == "") {
		return config{}, errors.New("MUSE_HUB_CLAUDE_TEXT requires configured Claude delegation and must be unset or 1")
	}
	ollamaModel := strings.TrimSpace(os.Getenv("MUSE_HUB_OLLAMA_MODEL"))
	ollamaURL := strings.TrimSpace(os.Getenv("MUSE_HUB_OLLAMA_URL"))
	ollamaText := strings.TrimSpace(os.Getenv("MUSE_HUB_OLLAMA_TEXT"))
	if (ollamaModel != "" && jobsDB == "") || (ollamaURL != "" && ollamaModel == "") {
		return config{}, errors.New("Ollama delegation requires MUSE_HUB_OLLAMA_MODEL and MUSE_HUB_JOBS_DB")
	}
	if ollamaText != "" && (ollamaText != "1" || ollamaModel == "") {
		return config{}, errors.New("MUSE_HUB_OLLAMA_TEXT requires configured Ollama delegation and must be unset or 1")
	}
	policyFile, err := settingWithAlias("MUSE_HUB_POLICY_FILE", "MUSE_HUB_PHASE3_POLICY")
	if err != nil {
		return config{}, err
	}
	if policyFile != "" && jobsDB == "" {
		return config{}, errors.New("MUSE_HUB_POLICY_FILE requires MUSE_HUB_JOBS_DB")
	}
	approvals, err := settingWithAlias("MUSE_HUB_POLICY_APPROVALS", "MUSE_HUB_PHASE5_APPROVALS")
	if err != nil {
		return config{}, err
	}
	if approvals != "" && approvals != "1" {
		return config{}, errors.New("MUSE_HUB_POLICY_APPROVALS must be unset or 1")
	}
	if approvals == "1" && policyFile == "" {
		return config{}, errors.New("policy approvals require MUSE_HUB_POLICY_FILE and MUSE_HUB_JOBS_DB")
	}
	workspaces, err := loadConversationWorkspaces(os.Getenv("MUSE_HUB_CONVERSATION_WORKSPACES"))
	if err != nil {
		return config{}, err
	}
	return config{auth: authConfig, port: port, tailscaleHost: tailscaleHost, claudeAskVolume: askVolume,
		jobsDB: jobsDB, dummySubprocess: dummySubprocess == "1", codexExe: codexExe, codexHome: codexHome, codexText: codexText == "1",
		claudeBackend: claudeBackend, claudeVolume: claudeVolume, claudeExe: claudeExe,
		claudeConfigDir: claudeConfigDir, claudeText: claudeText == "1",
		ollamaModel: ollamaModel, ollamaURL: ollamaURL, ollamaText: ollamaText == "1",
		policyFile: policyFile, policyApprovals: approvals == "1", conversationWorkspaces: workspaces}, nil
}

var workspaceAlias = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

func loadConversationWorkspaces(raw string) (map[string]string, error) {
	if raw == "" {
		return nil, nil
	}
	var workspaces map[string]string
	invalid := errors.New("MUSE_HUB_CONVERSATION_WORKSPACES must be a JSON object mapping aliases to absolute directory paths")
	if err := json.Unmarshal([]byte(raw), &workspaces); err != nil || workspaces == nil {
		return nil, invalid
	}
	for alias, path := range workspaces {
		if !workspaceAlias.MatchString(alias) || !filepath.IsAbs(path) {
			return nil, invalid
		}
	}
	return workspaces, nil
}

func selectClaudeBackend(backend, volume, executable, profile, jobsDB string) (string, error) {
	if backend == "" {
		nativeSettings := executable != "" || profile != ""
		switch {
		case volume != "" && nativeSettings:
			return "", errors.New("set MUSE_HUB_CLAUDE_BACKEND to docker or native to choose between the configured Claude backends")
		case volume != "":
			backend = "docker"
		case nativeSettings:
			backend = "native"
		default:
			return "", nil
		}
	}
	switch backend {
	case "docker":
		if !claude.ValidVolumeName(volume) {
			return "", errors.New("the Docker Claude backend requires a valid MUSE_HUB_CLAUDE_AUTH_VOLUME")
		}
	case "native":
		if !dummyworker.Supported || executable == "" || profile == "" {
			return "", errors.New("the native Claude backend requires Windows, MUSE_HUB_CLAUDE_EXE, and MUSE_HUB_CLAUDE_CONFIG_DIR")
		}
	default:
		return "", errors.New("MUSE_HUB_CLAUDE_BACKEND must be unset, docker, or native")
	}
	if jobsDB == "" {
		return "", errors.New("Claude delegation requires MUSE_HUB_JOBS_DB")
	}
	return backend, nil
}

func (cfg config) claudeAgent(ctx context.Context) (tools.DelegationAgent, error) {
	if cfg.claudeBackend == "native" {
		adapter, err := dummyworker.NewNativeClaude(ctx, cfg.claudeExe, cfg.claudeConfigDir)
		if err != nil {
			return tools.DelegationAgent{}, err
		}
		return tools.DelegationAgent{Run: adapter.Run, Conversation: &tools.ConversationWorker{
			Backend: conversationBackendKey("claude-native", cfg.claudeConfigDir), Run: adapter.Converse,
		}, Models: func(ctx context.Context) ([]modelcatalog.Model, error) {
			return dummyworker.ListNativeClaudeModels(ctx, cfg.claudeExe, cfg.claudeConfigDir)
		}}, nil
	}
	adapter, err := claude.NewClaude(ctx, cfg.claudeVolume)
	if err != nil {
		return tools.DelegationAgent{}, err
	}
	return tools.DelegationAgent{Run: adapter.Run, Models: adapter.Models, Conversation: &tools.ConversationWorker{
		Backend: conversationBackendKey("claude-docker", cfg.claudeVolume), ContainerDir: "/tmp", Run: adapter.Converse,
	}}, nil
}

func jobsDBSetting() (string, error) {
	return settingWithAlias("MUSE_HUB_JOBS_DB", "MUSE_HUB_PHASE2_DB")
}

func settingWithAlias(name, alias string) (string, error) {
	value := strings.TrimSpace(os.Getenv(name))
	legacy := strings.TrimSpace(os.Getenv(alias))
	if value == "" {
		return legacy, nil
	}
	if legacy != "" && value != legacy {
		return "", fmt.Errorf("%s conflicts with %s", name, alias)
	}
	return value, nil
}

func envOr(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}

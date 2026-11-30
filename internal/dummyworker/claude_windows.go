package dummyworker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/nakakoma/muse-hub/internal/asyncjobs"
	"github.com/nakakoma/muse-hub/internal/claude"
	"github.com/nakakoma/muse-hub/internal/modelcatalog"
	"golang.org/x/sys/windows"
)

const (
	claudeParentArg       = "--muse-hub-claude-parent"
	claudeModelsParentArg = "--muse-hub-claude-models"
	claudeConversationArg = "--muse-hub-claude-conversation"
)

type NativeClaude struct {
	binary, profile string
	busy            chan struct{}
}

// NewNativeClaude validates the executable and dedicated login without starting Docker.
func NewNativeClaude(ctx context.Context, binary, profile string) (*NativeClaude, error) {
	if !filepath.IsAbs(binary) || !strings.EqualFold(filepath.Ext(binary), ".exe") {
		return nil, errors.New("MUSE_HUB_CLAUDE_EXE must be the absolute path to a native Windows executable")
	}
	if info, err := os.Stat(binary); err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("Claude executable is unavailable")
	}
	info, err := os.Stat(profile)
	if !filepath.IsAbs(profile) || err != nil || !info.IsDir() {
		return nil, errors.New("MUSE_HUB_CLAUDE_CONFIG_DIR must be an existing absolute directory for the Hub login")
	}
	if home, err := os.UserHomeDir(); err == nil {
		defaultProfile := filepath.Join(home, ".claude")
		defaultInfo, statErr := os.Stat(defaultProfile)
		if strings.EqualFold(filepath.Clean(profile), defaultProfile) || (statErr == nil && os.SameFile(info, defaultInfo)) {
			return nil, errors.New("use a separate Claude configuration directory for Muse Hub")
		}
	}
	authStatus := exec.CommandContext(ctx, binary, "auth", "status", "--json")
	authStatus.Dir = profile
	authStatus.Env = claudeEnvironment(profile, profile)
	authStatus.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	authStatus.WaitDelay = time.Second
	data, err := authStatus.Output()
	var status struct {
		LoggedIn bool `json:"loggedIn"`
	}
	if err != nil || json.Unmarshal(data, &status) != nil || !status.LoggedIn {
		return nil, errors.New("sign in to Claude using the dedicated configuration directory")
	}
	return &NativeClaude{binary: binary, profile: profile, busy: make(chan struct{}, 1)}, nil
}

func (c *NativeClaude) Run(ctx context.Context, task, reference, model string) (string, error) {
	prompt, probe := claude.RequestPrompt(task, reference)
	data, err := c.run(ctx, claudeParentArg, prompt, model)
	if err != nil {
		return "", err
	}
	return claude.ParseAnswer(data, probe)
}

func (c *NativeClaude) Converse(ctx context.Context, task, reference string, turn asyncjobs.ConversationTurn) (asyncjobs.ConversationAnswer, error) {
	prompt, _ := claude.RequestPrompt(task, reference)
	data, err := c.run(ctx, claudeConversationArg, prompt, turn.Model, turn.WorkDir, turn.ThreadID)
	return claude.ReadConversation(data, err, turn.ThreadID)
}

func (c *NativeClaude) run(ctx context.Context, mode, prompt, model string, extra ...string) ([]byte, error) {
	select {
	case c.busy <- struct{}{}:
		defer func() { <-c.busy }()
	default:
		return nil, errors.New("a Claude job is already running")
	}
	return runProfileWorker(ctx, mode, c.binary, c.profile, prompt, model, extra...)
}

func ListNativeClaudeModels(ctx context.Context, binary, profile string) ([]modelcatalog.Model, error) {
	data, err := runProfileWorker(ctx, claudeModelsParentArg, binary, profile, claude.ModelRequest, "")
	if err != nil {
		return nil, err
	}
	return claude.ParseModels(data)
}

func runClaudeParent(mode, cancelArg, binary, dir, profile, inputArg, model, workDir, thread string) int {
	input := workerInput(inputArg)
	if input == nil {
		return 1
	}
	defer input.Close()
	args := []string{"--print", "--restricted", "--safe-mode", "--tools", "",
		"--disallowedTools", "*", "--strict-mcp-config", "--disable-slash-commands",
		"--settings", `{"disableAllHooks":true,"disableClaudeAiConnectors":true}`,
		"--max-turns", "1", "--output-format", "json"}
	if mode == claudeModelsParentArg {
		args = append(claude.ModelArguments(), "--restricted", "--safe-mode", "--disallowedTools", "*")
	} else if model != "" && model != "default" {
		args = append(args, "--model="+model)
	}
	if mode == claudeConversationArg {
		var err error
		args, err = claude.ConversationArguments(args, thread)
		if err != nil {
			return workerHistoryUnavailable
		}
	} else if mode == claudeParentArg {
		args = append(args, "--no-session-persistence")
	}
	cmd := exec.Command(binary, args...)
	cmd.Dir = workDir
	cmd.Env = claudeEnvironment(profile, dir)
	cmd.Stdin = input
	var output boundedClaudeOutput
	cmd.Stdout = &output
	cmd.WaitDelay = time.Second
	return runParent(cancelArg, cmd, func(err error) int {
		if err != nil || os.WriteFile(filepath.Join(dir, workerAnswer), output.Bytes(), 0600) != nil {
			return childFailed
		}
		return childSucceeded
	})
}

func claudeEnvironment(profile, temp string) []string {
	return []string{"SystemRoot=" + os.Getenv("SystemRoot"), "CLAUDE_CONFIG_DIR=" + profile, "TEMP=" + temp, "TMP=" + temp,
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1", "DISABLE_AUTOUPDATER=1", "ENABLE_CLAUDEAI_MCP_SERVERS=false"}
}

type boundedClaudeOutput struct{ bytes.Buffer }

func (b *boundedClaudeOutput) Write(data []byte) (int, error) {
	if len(data) > maxWorkerOutput-b.Len() {
		return 0, errors.New("Claude output limit exceeded")
	}
	return b.Buffer.Write(data)
}

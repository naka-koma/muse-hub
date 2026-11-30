package dummyworker

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"syscall"
	"time"

	"github.com/nakakoma/muse-hub/internal/modelcatalog"
	"golang.org/x/sys/windows"
)

func ListCodexModels(ctx context.Context, binary, profile string) ([]modelcatalog.Model, error) {
	work, err := os.MkdirTemp("", "muse-hub-codex-models-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(work)
	cmd := exec.CommandContext(ctx, binary, "app-server", "--stdio", "--disable", "plugins", "--disable", "apps",
		"--disable", "hooks", "--disable", "shell_tool", "-c", `model_provider="openai"`)
	cmd.Dir = work
	cmd.Env = []string{"SystemRoot=" + os.Getenv("SystemRoot"), "CODEX_HOME=" + profile, "TEMP=" + work, "TMP=" + work}
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	cmd.WaitDelay = time.Second
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	defer stdin.Close()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	defer stdout.Close()
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	defer func() {
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()
	send := json.NewEncoder(stdin)
	reply := bufio.NewScanner(stdout)
	reply.Buffer(make([]byte, 4096), 512*1024)
	if err := send.Encode(map[string]any{"id": 1, "method": "initialize", "params": map[string]any{
		"clientInfo": map[string]string{"name": "muse-hub", "version": "1"},
	}}); err != nil {
		return nil, err
	}
	if _, err := codexReply(reply, 1); err != nil {
		return nil, err
	}
	if err := send.Encode(map[string]string{"method": "initialized"}); err != nil {
		return nil, err
	}

	models := []modelcatalog.Model{}
	var cursor *string
	for id := 2; id < 10; id++ {
		params := map[string]any{"limit": 100, "includeHidden": false}
		if cursor != nil {
			params["cursor"] = *cursor
		}
		if err := send.Encode(map[string]any{"id": id, "method": "model/list", "params": params}); err != nil {
			return nil, err
		}
		data, err := codexReply(reply, id)
		if err != nil {
			return nil, err
		}
		var page struct {
			Data []struct {
				ID      string `json:"model"`
				Label   string `json:"displayName"`
				Default bool   `json:"isDefault"`
				Hidden  bool   `json:"hidden"`
			} `json:"data"`
			Next *string `json:"nextCursor"`
		}
		if err := json.Unmarshal(data, &page); err != nil || page.Data == nil {
			return nil, errors.New("Codex returned an invalid model catalog")
		}
		for _, entry := range page.Data {
			if !entry.Hidden && entry.ID != "" {
				models = append(models, modelcatalog.Model{ID: entry.ID, Label: entry.Label, Default: entry.Default})
			}
		}
		cursor = page.Next
		if cursor == nil || *cursor == "" {
			return models, nil
		}
	}
	return nil, errors.New("Codex model catalog exceeded the page limit")
}

func codexReply(stream *bufio.Scanner, id int) (json.RawMessage, error) {
	for stream.Scan() {
		var reply struct {
			ID     int             `json:"id"`
			Result json.RawMessage `json:"result"`
		}
		if json.Unmarshal(stream.Bytes(), &reply) != nil || reply.ID != id {
			continue
		}
		if len(reply.Result) != 0 {
			return reply.Result, nil
		}
		break
	}
	return nil, errors.New("Codex did not return the requested catalog response")
}

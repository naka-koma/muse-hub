package dummyworker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/nakakoma/muse-hub/internal/asyncjobs"
)

func RunCodexConversation(ctx context.Context, binary, profile, task, reference string, turn asyncjobs.ConversationTurn) (asyncjobs.ConversationAnswer, error) {
	prompt, _ := codexRequest(task, reference)
	data, err := runProfileWorker(ctx, codexConversationArg, binary, profile, prompt, turn.Model, turn.WorkDir, turn.ThreadID)
	if err != nil {
		return asyncjobs.ConversationAnswer{}, err
	}
	var out asyncjobs.ConversationAnswer
	if json.Unmarshal(data, &out) != nil || !threadUUID.MatchString(out.ThreadID) {
		return out, asyncjobs.ErrConversationHistory
	}
	return out, nil
}

func runCodexConversationParent(cancelArg, binary, temp, profile, inputArg, model, workDir, thread string) int {
	if thread != "" && !threadUUID.MatchString(thread) {
		return workerHistoryUnavailable
	}
	input := workerInput(inputArg)
	if input == nil {
		return childFailed
	}
	defer input.Close()
	answerPath := filepath.Join(temp, workerAnswer)
	args := append(codexArgs(answerPath, model), "--json")
	if thread != "" {
		args = append(args, "resume", thread)
	}
	cmd := codexCommand(binary, temp, profile, workDir, input, append(args, "-"))
	var events codexThreadEvents
	var diagnostics codexDiagnostics
	cmd.Stdout, cmd.Stderr = &events, &diagnostics
	return runParent(cancelArg, cmd, func(err error) int {
		if err != nil {
			switch {
			case diagnostics.rateLimited:
				return codexRateLimit
			case thread != "" && diagnostics.missing:
				return workerHistoryUnavailable
			default:
				return childFailed
			}
		}
		if !threadUUID.MatchString(events.thread) || (thread != "" && events.thread != thread) {
			return workerHistoryUnavailable
		}
		data, err := readWorkerAnswer(answerPath)
		if err != nil {
			return childFailed
		}
		answer, err := codexAnswer(data, false)
		if err != nil {
			return childFailed
		}
		encoded, err := json.Marshal(asyncjobs.ConversationAnswer{ThreadID: events.thread, Text: answer})
		if err != nil || os.WriteFile(answerPath, encoded, 0600) != nil {
			return childFailed
		}
		return childSucceeded
	})
}

// Read thread metadata only. Other events can contain prompts or tool output.
type codexThreadEvents struct {
	pending []byte
	thread  string
}

func (events *codexThreadEvents) Write(data []byte) (int, error) {
	if events.thread != "" {
		return len(data), nil
	}
	events.pending = append(events.pending, data...)
	for {
		line, rest, complete := bytes.Cut(events.pending, []byte("\n"))
		if !complete {
			break
		}
		events.pending = rest
		var event struct {
			Type string `json:"type"`
			ID   string `json:"thread_id"`
		}
		if json.Unmarshal(line, &event) == nil && event.Type == "thread.started" {
			events.thread = event.ID
			events.pending = nil
			return len(data), nil
		}
	}
	if len(events.pending) > maxWorkerOutput {
		return 0, errors.New("Codex event exceeded the size limit")
	}
	return len(data), nil
}

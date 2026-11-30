package dummyworker

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"unicode/utf8"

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
	events := codexThreadEvents{progress: filepath.Join(temp, workerProgress)}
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

// Keep thread metadata and completed user-facing messages. Other events can
// contain private reasoning, inputs, tool output, or provider diagnostics.
type codexThreadEvents struct {
	pending  []byte
	thread   string
	progress string
	emitted  int
	skipLine bool
}

func (events *codexThreadEvents) Write(data []byte) (int, error) {
	events.pending = append(events.pending, data...)
	for {
		line, rest, complete := bytes.Cut(events.pending, []byte("\n"))
		if !complete {
			break
		}
		events.pending = rest
		if events.skipLine {
			events.skipLine = false
			continue
		}
		var event struct {
			Type string `json:"type"`
			ID   string `json:"thread_id"`
			Item struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"item"`
		}
		if json.Unmarshal(line, &event) != nil {
			continue
		}
		if event.Type == "thread.started" && events.thread == "" {
			events.thread = event.ID
		}
		if event.Type == "item.completed" && event.Item.Type == "agent_message" {
			events.writeProgress(event.Item.Text)
		}
	}
	if len(events.pending) > maxWorkerOutput {
		events.pending = nil
		events.skipLine = true
	}
	return len(data), nil
}

func (events *codexThreadEvents) writeProgress(text string) {
	if events.emitted >= 1024 || events.progress == "" {
		return
	}
	if len(text) > asyncjobs.MaxProgressBytes {
		text = text[:asyncjobs.MaxProgressBytes]
		for !utf8.ValidString(text) {
			text = text[:len(text)-1]
		}
	}
	file, err := os.OpenFile(events.progress, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return
	}
	defer file.Close()
	if json.NewEncoder(file).Encode(text) == nil {
		events.emitted++
	}
}

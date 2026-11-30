package dummyworker

import (
	"errors"
	"testing"

	"github.com/nakakoma/muse-hub/internal/asyncjobs"
)

func TestCodexHistoryReadsCompletedVisibleTurns(t *testing.T) {
	data := []byte(`{"thread":{"id":"test","turns":[
		{"status":"completed","items":[
			{"type":"userMessage","content":[{"type":"text","text":"topic"},{"type":"image","text":"omit"}]},
			{"type":"reasoning","text":"internal"},
			{"type":"agentMessage","phase":"commentary","text":"working"},
			{"type":"agentMessage","phase":"final_answer","text":"answer"}]},
		{"status":"interrupted","items":[{"type":"agentMessage","text":"partial"}]}
	]}}`)
	history, err := parseCodexHistory(data, "test")
	if err != nil || history.Turns != 1 || len(history.Messages) != 2 || history.Messages[0].Text != "topic" || history.Messages[1].Text != "answer" {
		t.Fatalf("history = %+v, %v", history, err)
	}
	if _, err := parseCodexHistory(data, "other"); !errors.Is(err, asyncjobs.ErrSummaryHistory) {
		t.Fatalf("unexpected thread = %v", err)
	}
	if _, err := parseCodexHistory([]byte(`{"thread":{"id":"test","turns":[]}}`), "test"); !errors.Is(err, asyncjobs.ErrSummaryEmpty) {
		t.Fatalf("empty history = %v", err)
	}
}

package tools

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nakakoma/muse-hub/internal/asyncjobs"
)

func TestSummaryChecksFormatAndHistory(t *testing.T) {
	worker := &ConversationWorker{ReadHistory: func(context.Context, string) (asyncjobs.SessionHistory, error) {
		return asyncjobs.SessionHistory{Turns: 1, Messages: []asyncjobs.HistoryMessage{{Role: "user", Text: "fixture"}}}, nil
	}}
	scope := asyncjobs.SessionSummaryScope{Agent: "codex", AsOf: time.Now()}
	for _, tc := range []struct {
		answer string
		valid  bool
	}{
		{"結論：候補を検討中\r\n決めたこと：未決定\r\n次の一手：該当なし", true},
		{"結論：候補\n決めたこと：\n次の一手：該当なし", false},
		{"結論：候補\n決めたこと：未決定\n次の一手：該当なし\n余分な行", false},
		{"結論：候補\n決めたこと：未決定\u2028余分な行\n次の一手：該当なし", false},
	} {
		agent := DelegationAgent{Conversation: worker, Run: func(context.Context, string, string, string) (string, error) {
			return tc.answer, nil
		}}
		out, err := summarizeSession(t.Context(), agent, "thread", "model", scope)
		if tc.valid && (err != nil || out.Scope.Turns != 1 || out.Text == "") {
			t.Fatalf("valid result = %+v, %v", out, err)
		} else if !tc.valid && !errors.Is(err, asyncjobs.ErrSummaryFormat) {
			t.Fatalf("invalid result = %v", err)
		}
	}
	worker.ReadHistory = func(context.Context, string) (asyncjobs.SessionHistory, error) {
		return asyncjobs.SessionHistory{}, nil
	}
	if _, err := summarizeSession(t.Context(), DelegationAgent{Conversation: worker}, "thread", "model", scope); !errors.Is(err, asyncjobs.ErrSummaryEmpty) {
		t.Fatalf("empty source = %v", err)
	}
}

package dummyworker

import (
	"encoding/json"
	"strings"

	"github.com/nakakoma/muse-hub/internal/asyncjobs"
)

func parseCodexHistory(data []byte, id string) (asyncjobs.SessionHistory, error) {
	var result struct {
		Thread struct {
			ID    string `json:"id"`
			Turns []struct {
				Status string `json:"status"`
				Items  []struct {
					Type    string `json:"type"`
					Phase   string `json:"phase"`
					Text    string `json:"text"`
					Content []struct {
						Type string `json:"type"`
						Text string `json:"text"`
					} `json:"content"`
				} `json:"items"`
			} `json:"turns"`
		} `json:"thread"`
	}
	if json.Unmarshal(data, &result) != nil || result.Thread.ID != id {
		return asyncjobs.SessionHistory{}, asyncjobs.ErrSummaryHistory
	}
	var history asyncjobs.SessionHistory
	for _, turn := range result.Thread.Turns {
		if turn.Status != "completed" {
			continue
		}
		before := len(history.Messages)
		for _, item := range turn.Items {
			switch item.Type {
			case "userMessage":
				var parts []string
				for _, content := range item.Content {
					if content.Type == "text" && strings.TrimSpace(content.Text) != "" {
						parts = append(parts, content.Text)
					}
				}
				if len(parts) > 0 {
					history.Messages = append(history.Messages, asyncjobs.HistoryMessage{Role: "user", Text: strings.Join(parts, "\n")})
				}
			case "agentMessage":
				if strings.TrimSpace(item.Text) != "" && (item.Phase == "" || item.Phase == "final_answer") {
					history.Messages = append(history.Messages, asyncjobs.HistoryMessage{Role: "assistant", Text: item.Text})
				}
			}
		}
		if len(history.Messages) > before {
			history.Turns++
		}
	}
	if history.Turns == 0 {
		return asyncjobs.SessionHistory{}, asyncjobs.ErrSummaryEmpty
	}
	return history, nil
}

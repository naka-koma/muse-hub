package claude

import (
	"bytes"
	"encoding/json"
	"errors"

	"github.com/nakakoma/muse-hub/internal/modelcatalog"
)

const modelRequestID = "muse-list-models"
const ModelRequest = `{"type":"control_request","request_id":"` + modelRequestID + `","request":{"subtype":"initialize"}}` + "\n"

func printArguments() []string {
	return []string{"--print", "--tools", "", "--strict-mcp-config", "--setting-sources", "", "--disable-slash-commands",
		"--settings", `{"disableAllHooks":true,"disableClaudeAiConnectors":true}`, "--no-session-persistence"}
}

func ModelArguments() []string {
	return append(printArguments(), "--input-format", "stream-json", "--output-format", "stream-json", "--verbose")
}

func ParseModels(data []byte) ([]modelcatalog.Model, error) {
	for _, line := range bytes.Split(data, []byte("\n")) {
		var event struct {
			Type     string `json:"type"`
			Response struct {
				ID      string `json:"request_id"`
				Subtype string `json:"subtype"`
				Body    struct {
					Models []struct {
						Value string `json:"value"`
						Label string `json:"displayName"`
					} `json:"models"`
				} `json:"response"`
			} `json:"response"`
		}
		if json.Unmarshal(line, &event) != nil || event.Type != "control_response" ||
			event.Response.ID != modelRequestID || event.Response.Subtype != "success" {
			continue
		}
		models := make([]modelcatalog.Model, 0, len(event.Response.Body.Models))
		for _, model := range event.Response.Body.Models {
			if model.Value != "" {
				models = append(models, modelcatalog.Model{ID: model.Value, Label: model.Label, Default: model.Value == "default"})
			}
		}
		if len(models) != 0 {
			return models, nil
		}
		break
	}
	return nil, errors.New("Claude did not return a model catalog")
}

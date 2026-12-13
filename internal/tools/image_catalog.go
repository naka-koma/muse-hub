package tools

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type imageIDs struct {
	IDs []string `json:"ids"`
}

var catalogClient = &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func catalogIDs(ctx context.Context, route string) (imageIDs, error) {
	unavailable := errors.New("local image catalog unavailable")
	req, err := http.NewRequestWithContext(ctx, "GET", "http://127.0.0.1:8799/api/"+route, nil)
	if err != nil {
		return imageIDs{}, unavailable
	}
	resp, err := catalogClient.Do(req)
	if err != nil {
		return imageIDs{}, unavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return imageIDs{}, unavailable
	}
	const limit = 2 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(raw) > limit {
		return imageIDs{}, unavailable
	}
	ids := []string{}
	if route == "loras" {
		var payload struct {
			Loras     []string `json:"loras"`
			Reachable bool     `json:"comfyui_reachable"`
		}
		if json.Unmarshal(raw, &payload) != nil || !payload.Reachable || payload.Loras == nil {
			return imageIDs{}, unavailable
		}
		ids = payload.Loras
	} else {
		var rows []struct {
			Value string `json:"value"`
			Name  string `json:"name"`
		}
		if json.Unmarshal(raw, &rows) != nil || rows == nil {
			return imageIDs{}, unavailable
		}
		for _, row := range rows {
			if route == "engines" {
				ids = append(ids, row.Value)
			} else {
				ids = append(ids, row.Name)
			}
		}
	}
	safe := make([]string, 0, len(ids))
	for _, id := range ids {
		if id != "" && id == strings.TrimSpace(id) && len([]rune(id)) <= 255 && !strings.ContainsAny(id, "/\\:") && !strings.Contains(id, "..") && strings.IndexFunc(id, unicode.IsControl) < 0 {
			safe = append(safe, id)
		}
	}
	return imageIDs{safe}, nil
}
func registerImageCatalog(s *mcp.Server) {
	for _, item := range []struct{ name, route, description string }{
		{"list_image_models", "engines", "List local Nove engine IDs for generate_image.model."},
		{"list_image_loras", "loras", "List registered local LoRA IDs for generate_image.loras[].file."},
		{"list_image_presets", "presets/styles", "List Nove style preset IDs for generate_image.lora."},
	} {
		mcp.AddTool(s, &mcp.Tool{Name: item.name, Description: item.description, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, imageIDs, error) {
			r, e := catalogIDs(ctx, item.route)
			return nil, r, e
		})
	}
}

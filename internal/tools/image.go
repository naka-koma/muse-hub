package tools

import (
	"context"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nakakoma/muse-hub/internal/asyncjobs"
)

func registerImageTools(server *mcp.Server, m *asyncjobs.Manager) {
	registerImageCatalog(server)
	m.StartImageWorker()
	mcp.AddTool(server, &mcp.Tool{Name: "generate_image", Description: "Queue a local Nove image. Keep the returned job ID and artifact key. model is an engine ID; lora is a style preset; loras is a list of registered file/strength pairs overriding matching preset entries before engine scaling. init_image and mask_image take artifact_id and artifact_key. White mask pixels are repainted. denoise is optional (0 to 1, including zero)."}, func(ctx context.Context, _ *mcp.CallToolRequest, in asyncjobs.ImageInput) (*mcp.CallToolResult, asyncjobs.ImageTicket, error) {
		r, e := m.SubmitImage(ctx, in)
		return nil, r, e
	})
	type lookup struct {
		ID string `json:"job_id"`
	}
	mcp.AddTool(server, &mcp.Tool{Name: "get_image_job", Description: "Read image status, actual graph settings and completed artifact ID.", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}}, func(ctx context.Context, _ *mcp.CallToolRequest, in lookup) (*mcp.CallToolResult, asyncjobs.ImageResult, error) {
		r, e := m.ImageResult(ctx, in.ID)
		return nil, r, e
	})
}

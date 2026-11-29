//go:build !windows

package dummyworker

import (
	"context"
	"errors"

	"github.com/nakakoma/muse-hub/internal/modelcatalog"
)

const Supported = false

func Run(context.Context) (string, error) {
	return "", errors.New("dummy process tree requires Windows")
}
func Command([]string) (int, bool) { return 0, false }

func NewCodex(string, string) (func(context.Context, string, string, string) (string, error), error) {
	return nil, errors.New("the Codex probe requires Windows")
}

func NewNativeClaude(context.Context, string, string) (func(context.Context, string, string, string) (string, error), error) {
	return nil, errors.New("native Claude delegation requires Windows")
}

func ListNativeClaudeModels(context.Context, string, string) ([]modelcatalog.Model, error) {
	return nil, errors.New("native Claude delegation requires Windows")
}

func ListCodexModels(context.Context, string, string) ([]modelcatalog.Model, error) {
	return nil, errors.New("Codex delegation requires Windows")
}

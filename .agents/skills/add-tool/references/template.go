// Skeleton for a local tool. Copy to internal/tool/<name>.go, rename the
// struct and tool name, and replace the body.
package tool

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/hmpippo/building-my-own-coding-agent/internal/api"
)

// ExampleTool does one thing. Keep the doc comment short; the model reads
// Definition().Description, not this comment.
type ExampleTool struct{}

func init() { Default.Register(&ExampleTool{}) }

func (ExampleTool) Definition() api.ToolDef {
	return api.ToolDef{
		Name: "example",
		Description: "One or two sentences: what it does, when to use it, " +
			"and any gotcha the model should know before calling.",
		InputSchema: map[string]any{
			"path": map[string]any{
				"type":        "string",
				"description": "Path to operate on.",
			},
		},
		Required: []string{"path"},
	}
}

func (ExampleTool) Execute(ctx context.Context, rawInput string) (string, bool) {
	var in struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal([]byte(rawInput), &in); err != nil {
		return fmt.Sprintf("invalid tool input: %v", err), true
	}
	if in.Path == "" {
		return "example: `path` is required", true
	}
	// Do the work. Return failures as (message, true); the model reads them.
	return "done", false
}

// Guard against unused imports while adapting this skeleton.
var _ = context.Background

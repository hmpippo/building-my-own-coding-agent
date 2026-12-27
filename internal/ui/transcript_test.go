package ui

import (
	"strings"
	"testing"

	"github.com/hmpippo/building-my-own-coding-agent/internal/api"
)

func TestRenderLoadedTranscriptRendersToolCallsAndResults(t *testing.T) {
	msgs := []api.Message{
		{Role: api.RoleUser, Content: []api.Block{{Type: api.BlockText, Text: "run it"}}},
		{Role: api.RoleAssistant, Content: []api.Block{
			{Type: api.BlockToolUse, ToolUseID: "t1", ToolName: "bash", ToolInput: `{"cmd":"ls"}`},
		}},
		{Role: api.RoleUser, Content: []api.Block{
			{Type: api.BlockToolResult, ToolUseID: "t1", ToolResult: "a.go\nb.go", IsError: false},
		}},
		{Role: api.RoleAssistant, Content: []api.Block{{Type: api.BlockText, Text: "done"}}},
	}
	out := renderLoadedTranscript(msgs)
	for _, want := range []string{
		"run it",
		api.FormatToolCall("bash", `{"cmd":"ls"}`),
		api.FormatToolResult("a.go\nb.go", false),
		"done",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("transcript missing %q:\n%s", want, out)
		}
	}
}

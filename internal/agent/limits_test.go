package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/hmpippo/building-my-own-coding-agent/internal/api"
	"github.com/hmpippo/building-my-own-coding-agent/internal/provider"
	"github.com/hmpippo/building-my-own-coding-agent/internal/tool"
)

// bigTool returns a result several times the per-tool cap, standing in for a
// chatty bash command or an unbounded MCP tool.
type bigTool struct{ size int }

func (t bigTool) Definition() api.ToolDef { return api.ToolDef{Name: "big"} }
func (t bigTool) Execute(context.Context, string) (string, bool) {
	return strings.Repeat("o", t.size), false
}

func TestToolResultCappedAtCapture(t *testing.T) {
	p := provider.NewMockProvider(
		api.Response{
			StopReason: api.StopToolUse,
			Content: []api.Block{{
				Type:      api.BlockToolUse,
				ToolUseID: "t1",
				ToolName:  "big",
				ToolInput: `{}`,
			}},
		},
		api.Response{
			StopReason: api.StopEndTurn,
			Content:    []api.Block{{Type: api.BlockText, Text: "done"}},
		},
	)
	reg := tool.NewRegistry()
	reg.Register(bigTool{size: api.MaxToolResultBytes * 4})
	a := newTestAgent(p)
	a.Tools = reg

	if _, err := a.Send(context.Background(), "go"); err != nil {
		t.Fatalf("Send: %v", err)
	}
	msgs := a.Messages()
	if len(msgs) < 3 {
		t.Fatalf("expected user, assistant, tool_result; got %d messages", len(msgs))
	}
	res := msgs[2].Content[0].ToolResult
	if len(res) > api.MaxToolResultBytes+300 {
		t.Errorf("stored tool_result is %d bytes, want capped near %d", len(res), api.MaxToolResultBytes)
	}
	if !strings.Contains(res, "truncated") {
		t.Errorf("stored tool_result missing truncation marker")
	}
	// The model's second call must see the same capped content that was stored.
	sent := p.SentAt(1)
	if len(sent) != 3 || sent[2].Content[0].ToolResult != res {
		t.Errorf("provider saw different tool_result than stored history")
	}
}

func TestSendRejectsOversizePrompt(t *testing.T) {
	p := provider.NewMockProvider(api.Response{
		StopReason: api.StopEndTurn,
		Content:    []api.Block{{Type: api.BlockText, Text: "ok"}},
	})
	a := newTestAgent(p)

	_, err := a.Send(context.Background(), strings.Repeat("p", api.MaxMessageBytes+1))
	if err == nil {
		t.Fatal("expected error for oversize prompt")
	}
	if !strings.Contains(err.Error(), "over the") {
		t.Errorf("error should name the limit: %v", err)
	}
	if p.Calls() != 0 {
		t.Errorf("provider called %d times, want 0", p.Calls())
	}
	if len(a.Messages()) != 0 {
		t.Errorf("oversize prompt was stored: %d messages", len(a.Messages()))
	}
}

func TestRequestClampsLoadedOversizeHistory(t *testing.T) {
	p := provider.NewMockProvider(api.Response{
		StopReason: api.StopEndTurn,
		Content:    []api.Block{{Type: api.BlockText, Text: "ok"}},
	})
	a := newTestAgent(p)
	giant := strings.Repeat("g", api.MaxMessageBytes*2)
	a.SetMessages([]api.Message{{
		Role:    api.RoleAssistant,
		Content: []api.Block{{Type: api.BlockText, Text: giant}},
	}})

	if _, err := a.Send(context.Background(), "hi"); err != nil {
		t.Fatalf("Send: %v", err)
	}
	sent := p.SentAt(0)
	if got := len(sent[0].Content[0].Text); got > api.MaxMessageBytes+300 {
		t.Errorf("provider received %d bytes, want clamped near %d", got, api.MaxMessageBytes)
	}
	// Stored history is left untouched by the request-time projection.
	if a.Messages()[0].Content[0].Text != giant {
		t.Errorf("request-time clamp mutated stored history")
	}
}

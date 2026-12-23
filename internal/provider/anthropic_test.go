package provider

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go"

	"github.com/hmpippo/building-my-own-coding-agent/internal/api"
)

// TestAnthropicStreamAccumulatesMessage verifies that text deltas are
// forwarded live while tool-use JSON, stop reason, and usage are still read
// from the accumulated message.
func TestAnthropicStreamAccumulatesMessage(t *testing.T) {
	events := []string{
		"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude-sonnet-4-6\",\"content\":[],\"stop_reason\":null,\"stop_sequence\":null,\"usage\":{\"input_tokens\":10,\"cache_creation_input_tokens\":2,\"cache_read_input_tokens\":3,\"output_tokens\":1}}}\n\n",
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n",
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"Hel\"}}\n\n",
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"lo\"}}\n\n",
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n",
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"tool_use\",\"id\":\"toolu_1\",\"name\":\"echo\",\"input\":{}}}\n\n",
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"x\\\":\"}}\n\n",
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"1}\"}}\n\n",
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":1}\n\n",
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\",\"stop_sequence\":null},\"usage\":{\"output_tokens\":7}}\n\n",
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, ev := range events {
			fmt.Fprint(w, ev)
		}
	}))
	defer srv.Close()
	t.Setenv("ANTHROPIC_BASE_URL", srv.URL)
	t.Setenv("ANTHROPIC_API_KEY", "test-key")

	p := NewAnthropicProvider(anthropic.Model("claude-sonnet-4-6"), 64, "sys")
	var deltas []string
	resp, err := p.Stream(context.Background(), []api.Message{{
		Role:    api.RoleUser,
		Content: []api.Block{{Type: api.BlockText, Text: "hi"}},
	}}, nil, func(d string) { deltas = append(deltas, d) })
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	if got := strings.Join(deltas, ""); got != "Hello" {
		t.Errorf("deltas = %q, want %q", got, "Hello")
	}
	if len(resp.Content) != 2 {
		t.Fatalf("content blocks = %d, want text + tool use: %+v", len(resp.Content), resp.Content)
	}
	if b := resp.Content[0]; b.Type != api.BlockText || b.Text != "Hello" {
		t.Errorf("text block = %+v", b)
	}
	if b := resp.Content[1]; b.Type != api.BlockToolUse || b.ToolUseID != "toolu_1" || b.ToolName != "echo" || b.ToolInput != `{"x":1}` {
		t.Errorf("tool block = %+v (input %q)", b, b.ToolInput)
	}
	if resp.StopReason != api.StopToolUse {
		t.Errorf("stop reason = %s, want tool_use", resp.StopReason)
	}
	wantUsage := api.Usage{InputTokens: 10, OutputTokens: 7, CacheCreationTokens: 2, CacheReadTokens: 3}
	if resp.Usage != wantUsage {
		t.Errorf("usage = %+v, want %+v", resp.Usage, wantUsage)
	}
}

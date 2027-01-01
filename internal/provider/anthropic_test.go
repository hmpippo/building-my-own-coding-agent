package provider

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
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

	p := NewAnthropicProvider("test-key", anthropic.Model("claude-sonnet-4-6"), 64, "sys")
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

func TestAnthropicDescribeImage(t *testing.T) {
	img := []byte{0x89, 'P', 'N', 'G', 1, 2, 3}
	prompt := "describe this screenshot"
	var got struct {
		Model    string `json:"model"`
		Messages []struct {
			Role    string `json:"role"`
			Content []struct {
				Type   string `json:"type"`
				Text   string `json:"text"`
				Source struct {
					Type      string `json:"type"`
					MediaType string `json:"media_type"`
					Data      string `json:"data"`
				} `json:"source"`
			} `json:"content"`
		} `json:"messages"`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Errorf("decode request: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[{"type":"text","text":"a screenshot of code"}],"stop_reason":"end_turn","usage":{"input_tokens":5,"output_tokens":2}}`)
	}))
	defer srv.Close()
	t.Setenv("ANTHROPIC_BASE_URL", srv.URL)

	p := NewAnthropicProvider("test-key", anthropic.Model("claude-sonnet-4-6"), 128, "")
	text, err := p.DescribeImage(context.Background(), ImageInput{Data: img, MediaType: "image/png"}, prompt)
	if err != nil {
		t.Fatalf("DescribeImage: %v", err)
	}
	if text != "a screenshot of code" {
		t.Errorf("text = %q", text)
	}
	if len(got.Messages) != 1 || got.Messages[0].Role != "user" || len(got.Messages[0].Content) != 2 {
		t.Fatalf("unexpected messages: %+v", got.Messages)
	}
	imgBlock := got.Messages[0].Content[0]
	if imgBlock.Type != "image" || imgBlock.Source.Type != "base64" ||
		imgBlock.Source.MediaType != "image/png" || imgBlock.Source.Data != base64.StdEncoding.EncodeToString(img) {
		t.Errorf("image block = %+v", imgBlock)
	}
	if txt := got.Messages[0].Content[1]; txt.Type != "text" || txt.Text != prompt {
		t.Errorf("text block = %+v", txt)
	}
	if p.VisionModel() != "claude-sonnet-4-6" {
		t.Errorf("VisionModel = %q", p.VisionModel())
	}
	if u := p.TotalUsage(); u.InputTokens != 5 || u.OutputTokens != 2 {
		t.Errorf("usage = %+v, want in=5 out=2", u)
	}
}

// TestAnthropicProviderIgnoresEnvCredentials pins the credentials-file-only
// rule: the SDK must not fall back to env credentials when no key is passed.
func TestAnthropicProviderIgnoresEnvCredentials(t *testing.T) {
	type authHeaders struct{ apiKey, authorization string }
	headers := make(chan authHeaders, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		headers <- authHeaders{r.Header.Get("X-Api-Key"), r.Header.Get("Authorization")}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`)
	}))
	defer srv.Close()
	t.Setenv("ANTHROPIC_BASE_URL", srv.URL)
	t.Setenv("ANTHROPIC_API_KEY", "env-key")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "env-token")

	img := ImageInput{Data: []byte{1}, MediaType: "image/png"}
	if _, err := NewAnthropicProvider("cred-key", anthropic.Model("claude-sonnet-4-6"), 64, "").
		DescribeImage(context.Background(), img, "p"); err != nil {
		t.Fatalf("DescribeImage: %v", err)
	}
	if got := <-headers; got.apiKey != "cred-key" || strings.Contains(got.authorization, "env-token") {
		t.Errorf("headers = %+v, want explicit cred-key and no env token", got)
	}

	if _, err := NewAnthropicProvider("", anthropic.Model("claude-sonnet-4-6"), 64, "").
		DescribeImage(context.Background(), img, "p"); err != nil {
		t.Fatalf("DescribeImage with empty key: %v", err)
	}
	if got := <-headers; got.apiKey == "env-key" || strings.Contains(got.authorization, "env-token") {
		t.Errorf("empty key fell back to env credentials: %+v", got)
	}
}

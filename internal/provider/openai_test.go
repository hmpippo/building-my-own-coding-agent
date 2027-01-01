package provider

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hmpippo/building-my-own-coding-agent/internal/api"
)

// The OpenAI-compatible adapter serves three backends, and the only wire
// difference that matters is the token-limit field name. Pin that down with
// a local httptest server so a future refactor can't silently break OpenRouter
// or MLX.
// TestOpenAICompatibleIgnoresEnvAPIKey pins the credentials-file-only rule:
// OPENAI_API_KEY must never be picked up implicitly by the SDK.
func TestOpenAICompatibleIgnoresEnvAPIKey(t *testing.T) {
	auths := make(chan string, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auths <- r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[{"id":"m"}]}`)
	}))
	defer srv.Close()
	t.Setenv("OPENAI_API_KEY", "env-key")

	if _, err := NewOpenAICompatibleProvider("openai", srv.URL, "cred-key", "m", "", 64).
		ListModels(context.Background()); err != nil {
		t.Fatalf("ListModels: %v", err)
	}
	if got := <-auths; got != "Bearer cred-key" {
		t.Errorf("Authorization = %q, want explicit cred-key", got)
	}

	if _, err := NewOpenAICompatibleProvider("openai", srv.URL, "", "m", "", 64).
		ListModels(context.Background()); err != nil {
		t.Fatalf("ListModels with empty key: %v", err)
	}
	if got := <-auths; got == "Bearer env-key" {
		t.Errorf("empty key fell back to env key %q", got)
	}
}

func TestOpenAICompatibleRequestShape(t *testing.T) {
	cases := []struct {
		kind        string
		wantField   string
		absentField string
	}{
		{"openai", "max_completion_tokens", "max_tokens"},
		{"openrouter", "max_tokens", "max_completion_tokens"},
		{"mlx", "max_tokens", "max_completion_tokens"},
	}

	for _, tc := range cases {
		t.Run(tc.kind, func(t *testing.T) {
			bodyCh := make(chan map[string]any, 1)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(r.Body)
				var body map[string]any
				if err := json.Unmarshal(raw, &body); err != nil {
					t.Errorf("decode request: %v", err)
				}
				if tc.kind != "mlx" && !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
					t.Errorf("missing bearer token for %s", tc.kind)
				}
				bodyCh <- body
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, "data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"created\":0,\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"h\"},\"finish_reason\":null}]}\n\n")
				io.WriteString(w, "data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"created\":0,\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"i\"},\"finish_reason\":null}]}\n\n")
				io.WriteString(w, "data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"created\":0,\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
				io.WriteString(w, "data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"created\":0,\"model\":\"m\",\"choices\":[],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":2,\"total_tokens\":5}}\n\n")
				io.WriteString(w, "data: [DONE]\n\n")
			}))
			defer srv.Close()

			key := ""
			if tc.kind != "mlx" {
				key = "test-key"
			}
			p := NewOpenAICompatibleProvider(tc.kind, srv.URL, key, "m", "sys", 64)
			resp, err := p.Send(context.Background(), []api.Message{{
				Role:    api.RoleUser,
				Content: []api.Block{{Type: api.BlockText, Text: "hi"}},
			}}, nil)
			if err != nil {
				t.Fatalf("send: %v", err)
			}
			body := <-bodyCh

			if _, ok := body[tc.wantField]; !ok {
				t.Errorf("%s: request is missing %q", tc.kind, tc.wantField)
			}
			if _, ok := body[tc.absentField]; ok {
				t.Errorf("%s: request should not include %q", tc.kind, tc.absentField)
			}
			if stream, _ := body["stream"].(bool); !stream {
				t.Errorf("%s: request should set stream=true", tc.kind)
			}
			if so, ok := body["stream_options"].(map[string]any); !ok || so["include_usage"] != true {
				t.Errorf("%s: request should ask for stream_options.include_usage, got %v", tc.kind, body["stream_options"])
			}
			if p.Kind() != tc.kind {
				t.Errorf("Kind() = %q, want %q", p.Kind(), tc.kind)
			}
			if len(resp.Content) != 1 || resp.Content[0].Text != "hi" {
				t.Errorf("unexpected content: %+v", resp.Content)
			}
			if resp.StopReason != api.StopEndTurn {
				t.Errorf("stop reason = %s, want end_turn", resp.StopReason)
			}
			if resp.Usage.InputTokens != 3 || resp.Usage.OutputTokens != 2 {
				t.Errorf("usage = %+v, want in=3 out=2", resp.Usage)
			}
			if tc.kind == "mlx" {
				if cost := p.EstimatedCostUSD(); cost != 0 {
					t.Errorf("mlx cost = %v, want 0", cost)
				}
			}
		})
	}
}

// TestOpenAIStreamAccumulatesDeltaShapes pins down the two tool-call delta
// shapes we see in streaming: OpenAI fragments the arguments across chunks,
// while mlx_lm.server sends a complete tool call in one delta. Both must
// produce the same blocks as the non-streaming path, and onText must see only
// assistant text.
func TestOpenAIStreamAccumulatesDeltaShapes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"created\":0,\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"hi \"},\"finish_reason\":null}]}\n\n")
		// Fragmented tool call (OpenAI shape).
		io.WriteString(w, "data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"created\":0,\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"type\":\"function\",\"function\":{\"name\":\"echo\",\"arguments\":\"{\\\"x\\\":\"}}]},\"finish_reason\":null}]}\n\n")
		io.WriteString(w, "data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"created\":0,\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"1}\"}}]},\"finish_reason\":null}]}\n\n")
		// Complete tool call in a single delta (mlx_lm.server shape).
		io.WriteString(w, "data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"created\":0,\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":1,\"id\":\"call_2\",\"type\":\"function\",\"function\":{\"name\":\"other\",\"arguments\":\"{}\"}}]},\"finish_reason\":null}]}\n\n")
		io.WriteString(w, "data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"created\":0,\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n")
		io.WriteString(w, "data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"created\":0,\"model\":\"m\",\"choices\":[],\"usage\":{\"prompt_tokens\":9,\"completion_tokens\":4,\"total_tokens\":13,\"prompt_tokens_details\":{\"cached_tokens\":5}}}\n\n")
		io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	p := NewOpenAICompatibleProvider("mlx", srv.URL, "", "m", "sys", 64)
	var deltas []string
	resp, err := p.Stream(context.Background(), []api.Message{{
		Role:    api.RoleUser,
		Content: []api.Block{{Type: api.BlockText, Text: "hi"}},
	}}, nil, func(d string) { deltas = append(deltas, d) })
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	if got := strings.Join(deltas, ""); got != "hi " {
		t.Errorf("deltas = %q, want %q", got, "hi ")
	}
	if len(resp.Content) != 3 {
		t.Fatalf("content blocks = %d, want text + 2 tool calls: %+v", len(resp.Content), resp.Content)
	}
	if b := resp.Content[0]; b.Type != api.BlockText || b.Text != "hi " {
		t.Errorf("text block = %+v", b)
	}
	if b := resp.Content[1]; b.Type != api.BlockToolUse || b.ToolUseID != "call_1" || b.ToolName != "echo" || b.ToolInput != `{"x":1}` {
		t.Errorf("fragmented tool block = %+v", b)
	}
	if b := resp.Content[2]; b.Type != api.BlockToolUse || b.ToolUseID != "call_2" || b.ToolName != "other" || b.ToolInput != "{}" {
		t.Errorf("whole tool block = %+v", b)
	}
	if resp.StopReason != api.StopToolUse {
		t.Errorf("stop reason = %s, want tool_use", resp.StopReason)
	}
	if resp.Usage != (api.Usage{InputTokens: 9, OutputTokens: 4, CacheReadTokens: 5}) {
		t.Errorf("usage = %+v", resp.Usage)
	}
}

// TestOpenAIStreamIgnoresSSEKeepaliveComments covers mlx_lm.server's
// ": keepalive …" comments during long prompt processing. They're valid SSE
// but the SDK's default decoder surfaces them as empty-data events, which
// used to fail with "unexpected end of JSON input".
func TestOpenAIStreamIgnoresSSEKeepaliveComments(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, ": keepalive 512/2048\n\n")
		io.WriteString(w, "data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"created\":0,\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":null}]}\n\n")
		io.WriteString(w, ": keepalive 1024/2048\n\n")
		io.WriteString(w, "data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"created\":0,\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
		io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	p := NewOpenAICompatibleProvider("mlx", srv.URL, "", "m", "sys", 64)
	var deltas []string
	resp, err := p.Stream(context.Background(), []api.Message{{
		Role:    api.RoleUser,
		Content: []api.Block{{Type: api.BlockText, Text: "hi"}},
	}}, nil, func(d string) { deltas = append(deltas, d) })
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	if got := strings.Join(deltas, ""); got != "ok" {
		t.Errorf("deltas = %q, want %q", got, "ok")
	}
	if len(resp.Content) != 1 || resp.Content[0].Text != "ok" {
		t.Errorf("content = %+v, want one text block \"ok\"", resp.Content)
	}
	if resp.StopReason != api.StopEndTurn {
		t.Errorf("stop reason = %s, want end_turn", resp.StopReason)
	}
}

// TestOpenAIStreamErrorReturnsPartialFreeError makes sure a failed stream
// surfaces as an error instead of a truncated Response.
func TestOpenAIStreamError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		io.WriteString(w, `{"error":{"message":"boom"}}`)
	}))
	defer srv.Close()

	p := NewOpenAICompatibleProvider("openai", srv.URL, "k", "m", "sys", 64)
	resp, err := p.Stream(context.Background(), []api.Message{{
		Role:    api.RoleUser,
		Content: []api.Block{{Type: api.BlockText, Text: "hi"}},
	}}, nil, nil)
	if err == nil {
		t.Fatal("expected error from failing stream, got nil")
	}
	if len(resp.Content) != 0 {
		t.Errorf("error response should be empty, got %+v", resp.Content)
	}
}
func TestOpenAIDescribeImage(t *testing.T) {
	img := []byte{0xff, 0xd8, 0xff, 1, 2, 3}
	prompt := "what does this chart say?"
	var got struct {
		Model    string `json:"model"`
		Messages []struct {
			Role    string `json:"role"`
			Content []struct {
				Type     string `json:"type"`
				Text     string `json:"text"`
				ImageURL struct {
					URL string `json:"url"`
				} `json:"image_url"`
			} `json:"content"`
		} `json:"messages"`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Errorf("decode request: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"x","object":"chat.completion","created":0,"model":"gpt-4o","choices":[{"index":0,"message":{"role":"assistant","content":"sales are up"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":2,"total_tokens":7}}`)
	}))
	defer srv.Close()

	p := NewOpenAICompatibleProvider("openai", srv.URL, "k", "gpt-4o", "", 128)
	text, err := p.DescribeImage(context.Background(), ImageInput{Data: img, MediaType: "image/jpeg"}, prompt)
	if err != nil {
		t.Fatalf("DescribeImage: %v", err)
	}
	if text != "sales are up" {
		t.Errorf("text = %q", text)
	}
	if len(got.Messages) != 1 || got.Messages[0].Role != "user" || len(got.Messages[0].Content) != 2 {
		t.Fatalf("unexpected messages: %+v", got.Messages)
	}
	imgPart := got.Messages[0].Content[0]
	wantURL := "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(img)
	if imgPart.Type != "image_url" || imgPart.ImageURL.URL != wantURL {
		t.Errorf("image part = %+v, want url %q", imgPart, wantURL)
	}
	if txt := got.Messages[0].Content[1]; txt.Type != "text" || txt.Text != prompt {
		t.Errorf("text part = %+v", txt)
	}
	if p.VisionModel() != "gpt-4o" {
		t.Errorf("VisionModel = %q", p.VisionModel())
	}
	if u := p.TotalUsage(); u.InputTokens != 5 || u.OutputTokens != 2 {
		t.Errorf("usage = %+v, want in=5 out=2", u)
	}
}

func TestListModelsParsesAndSorts(t *testing.T) {
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/models" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		auth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"object":"list","data":[
			{"id":"org/vlm","object":"model","loaded":false},
			{"id":"org/lm","object":"model","loaded":true},
			{"id":"","object":"model"}
		]}`)
	}))
	defer srv.Close()

	p := NewOpenAICompatibleProvider("mlx", srv.URL, "", "m", "sys", 64)
	models, err := p.ListModels(context.Background())
	if err != nil {
		t.Fatalf("ListModels: %v", err)
	}
	if len(models) != 2 {
		t.Fatalf("got %d models, want 2: %+v", len(models), models)
	}
	if models[0].ID != "org/lm" || !models[0].Loaded {
		t.Errorf("first model = %+v, want loaded org/lm", models[0])
	}
	if models[1].ID != "org/vlm" || models[1].Loaded {
		t.Errorf("second model = %+v, want unloaded org/vlm", models[1])
	}
	if auth != "" {
		t.Errorf("keyless mlx request sent Authorization %q", auth)
	}

	pKey := NewOpenAICompatibleProvider("openrouter", srv.URL, "secret", "m", "sys", 64)
	if _, err := pKey.ListModels(context.Background()); err != nil {
		t.Fatalf("ListModels with key: %v", err)
	}
	if auth != "Bearer secret" {
		t.Errorf("Authorization = %q, want Bearer secret", auth)
	}
}

func TestListModelsErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusInternalServerError)
	}))
	defer srv.Close()
	if _, err := NewOpenAICompatibleProvider("mlx", srv.URL, "", "m", "sys", 64).ListModels(context.Background()); err == nil {
		t.Error("non-2xx response should error")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := NewOpenAICompatibleProvider("mlx", srv.URL, "", "m", "sys", 64).ListModels(ctx); err == nil {
		t.Error("canceled context should error")
	}
}

package provider

import (
	"context"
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
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, `{"id":"x","object":"chat.completion","created":0,"model":"m",`+
					`"choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],`+
					`"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`)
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
			if p.Kind() != tc.kind {
				t.Errorf("Kind() = %q, want %q", p.Kind(), tc.kind)
			}
			if len(resp.Content) != 1 || resp.Content[0].Text != "hi" {
				t.Errorf("unexpected content: %+v", resp.Content)
			}
			if resp.StopReason != api.StopEndTurn {
				t.Errorf("stop reason = %s, want end_turn", resp.StopReason)
			}
			if tc.kind == "mlx" {
				if cost := p.EstimatedCostUSD(); cost != 0 {
					t.Errorf("mlx cost = %v, want 0", cost)
				}
			}
		})
	}
}

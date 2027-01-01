package provider

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"

	"github.com/hmpippo/building-my-own-coding-agent/internal/api"
	"github.com/hmpippo/building-my-own-coding-agent/internal/debug"
)

// AnthropicProvider is the reference Provider implementation. It is the
// only file in the harness that imports the Anthropic SDK.
type AnthropicProvider struct {
	client    anthropic.Client
	model     anthropic.Model
	maxTokens int64
	system    string

	mu    sync.Mutex
	total api.Usage // cumulative across every Send call on this provider
}

// NewAnthropicProvider takes the API key explicitly and disables the SDK's
// environment credential chain (ANTHROPIC_API_KEY, ANTHROPIC_AUTH_TOKEN,
// profiles, federation) so the credentials file is the single source of
// truth. ANTHROPIC_BASE_URL is still honored for proxy/test endpoints.
func NewAnthropicProvider(apiKey string, model anthropic.Model, maxTokens int64, system string) *AnthropicProvider {
	opts := []option.RequestOption{
		option.WithoutEnvironmentDefaults(),
		option.WithAPIKey(apiKey),
	}
	if baseURL := os.Getenv("ANTHROPIC_BASE_URL"); baseURL != "" {
		opts = append(opts, option.WithBaseURL(baseURL))
	}
	return &AnthropicProvider{
		client:    anthropic.NewClient(opts...),
		model:     model,
		maxTokens: maxTokens,
		system:    system,
	}
}

func (p *AnthropicProvider) Model() string { return string(p.model) }
func (p *AnthropicProvider) SetModel(name string) {
	p.mu.Lock()
	p.model = anthropic.Model(name)
	p.mu.Unlock()
}

// TotalUsage returns the cumulative tokens this provider has consumed since
// it was constructed. Subagents that share the provider contribute to the
// same total.
func (p *AnthropicProvider) TotalUsage() api.Usage {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.total
}

// EstimatedCostUSD multiplies the cumulative usage by the current model's
// per-million-token rates. Returns -1 for an unknown model.
func (p *AnthropicProvider) EstimatedCostUSD() float64 {
	p.mu.Lock()
	u := p.total
	model := string(p.model)
	p.mu.Unlock()
	rates, ok := modelPricing[model]
	if !ok {
		return -1
	}
	return float64(u.InputTokens)*rates.InputPerMillion/1_000_000 +
		float64(u.OutputTokens)*rates.OutputPerMillion/1_000_000 +
		float64(u.CacheCreationTokens)*rates.CacheCreationPerMillion/1_000_000 +
		float64(u.CacheReadTokens)*rates.CacheReadPerMillion/1_000_000
}

// pricing is per-million-token rates in USD. Update from
// https://www.anthropic.com/pricing when rates change.
type pricing struct {
	InputPerMillion         float64
	OutputPerMillion        float64
	CacheCreationPerMillion float64
	CacheReadPerMillion     float64
}

var modelPricing = map[string]pricing{
	"claude-opus-4-7":   {InputPerMillion: 15.00, OutputPerMillion: 75.00, CacheCreationPerMillion: 18.75, CacheReadPerMillion: 1.50},
	"claude-opus-4-6":   {InputPerMillion: 15.00, OutputPerMillion: 75.00, CacheCreationPerMillion: 18.75, CacheReadPerMillion: 1.50},
	"claude-sonnet-4-6": {InputPerMillion: 3.00, OutputPerMillion: 15.00, CacheCreationPerMillion: 3.75, CacheReadPerMillion: 0.30},
	"claude-haiku-4-5":  {InputPerMillion: 1.00, OutputPerMillion: 5.00, CacheCreationPerMillion: 1.25, CacheReadPerMillion: 0.10},
}

func (p *AnthropicProvider) Send(ctx context.Context, messages []api.Message, tools []api.ToolDef) (api.Response, error) {
	return p.Stream(ctx, messages, tools, nil)
}

// Stream implements provider.StreamingProvider by reading the Messages API
// event stream. Text deltas go to onText as they arrive; the returned Response
// is built from the accumulated message so tool-use JSON, stop reason, and
// usage stay identical to the non-streaming path.
func (p *AnthropicProvider) Stream(ctx context.Context, messages []api.Message, tools []api.ToolDef, onText func(string)) (api.Response, error) {
	reqSummary := fmt.Sprintf("→ anthropic.Stream model=%s msgs=%d tools=%d", p.model, len(messages), len(tools))
	reqID := debug.Recordp("provider", debug.LevelInfo, reqSummary, marshalRequestPayload(string(p.model), p.system, p.maxTokens, messages, tools))
	start := time.Now()
	stream := p.client.Messages.NewStreaming(ctx, anthropic.MessageNewParams{
		Model:     p.model,
		MaxTokens: p.maxTokens,
		System:    []anthropic.TextBlockParam{{Text: p.system}},
		Messages:  p.toMessages(messages),
		Tools:     p.toTools(tools),
		Thinking: anthropic.ThinkingConfigParamUnion{
			OfAdaptive: &anthropic.ThinkingConfigAdaptiveParam{},
		},
	})
	var msg anthropic.Message
	for stream.Next() {
		event := stream.Current()
		if err := msg.Accumulate(event); err != nil {
			stream.Close()
			debug.Recordfc(reqID, "provider", debug.LevelError, "← anthropic.Stream accumulate error: %v", err)
			return api.Response{}, err
		}
		if onText != nil {
			if ev, ok := event.AsAny().(anthropic.ContentBlockDeltaEvent); ok {
				if td, ok := ev.Delta.AsAny().(anthropic.TextDelta); ok && td.Text != "" {
					onText(td.Text)
				}
			}
		}
	}
	err := stream.Err()
	stream.Close()
	elapsed := time.Since(start).Round(time.Millisecond)
	if err != nil {
		debug.Recordfc(reqID, "provider", debug.LevelError, "← anthropic.Stream error (%v): %v", elapsed, err)
		return api.Response{}, err
	}

	resp := &msg
	out := api.Response{StopReason: fromStopReason(resp.StopReason)}
	for _, block := range resp.Content {
		switch v := block.AsAny().(type) {
		case anthropic.TextBlock:
			out.Content = append(out.Content, api.Block{Type: api.BlockText, Text: v.Text})
		case anthropic.ToolUseBlock:
			out.Content = append(out.Content, api.Block{
				Type:      api.BlockToolUse,
				ToolUseID: v.ID,
				ToolName:  v.Name,
				ToolInput: v.JSON.Input.Raw(),
			})
		}
	}

	out.Usage = api.Usage{
		InputTokens:         int(resp.Usage.InputTokens),
		OutputTokens:        int(resp.Usage.OutputTokens),
		CacheCreationTokens: int(resp.Usage.CacheCreationInputTokens),
		CacheReadTokens:     int(resp.Usage.CacheReadInputTokens),
	}
	p.mu.Lock()
	p.total = p.total.Add(out.Usage)
	p.mu.Unlock()
	respSummary := fmt.Sprintf("← anthropic.Stream (%v in=%d out=%d cache=%d/%d stop=%s)",
		elapsed, out.Usage.InputTokens, out.Usage.OutputTokens,
		out.Usage.CacheCreationTokens, out.Usage.CacheReadTokens, out.StopReason)
	debug.Recordpc(reqID, "provider", debug.LevelInfo, respSummary, marshalResponsePayload(out, elapsed))
	return out, nil
}

// DescribeImage implements provider.ImageDescriber with a one-shot Messages
// call containing just the image and prompt. It is deliberately separate from
// the conversation path: no system prompt, history, or tools go to the vision
// call, which keeps the extraction cacheable by image content alone.
func (p *AnthropicProvider) DescribeImage(ctx context.Context, img ImageInput, prompt string) (string, error) {
	p.mu.Lock()
	model := p.model
	p.mu.Unlock()

	reqID := debug.Recordp("provider", debug.LevelInfo,
		fmt.Sprintf("→ anthropic.DescribeImage model=%s type=%s bytes=%d", model, img.MediaType, len(img.Data)),
		prompt)
	start := time.Now()
	msg, err := p.client.Messages.New(ctx, anthropic.MessageNewParams{
		Model:     model,
		MaxTokens: p.maxTokens,
		Messages: []anthropic.MessageParam{anthropic.NewUserMessage(
			anthropic.NewImageBlockBase64(img.MediaType, base64.StdEncoding.EncodeToString(img.Data)),
			anthropic.NewTextBlock(prompt),
		)},
	})
	elapsed := time.Since(start).Round(time.Millisecond)
	if err != nil {
		debug.Recordfc(reqID, "provider", debug.LevelError, "← anthropic.DescribeImage error (%v): %v", elapsed, err)
		return "", err
	}

	var text strings.Builder
	for _, block := range msg.Content {
		if v, ok := block.AsAny().(anthropic.TextBlock); ok {
			text.WriteString(v.Text)
		}
	}
	usage := api.Usage{
		InputTokens:         int(msg.Usage.InputTokens),
		OutputTokens:        int(msg.Usage.OutputTokens),
		CacheCreationTokens: int(msg.Usage.CacheCreationInputTokens),
		CacheReadTokens:     int(msg.Usage.CacheReadInputTokens),
	}
	p.mu.Lock()
	p.total = p.total.Add(usage)
	p.mu.Unlock()
	debug.Recordfc(reqID, "provider", debug.LevelInfo,
		"← anthropic.DescribeImage (%v in=%d out=%d, %d chars)", elapsed, usage.InputTokens, usage.OutputTokens, text.Len())
	if strings.TrimSpace(text.String()) == "" {
		return "", errors.New("vision model returned no text")
	}
	return strings.TrimSpace(text.String()), nil
}

// VisionModel returns the current model id for cache-keying extraction.
func (p *AnthropicProvider) VisionModel() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return string(p.model)
}

func (p *AnthropicProvider) toMessages(messages []api.Message) []anthropic.MessageParam {
	out := make([]anthropic.MessageParam, 0, len(messages))
	for _, m := range messages {
		blocks := make([]anthropic.ContentBlockParamUnion, 0, len(m.Content))
		for _, b := range m.Content {
			switch b.Type {
			case api.BlockText:
				blocks = append(blocks, anthropic.NewTextBlock(b.Text))
			case api.BlockToolUse:
				blocks = append(blocks, anthropic.ContentBlockParamUnion{
					OfToolUse: &anthropic.ToolUseBlockParam{
						ID:    b.ToolUseID,
						Name:  b.ToolName,
						Input: json.RawMessage(b.ToolInput),
					},
				})
			case api.BlockToolResult:
				blocks = append(blocks, anthropic.NewToolResultBlock(b.ToolUseID, b.ToolResult, b.IsError))
			}
		}
		switch m.Role {
		case api.RoleUser:
			out = append(out, anthropic.NewUserMessage(blocks...))
		case api.RoleAssistant:
			out = append(out, anthropic.NewAssistantMessage(blocks...))
		}
	}
	return out
}

func (p *AnthropicProvider) toTools(tools []api.ToolDef) []anthropic.ToolUnionParam {
	out := make([]anthropic.ToolUnionParam, 0, len(tools))
	for _, t := range tools {
		out = append(out, anthropic.ToolUnionParam{
			OfTool: &anthropic.ToolParam{
				Name:        t.Name,
				Description: anthropic.String(t.Description),
				InputSchema: anthropic.ToolInputSchemaParam{
					Properties: t.InputSchema,
					Required:   t.Required,
				},
			},
		})
	}
	return out
}

func fromStopReason(s anthropic.StopReason) api.StopReason {
	switch s {
	case anthropic.StopReasonEndTurn:
		return api.StopEndTurn
	case anthropic.StopReasonToolUse:
		return api.StopToolUse
	default:
		return api.StopOther
	}
}

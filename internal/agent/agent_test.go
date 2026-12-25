package agent

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/hmpippo/building-my-own-coding-agent/internal/api"
	"github.com/hmpippo/building-my-own-coding-agent/internal/compact"
	"github.com/hmpippo/building-my-own-coding-agent/internal/permission"
	"github.com/hmpippo/building-my-own-coding-agent/internal/provider"
	"github.com/hmpippo/building-my-own-coding-agent/internal/tool"
)

// The agent loop prints `[tool] …` lines and assistant text to stdout by
// design (chapter 01). Tests don't silence them — running `go test -v`
// will interleave that output with the test runner's. Run without -v for
// a quiet pass/fail summary.

// echoTool is the minimal tool.Tool used by tests that need a registered
// tool but don't care about its behavior. It returns its raw input as the
// "tool result" so test code can confirm the agent's dispatch is wired up.
type echoTool struct{}

func (echoTool) Definition() api.ToolDef {
	return api.ToolDef{Name: "echo", Description: "echoes its input"}
}

func (echoTool) Execute(_ context.Context, in string) (string, bool) { return in, false }

// newTestAgent wires an Agent against the mock provider with the smallest
// useful surface area: an empty system prompt, an empty tool registry,
// no-op compaction. Tests opt into more by mutating the returned Agent.
func newTestAgent(p provider.Provider) *Agent {
	a := New(p, "", tool.NewRegistry())
	a.Compactor = compact.NoCompaction{}
	return a
}

// TestSendReturnsTextOnEndTurn exercises the simplest path: the model
// replies with a text block and a non-tool stop reason, and Send returns
// that text trimmed.
func TestSendReturnsTextOnEndTurn(t *testing.T) {
	p := provider.NewMockProvider(api.Response{
		StopReason: api.StopEndTurn,
		Content:    []api.Block{{Type: api.BlockText, Text: "hello there"}},
	})
	a := newTestAgent(p)

	got, err := a.Send(context.Background(), "hi")
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if got != "hello there" {
		t.Errorf("got %q, want %q", got, "hello there")
	}
	if p.Calls() != 1 {
		t.Errorf("provider calls = %d, want 1", p.Calls())
	}
}

// TestSendStreamsDeltasOnce verifies the streaming path hands each delta to
// OnText as it arrives, adds one closing newline, and doesn't re-print the
// completed response text block afterward.
func TestSendStreamsDeltasOnce(t *testing.T) {
	p := provider.NewMockProvider(api.Response{
		StopReason: api.StopEndTurn,
		Content:    []api.Block{{Type: api.BlockText, Text: "hello streaming world"}},
	})
	a := newTestAgent(p)
	var out strings.Builder
	a.OnText = func(s string) { out.WriteString(s) }

	got, err := a.Send(context.Background(), "hi")
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if got != "hello streaming world" {
		t.Errorf("got %q, want %q", got, "hello streaming world")
	}
	if out.String() != "hello streaming world\n" {
		t.Errorf("streamed output = %q, want deltas plus one newline", out.String())
	}
}

// TestSendStreamQuietKeepsSubagentsSilent: Quiet suppresses streamed deltas
// while the final returned text stays available to the subagent caller.
func TestSendStreamQuietKeepsSubagentsSilent(t *testing.T) {
	p := provider.NewMockProvider(api.Response{
		StopReason: api.StopEndTurn,
		Content:    []api.Block{{Type: api.BlockText, Text: "secret answer"}},
	})
	a := newTestAgent(p)
	a.Quiet = true
	var out strings.Builder
	a.OnText = func(s string) { out.WriteString(s) }

	got, err := a.Send(context.Background(), "hi")
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if got != "secret answer" {
		t.Errorf("got %q, want %q", got, "secret answer")
	}
	if out.Len() != 0 {
		t.Errorf("Quiet agent emitted %q, want nothing", out.String())
	}
}

// textOnlyProvider implements Provider but not StreamingProvider, exercising
// the agent's non-streaming fallback.
type textOnlyProvider struct{}

func (textOnlyProvider) Send(context.Context, []api.Message, []api.ToolDef) (api.Response, error) {
	return api.Response{
		StopReason: api.StopEndTurn,
		Content:    []api.Block{{Type: api.BlockText, Text: "full line"}},
	}, nil
}
func (textOnlyProvider) Model() string   { return "plain" }
func (textOnlyProvider) SetModel(string) {}

func TestSendFallsBackForNonStreamingProvider(t *testing.T) {
	a := newTestAgent(textOnlyProvider{})
	var calls []string
	a.OnText = func(s string) { calls = append(calls, s) }

	got, err := a.Send(context.Background(), "hi")
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if got != "full line" {
		t.Errorf("got %q, want %q", got, "full line")
	}
	if len(calls) != 1 || calls[0] != "full line\n" {
		t.Errorf("output = %q, want one full-line write", calls)
	}
}

// midFailProvider emits one delta and then fails, checking the agent closes
// the streamed line even when the stream errors.
type midFailProvider struct{}

func (midFailProvider) Send(context.Context, []api.Message, []api.ToolDef) (api.Response, error) {
	return api.Response{}, errors.New("boom")
}
func (midFailProvider) Stream(_ context.Context, _ []api.Message, _ []api.ToolDef, onText func(string)) (api.Response, error) {
	onText("partial")
	return api.Response{}, errors.New("boom")
}
func (midFailProvider) Model() string   { return "fail" }
func (midFailProvider) SetModel(string) {}

func TestSendStreamErrorClosesLine(t *testing.T) {
	a := newTestAgent(midFailProvider{})
	var out strings.Builder
	a.OnText = func(s string) { out.WriteString(s) }

	_, err := a.Send(context.Background(), "hi")
	if err == nil {
		t.Fatal("expected stream error, got nil")
	}
	if out.String() != "partial\n" {
		t.Errorf("output = %q, want partial delta + newline", out.String())
	}
}

// TestSendLoopsOnToolUse covers the tool-use round-trip: the model asks
// for `echo`, the agent dispatches it, the agent loops back to the model
// with the tool result appended, the model returns text, Send returns it.
// We also verify the second request to the provider carries the tool
// result block — that's the "errors as tool results" contract from
// chapter 02 in action.
func TestSendLoopsOnToolUse(t *testing.T) {
	p := provider.NewMockProvider(
		api.Response{
			StopReason: api.StopToolUse,
			Content: []api.Block{{
				Type:      api.BlockToolUse,
				ToolUseID: "t1",
				ToolName:  "echo",
				ToolInput: `{"x":1}`,
			}},
		},
		api.Response{
			StopReason: api.StopEndTurn,
			Content:    []api.Block{{Type: api.BlockText, Text: "done"}},
		},
	)
	reg := tool.NewRegistry()
	reg.Register(echoTool{})
	a := newTestAgent(p)
	a.Tools = reg

	got, err := a.Send(context.Background(), "do it")
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if got != "done" {
		t.Errorf("got %q, want %q", got, "done")
	}
	if p.Calls() != 2 {
		t.Errorf("provider calls = %d, want 2", p.Calls())
	}
	last := p.LastSent()
	if !hasToolResult(last, "t1") {
		t.Errorf("second request to provider missing tool_result for t1; got %d messages", len(last))
	}
}

// TestSendDeniedToolCallBecomesErrorToolResult: when the permission policy
// says no, the tool never runs and the model gets a normal error tool result
// it can recover from (chapter 02's "errors as tool results" contract).
func TestSendDeniedToolCallBecomesErrorToolResult(t *testing.T) {
	p := provider.NewMockProvider(
		api.Response{
			StopReason: api.StopToolUse,
			Content: []api.Block{{
				Type:      api.BlockToolUse,
				ToolUseID: "t1",
				ToolName:  "echo",
				ToolInput: `{"x":1}`,
			}},
		},
		api.Response{
			StopReason: api.StopEndTurn,
			Content:    []api.Block{{Type: api.BlockText, Text: "ok"}},
		},
	)
	reg := tool.NewRegistry()
	reg.Register(echoTool{})
	a := newTestAgent(p)
	a.Tools = reg
	a.Policy = permission.AlwaysAsk{Confirm: func(string, string) bool { return false }}

	if _, err := a.Send(context.Background(), "do it"); err != nil {
		t.Fatalf("Send: %v", err)
	}
	var found bool
	for _, m := range p.LastSent() {
		for _, b := range m.Content {
			if b.Type == api.BlockToolResult && b.ToolUseID == "t1" {
				found = true
				if b.ToolResult != "user denied this tool call" {
					t.Errorf("result = %q, want denial message", b.ToolResult)
				}
				if !b.IsError {
					t.Error("denied tool result should have IsError=true")
				}
			}
		}
	}
	if !found {
		t.Fatal("second request to provider missing tool_result for t1")
	}
}

// TestSendStopsAtMaxTurns confirms the safety clamp: a provider that
// keeps requesting tools indefinitely is bounded by Agent.MaxTurns. The
// loop terminates with a max-turns error rather than spinning forever.
func TestSendStopsAtMaxTurns(t *testing.T) {
	p := &provider.MockProvider{
		Responses: []api.Response{{
			StopReason: api.StopToolUse,
			Content: []api.Block{{
				Type:      api.BlockToolUse,
				ToolUseID: "t",
				ToolName:  "echo",
				ToolInput: `{}`,
			}},
		}},
		RepeatLast: true, // make the mock loop forever
	}
	reg := tool.NewRegistry()
	reg.Register(echoTool{})
	a := newTestAgent(p)
	a.Tools = reg
	a.MaxTurns = 3

	_, err := a.Send(context.Background(), "loop forever")
	if err == nil {
		t.Fatal("expected max-turns error, got nil")
	}
	if !strings.Contains(err.Error(), "max turns") {
		t.Errorf("err = %v, want one mentioning max turns", err)
	}
	if p.Calls() != 3 {
		t.Errorf("provider calls = %d, want 3 (MaxTurns)", p.Calls())
	}
}

// TestSendPropagatesProviderError makes sure a provider failure bubbles
// out of Send instead of being swallowed. The error itself should be the
// exact sentinel — no wrapping at this layer.
func TestSendPropagatesProviderError(t *testing.T) {
	sentinel := errors.New("provider exploded")
	p := &provider.MockProvider{Err: sentinel}
	a := newTestAgent(p)

	_, err := a.Send(context.Background(), "hi")
	if !errors.Is(err, sentinel) {
		t.Errorf("err = %v, want %v", err, sentinel)
	}
}

// blockingProvider blocks the first Send until its context is cancelled,
// then succeeds on later calls. Used to exercise cancellation.
type blockingProvider struct {
	started chan struct{}
	calls   int
}

func (p *blockingProvider) Send(ctx context.Context, _ []api.Message, _ []api.ToolDef) (api.Response, error) {
	p.calls++
	if p.calls == 1 {
		close(p.started)
		<-ctx.Done()
		return api.Response{}, ctx.Err()
	}
	return api.Response{
		StopReason: api.StopEndTurn,
		Content:    []api.Block{{Type: api.BlockText, Text: "ok"}},
	}, nil
}

func (p *blockingProvider) Model() string   { return "blocking" }
func (p *blockingProvider) SetModel(string) {}

// TestSendCancelKeepsHistoryValid verifies that cancelling mid-request
// returns the context error and appends a synthetic assistant message so a
// follow-up send does not leave two user messages in a row.
func TestSendCancelKeepsHistoryValid(t *testing.T) {
	p := &blockingProvider{started: make(chan struct{})}
	a := newTestAgent(p)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := a.Send(ctx, "hi")
		done <- err
	}()
	<-p.started
	cancel()

	err := <-done
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Send err = %v, want context.Canceled", err)
	}
	msgs := a.Messages()
	if len(msgs) != 2 {
		t.Fatalf("messages after cancel = %d, want 2", len(msgs))
	}
	if msgs[1].Role != api.RoleAssistant || len(msgs[1].Content) == 0 ||
		!strings.Contains(msgs[1].Content[0].Text, "interrupted") {
		t.Fatalf("missing synthetic interrupted assistant message: %+v", msgs[1])
	}

	got, err := a.Send(context.Background(), "again")
	if err != nil {
		t.Fatalf("follow-up Send: %v", err)
	}
	if got != "ok" {
		t.Errorf("follow-up got %q, want %q", got, "ok")
	}
}

// hasToolResult scans messages for a tool_result block matching id.
func hasToolResult(messages []api.Message, id string) bool {
	for _, m := range messages {
		for _, b := range m.Content {
			if b.Type == api.BlockToolResult && b.ToolUseID == id {
				return true
			}
		}
	}
	return false
}

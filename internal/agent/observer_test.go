package agent

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/hmpippo/building-my-own-coding-agent/internal/api"
	"github.com/hmpippo/building-my-own-coding-agent/internal/compact"
	"github.com/hmpippo/building-my-own-coding-agent/internal/provider"
	"github.com/hmpippo/building-my-own-coding-agent/internal/tool"
)

type recordingObserver struct {
	appends     []string // reason of each appended message
	reasons     []string // reason of each replace, prefixed with "replace:"
	compactions []api.Compaction
	err         error // returned from every callback when set
}

func (o *recordingObserver) MessageAppended(_ api.Message, reason string) error {
	o.appends = append(o.appends, reason)
	return o.err
}

func (o *recordingObserver) MessagesReplaced(msgs []api.Message, reason string) error {
	o.reasons = append(o.reasons, "replace:"+reason)
	return o.err
}

func (o *recordingObserver) CompactionApplied(_ []api.Message, c api.Compaction) error {
	o.compactions = append(o.compactions, c)
	return o.err
}

func TestObserverSeesEveryMessageBoundary(t *testing.T) {
	p := provider.NewMockProvider(
		api.Response{
			StopReason: api.StopToolUse,
			Content: []api.Block{{
				Type:      api.BlockToolUse,
				ToolUseID: "t1",
				ToolName:  "echo",
				ToolInput: `{}`,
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
	obs := &recordingObserver{}
	a.SetObserver(obs)

	if _, err := a.Send(context.Background(), "do it"); err != nil {
		t.Fatalf("Send: %v", err)
	}
	want := []string{"user", "assistant", "tool_result", "assistant"}
	if strings.Join(obs.appends, ",") != strings.Join(want, ",") {
		t.Fatalf("appends = %v, want %v", obs.appends, want)
	}
}

func TestObserverReplaceAndClear(t *testing.T) {
	obs := &recordingObserver{}
	a := newTestAgent(provider.NewMockProvider())
	a.SetObserver(obs)

	a.SetMessages([]api.Message{{Role: api.RoleUser}})
	a.ClearMessages()

	want := []string{"replace:set_messages", "replace:clear"}
	if strings.Join(obs.reasons, ",") != strings.Join(want, ",") {
		t.Fatalf("replaces = %v, want %v", obs.reasons, want)
	}
}

func TestObserverErrorDoesNotFailSend(t *testing.T) {
	p := provider.NewMockProvider(api.Response{
		StopReason: api.StopEndTurn,
		Content:    []api.Block{{Type: api.BlockText, Text: "ok"}},
	})
	a := newTestAgent(p)
	a.SetObserver(&recordingObserver{err: errors.New("disk full")})

	got, err := a.Send(context.Background(), "hi")
	if err != nil {
		t.Fatalf("Send returned observer error: %v", err)
	}
	if got != "ok" {
		t.Fatalf("got %q, want ok", got)
	}
}

func TestObserverDetachWithNil(t *testing.T) {
	obs := &recordingObserver{}
	a := newTestAgent(provider.NewMockProvider())
	a.SetObserver(obs)
	a.SetObserver(nil)
	a.SetMessages(nil)
	if len(obs.reasons) != 0 {
		t.Fatalf("detached observer still received %v", obs.reasons)
	}
}

func TestAutomaticCompactionRecordsMetadataAndNotifiesUI(t *testing.T) {
	p := provider.NewMockProvider(
		api.Response{
			StopReason: api.StopEndTurn,
			Content:    []api.Block{{Type: api.BlockText, Text: "short summary"}},
			Usage:      api.Usage{InputTokens: 107300, OutputTokens: 1700},
		},
		api.Response{
			StopReason: api.StopEndTurn,
			Content:    []api.Block{{Type: api.BlockText, Text: "answer"}},
		},
	)
	a := newTestAgent(p)
	a.Compactor = &compact.Summarize{Provider: p, Threshold: 3, KeepRecent: 1}
	a.messages = []api.Message{
		{Role: api.RoleUser, Content: []api.Block{{Type: api.BlockText, Text: "old question"}}},
		{Role: api.RoleAssistant, Content: []api.Block{{Type: api.BlockText, Text: "old answer"}}},
	}
	obs := &recordingObserver{}
	a.SetObserver(obs)
	var shown []api.Compaction
	a.OnCompaction = func(c api.Compaction) { shown = append(shown, c) }

	got, err := a.Send(context.Background(), "new question")
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if got != "answer" {
		t.Fatalf("got %q, want answer", got)
	}
	if len(shown) != 1 || len(obs.compactions) != 1 {
		t.Fatalf("shown=%d observed=%d, want 1 each", len(shown), len(obs.compactions))
	}
	c := shown[0]
	if c.OldMessages != 2 || c.Strategy != "Summarize" {
		t.Fatalf("compaction metadata = %+v", c)
	}
	if c.Usage != (api.Usage{InputTokens: 107300, OutputTokens: 1700}) {
		t.Fatalf("compaction usage = %+v", c.Usage)
	}
	if c.Summary == nil || !strings.Contains(c.Summary.Content[0].Text, "short summary") {
		t.Fatalf("compaction summary = %+v", c.Summary)
	}
	if len(a.Messages()) != 3 || a.Messages()[0].Content[0].Text != "[earlier conversation summary]\nshort summary" {
		t.Fatalf("live messages not compacted: %+v", a.Messages())
	}
}

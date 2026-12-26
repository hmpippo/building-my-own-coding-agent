package agent

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/hmpippo/building-my-own-coding-agent/internal/api"
	"github.com/hmpippo/building-my-own-coding-agent/internal/provider"
	"github.com/hmpippo/building-my-own-coding-agent/internal/tool"
)

type recordingObserver struct {
	appends []string // reason of each appended message
	reasons []string // reason of each replace, prefixed with "replace:"
	err     error    // returned from every callback when set
}

func (o *recordingObserver) MessageAppended(_ api.Message, reason string) error {
	o.appends = append(o.appends, reason)
	return o.err
}

func (o *recordingObserver) MessagesReplaced(msgs []api.Message, reason string) error {
	o.reasons = append(o.reasons, "replace:"+reason)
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

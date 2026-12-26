package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hmpippo/building-my-own-coding-agent/internal/api"
)

func userMsg(text string) api.Message {
	return api.Message{Role: api.RoleUser, Content: []api.Block{{Type: api.BlockText, Text: text}}}
}

func assistantMsg(text string) api.Message {
	return api.Message{Role: api.RoleAssistant, Content: []api.Block{{Type: api.BlockText, Text: text}}}
}

func newTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return s
}

func TestAppendReplayRoundTrip(t *testing.T) {
	s := newTestStore(t)
	w, err := s.Start(Meta{Title: "hello", Provider: "anthropic", Model: "m1", Cwd: "/tmp/x"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	id := w.ID()
	msgs := []api.Message{
		userMsg("hi"),
		{Role: api.RoleAssistant, Content: []api.Block{
			{Type: api.BlockText, Text: "checking"},
			{Type: api.BlockToolUse, ToolUseID: "tu1", ToolName: "bash", ToolInput: `{"cmd":"ls"}`},
		}},
		{Role: api.RoleUser, Content: []api.Block{{Type: api.BlockToolResult, ToolUseID: "tu1", ToolResult: "ok"}}},
		assistantMsg("done"),
	}
	for i, m := range msgs {
		if err := w.Append(m, "test"); err != nil {
			t.Fatalf("Append %d: %v", i, err)
		}
	}
	if err := w.Close("quit"); err != nil {
		t.Fatalf("Close: %v", err)
	}

	snap, err := s.Load(id)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(snap.Messages) != len(msgs) {
		t.Fatalf("messages = %d, want %d", len(snap.Messages), len(msgs))
	}
	for i := range msgs {
		if got, want := snap.Messages[i].Content[0].Type, msgs[i].Content[0].Type; got != want {
			t.Fatalf("msg %d type = %q, want %q", i, got, want)
		}
	}
	if snap.Messages[1].Content[1].ToolInput != `{"cmd":"ls"}` {
		t.Fatalf("tool input not preserved: %q", snap.Messages[1].Content[1].ToolInput)
	}
	if snap.Summary.Title != "hello" || snap.Summary.Provider != "anthropic" || snap.Summary.Model != "m1" {
		t.Fatalf("summary = %+v", snap.Summary)
	}
	if snap.Summary.MessageCount != 4 {
		t.Fatalf("MessageCount = %d, want 4", snap.Summary.MessageCount)
	}
	if !snap.Summary.Ended || snap.Summary.EndReason != "quit" {
		t.Fatalf("Ended = %v reason = %q, want true/quit", snap.Summary.Ended, snap.Summary.EndReason)
	}
}

func TestReplaceReplaysLiveHistory(t *testing.T) {
	s := newTestStore(t)
	w, err := s.Start(Meta{Title: "compaction"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	for _, m := range []api.Message{userMsg("1"), assistantMsg("2"), userMsg("3")} {
		if err := w.Append(m, "test"); err != nil {
			t.Fatal(err)
		}
	}
	compacted := []api.Message{userMsg("summary"), assistantMsg("recent")}
	if err := w.Replace(compacted, "compact"); err != nil {
		t.Fatal(err)
	}
	if err := w.Append(assistantMsg("after"), "assistant"); err != nil {
		t.Fatal(err)
	}
	w.Close("quit")

	snap, err := s.Load(w.ID())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(snap.Messages) != 3 {
		t.Fatalf("messages = %d, want 3 (replace + append)", len(snap.Messages))
	}
	if snap.Messages[0].Content[0].Text != "summary" || snap.Messages[2].Content[0].Text != "after" {
		t.Fatalf("unexpected replay: %+v", snap.Messages)
	}
}

func TestTruncatedFinalLineIgnored(t *testing.T) {
	s := newTestStore(t)
	w, err := s.Start(Meta{Title: "crash"})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Append(userMsg("kept"), "user"); err != nil {
		t.Fatal(err)
	}
	// Close normally, then append a partial line simulating a crash mid-write.
	w.Close("quit")
	f, err := os.OpenFile(filepath.Join(s.Dir(), w.ID()+".jsonl"), os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"type":"append","seq":99,"message":{"role":"assistant"`); err != nil {
		t.Fatal(err)
	}
	f.Close()

	snap, err := s.Load(w.ID())
	if err != nil {
		t.Fatalf("Load with truncated tail: %v", err)
	}
	if len(snap.Messages) != 1 || snap.Messages[0].Content[0].Text != "kept" {
		t.Fatalf("messages = %+v, want only the complete event", snap.Messages)
	}
}

func TestManagerLazyCreateAndTitle(t *testing.T) {
	s := newTestStore(t)
	m := NewManager(s, Meta{Cwd: "/work", Provider: "anthropic", Model: "m"})
	if m.ActiveID() != "" {
		t.Fatalf("ActiveID before any message = %q, want empty", m.ActiveID())
	}
	prompt := "  fix the   spinner bug\nsecond line that should not be in the title"
	if err := m.MessageAppended(userMsg(prompt), "user"); err != nil {
		t.Fatal(err)
	}
	id := m.ActiveID()
	if id == "" {
		t.Fatal("ActiveID empty after first message")
	}
	list, err := m.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("list len = %d, want 1", len(list))
	}
	if want := "fix the spinner bug"; list[0].Title != want {
		t.Fatalf("title = %q, want %q", list[0].Title, want)
	}
	if list[0].MessageCount != 1 {
		t.Fatalf("count = %d, want 1", list[0].MessageCount)
	}
}

func TestManagerNewSessionRotates(t *testing.T) {
	s := newTestStore(t)
	m := NewManager(s, Meta{Provider: "p", Model: "m"})
	if err := m.MessageAppended(userMsg("first session"), "user"); err != nil {
		t.Fatal(err)
	}
	first := m.ActiveID()
	if err := m.NewSession(); err != nil {
		t.Fatal(err)
	}
	if m.ActiveID() != "" {
		t.Fatalf("ActiveID after NewSession = %q, want empty", m.ActiveID())
	}
	snap, err := s.Load(first)
	if err != nil {
		t.Fatal(err)
	}
	if !snap.Summary.Ended || snap.Summary.EndReason != "new" {
		t.Fatalf("first session ended=%v reason=%q, want true/new", snap.Summary.Ended, snap.Summary.EndReason)
	}
	if err := m.MessageAppended(userMsg("second session"), "user"); err != nil {
		t.Fatal(err)
	}
	second := m.ActiveID()
	if second == first {
		t.Fatalf("second session reused id %q", second)
	}
	if err := m.Close("quit"); err != nil {
		t.Fatal(err)
	}
}

func TestManagerResumeContinuesSameFile(t *testing.T) {
	s := newTestStore(t)
	m := NewManager(s, Meta{Provider: "p", Model: "m"})
	if err := m.MessageAppended(userMsg("first prompt"), "user"); err != nil {
		t.Fatal(err)
	}
	first := m.ActiveID()
	if err := m.MessageAppended(assistantMsg("first reply"), "assistant"); err != nil {
		t.Fatal(err)
	}
	if err := m.NewSession(); err != nil {
		t.Fatal(err)
	}
	if err := m.MessageAppended(userMsg("other"), "user"); err != nil {
		t.Fatal(err)
	}
	other := m.ActiveID()

	snap, err := m.Resume(first)
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if m.ActiveID() != first {
		t.Fatalf("ActiveID = %q, want %q", m.ActiveID(), first)
	}
	if len(snap.Messages) != 2 || snap.Summary.Ended {
		t.Fatalf("resumed snapshot = %d msgs ended=%v", len(snap.Messages), snap.Summary.Ended)
	}
	if err := m.MessageAppended(userMsg("continued"), "user"); err != nil {
		t.Fatal(err)
	}
	if err := m.Close("quit"); err != nil {
		t.Fatal(err)
	}

	got, err := s.Load(first)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Messages) != 3 || got.Messages[2].Content[0].Text != "continued" {
		t.Fatalf("resumed messages = %+v", got.Messages)
	}
	// The previously active session was ended with reason "switch".
	otherSnap, err := s.Load(other)
	if err != nil {
		t.Fatal(err)
	}
	if !otherSnap.Summary.Ended || otherSnap.Summary.EndReason != "switch" {
		t.Fatalf("other session ended=%v reason=%q, want true/switch", otherSnap.Summary.Ended, otherSnap.Summary.EndReason)
	}
}

func TestDanglingToolUseRepaired(t *testing.T) {
	s := newTestStore(t)
	w, err := s.Start(Meta{Title: "crash mid-tool"})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Append(userMsg("run it"), "user"); err != nil {
		t.Fatal(err)
	}
	if err := w.Append(api.Message{
		Role: api.RoleAssistant,
		Content: []api.Block{
			{Type: api.BlockToolUse, ToolUseID: "tu1", ToolName: "bash", ToolInput: `{}`},
			{Type: api.BlockToolUse, ToolUseID: "tu2", ToolName: "bash", ToolInput: `{}`},
		},
	}, "assistant"); err != nil {
		t.Fatal(err)
	}
	// Only one tool result made it to disk before the crash.
	if err := w.Append(api.Message{
		Role:    api.RoleUser,
		Content: []api.Block{{Type: api.BlockToolResult, ToolUseID: "tu1", ToolResult: "ok"}},
	}, "tool_result"); err != nil {
		t.Fatal(err)
	}
	w.Close("quit")

	snap, err := s.Load(w.ID())
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Messages) != 3 {
		t.Fatalf("messages = %d, want 3 (missing result merged into existing tool_result message)", len(snap.Messages))
	}
	last := snap.Messages[2]
	if !last.HasToolResult() || len(last.Content) != 2 {
		t.Fatalf("repaired message = %+v", last)
	}
	if last.Content[1].ToolUseID != "tu2" || !last.Content[1].IsError {
		t.Fatalf("synthetic result = %+v", last.Content[1])
	}
}

func TestListNewestFirst(t *testing.T) {
	s := newTestStore(t)
	old, _ := s.Start(Meta{Title: "old"})
	old.Close("quit")
	time.Sleep(2 * time.Millisecond)
	newer, _ := s.Start(Meta{Title: "newer"})
	newer.Close("quit")

	list, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("list len = %d, want 2", len(list))
	}
	if list[0].Title != "newer" || list[1].Title != "old" {
		t.Fatalf("order = [%s, %s], want newest first", list[0].Title, list[1].Title)
	}
}

func TestUpdateProviderModelPersists(t *testing.T) {
	s := newTestStore(t)
	m := NewManager(s, Meta{Provider: "anthropic", Model: "m1"})
	if err := m.MessageAppended(userMsg("hello"), "user"); err != nil {
		t.Fatal(err)
	}
	id := m.ActiveID()
	if err := m.UpdateProviderModel("openai", "gpt-5"); err != nil {
		t.Fatal(err)
	}
	snap, err := s.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Summary.Provider != "openai" || snap.Summary.Model != "gpt-5" {
		t.Fatalf("summary = %+v, want openai/gpt-5", snap.Summary)
	}
	if len(snap.Messages) != 1 {
		t.Fatalf("meta event changed messages: %d", len(snap.Messages))
	}
}

func TestLongTitleClipped(t *testing.T) {
	long := strings.Repeat("a", 100)
	if got := titleFromMessages([]api.Message{userMsg(long)}); len([]rune(got)) != 58 {
		t.Fatalf("title runes = %d (%q), want 58 with ellipsis", len([]rune(got)), got)
	}
}

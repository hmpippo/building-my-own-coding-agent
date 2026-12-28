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

func TestUsageRoundTripAndTotals(t *testing.T) {
	s := newTestStore(t)
	m := NewManager(s, Meta{Title: "usage", Provider: "anthropic", Model: "m1"})
	if err := m.MessageAppended(userMsg("one"), "user"); err != nil {
		t.Fatal(err)
	}
	id := m.ActiveID()
	t1 := api.Usage{InputTokens: 100, OutputTokens: 10, CacheCreationTokens: 5, CacheReadTokens: 20}
	t2 := api.Usage{InputTokens: 200, OutputTokens: 20, CacheReadTokens: 40}
	if err := m.RecordUsage(t1, 0.01, true); err != nil {
		t.Fatal(err)
	}
	if err := m.RecordUsage(t2, 0.02, true); err != nil {
		t.Fatal(err)
	}
	u, cost := m.Usage()
	if u != t1.Add(t2) || cost < 0.0299 || cost > 0.0301 {
		t.Fatalf("manager usage = %+v cost=%v", u, cost)
	}
	if err := m.Close("quit"); err != nil {
		t.Fatal(err)
	}
	snap, err := s.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Summary.Usage != t1.Add(t2) {
		t.Fatalf("summary usage = %+v, want %+v", snap.Summary.Usage, t1.Add(t2))
	}
	if !snap.Summary.CostKnown || snap.Summary.CostUSD < 0.0299 || snap.Summary.CostUSD > 0.0301 {
		t.Fatalf("summary cost = %v known=%v", snap.Summary.CostUSD, snap.Summary.CostKnown)
	}
	if len(snap.TurnUsages) != 2 || snap.TurnUsages[0].Usage != t1 || snap.TurnUsages[1].Usage != t2 {
		t.Fatalf("turn usages = %+v", snap.TurnUsages)
	}
	raw, err := os.ReadFile(filepath.Join(s.Dir(), id+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"type":"usage"`) || !strings.Contains(string(raw), `"total_usage"`) {
		t.Fatalf("session file missing usage events or running totals:\n%s", raw)
	}
}

func TestManagerResumeRestoresUsageAndNewResets(t *testing.T) {
	s := newTestStore(t)
	m := NewManager(s, Meta{Provider: "p", Model: "m"})
	if err := m.MessageAppended(userMsg("first"), "user"); err != nil {
		t.Fatal(err)
	}
	first := m.ActiveID()
	used := api.Usage{InputTokens: 50, OutputTokens: 5, CacheReadTokens: 10}
	if err := m.RecordUsage(used, 0.004, true); err != nil {
		t.Fatal(err)
	}
	if err := m.NewSession(); err != nil {
		t.Fatal(err)
	}
	if u, _ := m.Usage(); !u.IsZero() {
		t.Fatalf("NewSession did not reset usage: %+v", u)
	}
	snap, err := m.Resume(first)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Summary.Usage != used {
		t.Fatalf("resumed summary usage = %+v, want %+v", snap.Summary.Usage, used)
	}
	if u, cost := m.Usage(); u != used || cost != 0.004 {
		t.Fatalf("resumed manager usage = %+v cost=%v, want %+v/0.004", u, cost, used)
	}
	more := api.Usage{InputTokens: 1, OutputTokens: 1}
	if err := m.RecordUsage(more, 0.001, true); err != nil {
		t.Fatal(err)
	}
	if u, _ := m.Usage(); u != used.Add(more) {
		t.Fatalf("post-resume usage = %+v, want %+v", u, used.Add(more))
	}
}

func TestUsageUnknownCostMarksSessionUnknown(t *testing.T) {
	s := newTestStore(t)
	w, err := s.Start(Meta{Title: "unknown"})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.RecordUsage(api.Usage{InputTokens: 10, OutputTokens: 2}, 0, false); err != nil {
		t.Fatal(err)
	}
	if err := w.RecordUsage(api.Usage{InputTokens: 5, OutputTokens: 1}, 0.01, true); err != nil {
		t.Fatal(err)
	}
	id := w.ID()
	if err := w.Close("quit"); err != nil {
		t.Fatal(err)
	}
	snap, err := s.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Summary.Usage != (api.Usage{InputTokens: 15, OutputTokens: 3}) {
		t.Fatalf("usage = %+v", snap.Summary.Usage)
	}
	if snap.Summary.CostKnown {
		t.Fatal("session with an unknown-cost turn must report CostKnown=false")
	}
}

func TestLegacySessionLoadsZeroUsage(t *testing.T) {
	s := newTestStore(t)
	w, err := s.Start(Meta{Title: "legacy"})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Append(userMsg("hi"), "user"); err != nil {
		t.Fatal(err)
	}
	id := w.ID()
	if err := w.Close("quit"); err != nil {
		t.Fatal(err)
	}
	snap, err := s.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	if !snap.Summary.Usage.IsZero() || snap.Summary.CostKnown || len(snap.TurnUsages) != 0 {
		t.Fatalf("legacy session should have zero usage: %+v turns=%d", snap.Summary, len(snap.TurnUsages))
	}
}

func TestCompactionTranscriptPreservesOldMessagesAndSummary(t *testing.T) {
	s := newTestStore(t)
	w, err := s.Start(Meta{Title: "compaction transcript"})
	if err != nil {
		t.Fatal(err)
	}
	oldQ := userMsg("old question")
	oldA := assistantMsg("old answer")
	recentQ := userMsg("recent question")
	recentA := assistantMsg("recent answer")
	for _, m := range []api.Message{oldQ, oldA, recentQ, recentA} {
		if err := w.Append(m, "test"); err != nil {
			t.Fatal(err)
		}
	}
	summary := userMsg("[earlier conversation summary]\nshort summary")
	usage := api.Usage{InputTokens: 107300, OutputTokens: 1700}
	c := api.Compaction{
		Strategy:    "Summarize",
		OldMessages: 2,
		Summary:     &summary,
		Usage:       usage,
	}
	compacted := []api.Message{summary, recentQ, recentA}
	if err := w.ReplaceCompaction(compacted, c, "compact"); err != nil {
		t.Fatal(err)
	}
	if err := w.Append(assistantMsg("after compaction"), "assistant"); err != nil {
		t.Fatal(err)
	}
	id := w.ID()
	if err := w.Close("quit"); err != nil {
		t.Fatal(err)
	}

	snap, err := s.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Messages) != 4 || snap.Messages[0].Content[0].Text != summary.Content[0].Text {
		t.Fatalf("active messages = %+v", snap.Messages)
	}

	var textOrder []string
	var gotCompaction *api.Compaction
	for _, entry := range snap.Transcript {
		if entry.Compaction != nil {
			gotCompaction = entry.Compaction
			textOrder = append(textOrder, "<compaction>")
			continue
		}
		if entry.Message != nil {
			textOrder = append(textOrder, entry.Message.Content[0].Text)
		}
	}
	wantOrder := []string{
		"old question",
		"old answer",
		"<compaction>",
		"recent question",
		"recent answer",
		"after compaction",
	}
	if strings.Join(textOrder, "|") != strings.Join(wantOrder, "|") {
		t.Fatalf("transcript order = %v, want %v", textOrder, wantOrder)
	}
	if gotCompaction == nil || gotCompaction.Usage != usage || gotCompaction.Strategy != "Summarize" {
		t.Fatalf("compaction metadata = %+v", gotCompaction)
	}
	if gotCompaction.Summary == nil || !strings.Contains(gotCompaction.Summary.Content[0].Text, "short summary") {
		t.Fatalf("compaction summary = %+v", gotCompaction.Summary)
	}
}

func TestMultipleCompactionsKeepOrderWithoutDuplicates(t *testing.T) {
	s := newTestStore(t)
	w, err := s.Start(Meta{Title: "multiple compactions"})
	if err != nil {
		t.Fatal(err)
	}
	a1, a2 := userMsg("a1"), assistantMsg("a2")
	b1, b2 := userMsg("b1"), assistantMsg("b2")
	for _, m := range []api.Message{a1, a2, b1, b2} {
		if err := w.Append(m, "test"); err != nil {
			t.Fatal(err)
		}
	}
	sum1 := userMsg("[earlier conversation summary]\nsum1")
	if err := w.ReplaceCompaction(
		[]api.Message{sum1, b1, b2},
		api.Compaction{Strategy: "Summarize", OldMessages: 2, Summary: &sum1},
		"compact",
	); err != nil {
		t.Fatal(err)
	}
	c1 := userMsg("c1")
	if err := w.Append(c1, "user"); err != nil {
		t.Fatal(err)
	}
	sum2 := userMsg("[earlier conversation summary]\nsum2")
	if err := w.ReplaceCompaction(
		[]api.Message{sum2, c1},
		api.Compaction{Strategy: "Summarize", OldMessages: 3, Summary: &sum2},
		"compact",
	); err != nil {
		t.Fatal(err)
	}
	id := w.ID()
	w.Close("quit")
	snap, err := s.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, entry := range snap.Transcript {
		if entry.Compaction != nil {
			order = append(order, "<compaction>")
		} else if entry.Message != nil {
			order = append(order, entry.Message.Content[0].Text)
		}
	}
	want := []string{"a1", "a2", "<compaction>", "b1", "b2", "<compaction>", "c1"}
	if strings.Join(order, "|") != strings.Join(want, "|") {
		t.Fatalf("transcript = %v, want %v", order, want)
	}
}

func TestLegacyCompactionReplaceReconstructsTranscript(t *testing.T) {
	s := newTestStore(t)
	w, err := s.Start(Meta{Title: "legacy compaction"})
	if err != nil {
		t.Fatal(err)
	}
	oldQ, oldA := userMsg("old q"), assistantMsg("old a")
	recentQ, recentA := userMsg("recent q"), assistantMsg("recent a")
	for _, m := range []api.Message{oldQ, oldA, recentQ, recentA} {
		if err := w.Append(m, "test"); err != nil {
			t.Fatal(err)
		}
	}
	summary := userMsg("[earlier conversation summary]\nlegacy summary")
	// Older /compact summarize persisted reason set_messages and no metadata.
	if err := w.Replace([]api.Message{summary, recentQ, recentA}, "set_messages"); err != nil {
		t.Fatal(err)
	}
	id := w.ID()
	w.Close("quit")
	snap, err := s.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Messages) != 3 {
		t.Fatalf("active messages = %d, want 3", len(snap.Messages))
	}
	var order []string
	var comp *api.Compaction
	for _, entry := range snap.Transcript {
		if entry.Compaction != nil {
			comp = entry.Compaction
			order = append(order, "<compaction>")
		} else if entry.Message != nil {
			order = append(order, entry.Message.Content[0].Text)
		}
	}
	want := []string{"old q", "old a", "<compaction>", "recent q", "recent a"}
	if strings.Join(order, "|") != strings.Join(want, "|") {
		t.Fatalf("legacy transcript = %v, want %v", order, want)
	}
	if comp == nil || comp.Summary == nil || comp.OldMessages != 2 {
		t.Fatalf("legacy compaction metadata = %+v", comp)
	}
}

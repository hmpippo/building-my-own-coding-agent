package compact

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/hmpippo/building-my-own-coding-agent/internal/api"
)

func mustCount(t *testing.T, messages []api.Message) int {
	t.Helper()
	n, err := countBytes(context.Background(), messages)
	if err != nil {
		t.Fatalf("countBytes: %v", err)
	}
	return n
}

func TestTokenBudgetAtOrBelowBudgetIsNoop(t *testing.T) {
	msgs := []api.Message{
		textMsg(api.RoleUser, "hello"),
		textMsg(api.RoleAssistant, "world"),
	}
	budget := mustCount(t, msgs)
	out, err := (&TokenBudget{MaxTokens: budget}).Compact(context.Background(), msgs)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != len(msgs) || &out[0] != &msgs[0] {
		t.Errorf("at-budget history should be returned unchanged")
	}
}

func TestTokenBudgetNonPositiveDisablesCompaction(t *testing.T) {
	msgs := []api.Message{
		textMsg(api.RoleUser, strings.Repeat("old ", 100)),
		textMsg(api.RoleAssistant, strings.Repeat("reply ", 100)),
		textMsg(api.RoleUser, strings.Repeat("new ", 100)),
	}
	for _, budget := range []int{0, -1} {
		out, err := (&TokenBudget{MaxTokens: budget}).Compact(context.Background(), msgs)
		if err != nil {
			t.Fatal(err)
		}
		if len(out) != len(msgs) {
			t.Errorf("budget=%d: len changed %d → %d", budget, len(msgs), len(out))
		}
	}
}

func TestTokenBudgetDropsOldestTurnsUntilUnderBudget(t *testing.T) {
	long := strings.Repeat("x", 200)
	msgs := []api.Message{
		textMsg(api.RoleUser, long),
		textMsg(api.RoleAssistant, long),
		textMsg(api.RoleUser, "newest question"),
		textMsg(api.RoleAssistant, "newest answer"),
		textMsg(api.RoleUser, "latest question"),
	}
	budget := mustCount(t, msgs[2:])

	out, err := (&TokenBudget{MaxTokens: budget}).Compact(context.Background(), msgs)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 3 {
		t.Fatalf("len(out) = %d, want 3", len(out))
	}
	if out[0].Content[0].Text != "newest question" {
		t.Errorf("oldest kept message = %q, want newest question", out[0].Content[0].Text)
	}
	if got := mustCount(t, out); got > budget {
		t.Errorf("output still over budget: %d > %d", got, budget)
	}
}

func TestTokenBudgetKeepsToolPairTogether(t *testing.T) {
	msgs := []api.Message{
		textMsg(api.RoleUser, strings.Repeat("old question ", 20)),
		textMsg(api.RoleAssistant, strings.Repeat("old answer ", 20)),
		textMsg(api.RoleUser, "run the tool"),
		toolUseMsg("t1", "echo"),
		toolResultMsg("t1", strings.Repeat("tool output ", 20)),
		textMsg(api.RoleAssistant, "done"),
		textMsg(api.RoleUser, "thanks"),
	}
	budget := mustCount(t, msgs[2:])

	out, err := (&TokenBudget{MaxTokens: budget}).Compact(context.Background(), msgs)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 5 {
		t.Fatalf("len(out) = %d, want 5 (the complete tool turn)", len(out))
	}
	if out[0].Content[0].Text != "run the tool" {
		t.Errorf("first kept message = %q, want run the tool", out[0].Content[0].Text)
	}
	for _, m := range out {
		for _, b := range m.Content {
			if b.Type == api.BlockToolResult && !precedingHasToolUse(out, b.ToolUseID) {
				t.Errorf("tool_result %s kept without its tool_use", b.ToolUseID)
			}
		}
	}
}

func TestTokenBudgetNoSafeBoundaryIsNoop(t *testing.T) {
	msgs := []api.Message{
		toolResultMsg("t1", strings.Repeat("x", 200)),
		textMsg(api.RoleAssistant, "done"),
	}
	out, err := (&TokenBudget{MaxTokens: 1}).Compact(context.Background(), msgs)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != len(msgs) || &out[0] != &msgs[0] {
		t.Errorf("no safe boundary should leave history unchanged")
	}
}

func TestTokenBudgetOversizedLatestTurnKeepsSmallestSuffix(t *testing.T) {
	msgs := []api.Message{
		textMsg(api.RoleUser, "old"),
		textMsg(api.RoleAssistant, "old reply"),
		textMsg(api.RoleUser, strings.Repeat("huge ", 100)),
		textMsg(api.RoleAssistant, "reply"),
	}
	out, err := (&TokenBudget{MaxTokens: 1}).Compact(context.Background(), msgs)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 2 {
		t.Fatalf("len(out) = %d, want 2 (newest complete turn)", len(out))
	}
	if out[0].Content[0].Text != msgs[2].Content[0].Text {
		t.Errorf("kept the wrong suffix")
	}
}

func TestTokenBudgetUsesCustomCounter(t *testing.T) {
	calls := 0
	// Every message costs 100, regardless of content length. With 16 candidate
	// boundaries the binary search should need only O(log n) extra counts.
	counter := func(_ context.Context, msgs []api.Message) (int, error) {
		calls++
		return len(msgs) * 100, nil
	}
	msgs := make([]api.Message, 0, 33)
	for i := 0; i < 33; i++ {
		if i%2 == 0 {
			msgs = append(msgs, textMsg(api.RoleUser, "q"))
		} else {
			msgs = append(msgs, textMsg(api.RoleAssistant, "a"))
		}
	}

	strategy := &TokenBudget{MaxTokens: 300, Counter: counter}
	out, err := strategy.Compact(context.Background(), msgs)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 3 {
		t.Fatalf("len(out) = %d, want 3", len(out))
	}
	if calls > 6 {
		t.Errorf("counter called %d times, want O(log n) calls (<= 6)", calls)
	}
}

func TestTokenBudgetCounterErrorIsReturned(t *testing.T) {
	sentinel := errors.New("count_tokens unavailable")
	msgs := []api.Message{textMsg(api.RoleUser, "hello")}
	out, err := (&TokenBudget{
		MaxTokens: 1,
		Counter: func(context.Context, []api.Message) (int, error) {
			return 0, sentinel
		},
	}).Compact(context.Background(), msgs)

	if !errors.Is(err, sentinel) {
		t.Fatalf("err = %v, want wrapped sentinel", err)
	}
	if len(out) != len(msgs) || &out[0] != &msgs[0] {
		t.Errorf("failed count should return original history")
	}
}

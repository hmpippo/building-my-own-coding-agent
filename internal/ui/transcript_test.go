package ui

import (
	"strings"
	"testing"

	"github.com/hmpippo/building-my-own-coding-agent/internal/api"
	"github.com/hmpippo/building-my-own-coding-agent/internal/session"
)

func TestRenderLoadedTranscriptRendersToolCallsAndResults(t *testing.T) {
	msgs := []api.Message{
		{Role: api.RoleUser, Content: []api.Block{{Type: api.BlockText, Text: "run it"}}},
		{Role: api.RoleAssistant, Content: []api.Block{
			{Type: api.BlockToolUse, ToolUseID: "t1", ToolName: "bash", ToolInput: `{"cmd":"ls"}`},
		}},
		{Role: api.RoleUser, Content: []api.Block{
			{Type: api.BlockToolResult, ToolUseID: "t1", ToolResult: "a.go\nb.go", IsError: false},
		}},
		{Role: api.RoleAssistant, Content: []api.Block{{Type: api.BlockText, Text: "done"}}},
	}
	out := renderLoadedTranscript(msgs, nil, 80)
	for _, want := range []string{
		"run it",
		api.FormatToolCall("bash", `{"cmd":"ls"}`),
		api.FormatToolResult("a.go\nb.go", false),
		"done",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("transcript missing %q:\n%s", want, out)
		}
	}
}

func TestFormatUsageLine(t *testing.T) {
	u := api.Usage{InputTokens: 6286, OutputTokens: 79, CacheReadTokens: 3107}
	if got, want := FormatUsageLine(u, 0), "6,286 in · 79 out · cache 3,107 in/0 out · ~$0.0000"; got != want {
		t.Fatalf("FormatUsageLine = %q, want %q", got, want)
	}
	u2 := api.Usage{InputTokens: 10, OutputTokens: 2, CacheCreationTokens: 4, CacheReadTokens: 5}
	if got, want := FormatUsageLine(u2, -1), "10 in · 2 out · cache 5 in/4 out"; got != want {
		t.Fatalf("FormatUsageLine unknown cost = %q, want %q", got, want)
	}
}

func TestRenderLoadedTranscriptShowsTurnUsage(t *testing.T) {
	msgs := []api.Message{
		{Role: api.RoleUser, Content: []api.Block{{Type: api.BlockText, Text: "one"}}},
		{Role: api.RoleAssistant, Content: []api.Block{{Type: api.BlockText, Text: "answer one"}}},
		{Role: api.RoleUser, Content: []api.Block{{Type: api.BlockText, Text: "two"}}},
		{Role: api.RoleAssistant, Content: []api.Block{{Type: api.BlockText, Text: "answer two"}}},
	}
	turns := []session.TurnUsage{
		{Usage: api.Usage{InputTokens: 100, OutputTokens: 10, CacheReadTokens: 20}, CostUSD: 0.01, CostKnown: true},
		{Usage: api.Usage{InputTokens: 200, OutputTokens: 20}, CostUSD: 0.02, CostKnown: true},
	}
	out := renderLoadedTranscript(msgs, turns, 80)
	footers := []string{
		"  100 in · 10 out · cache 20 in/0 out · ~$0.0100",
		"  200 in · 20 out · ~$0.0200",
	}
	for _, want := range footers {
		if !strings.Contains(out, want) {
			t.Fatalf("usage footer missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "usage:") {
		t.Fatalf("footers should not have a usage: prefix:\n%s", out)
	}
	if strings.Index(out, "~$0.0100") > strings.Index(out, "answer two") {
		t.Fatalf("first turn usage should appear before the second turn:\n%s", out)
	}
}

func TestRenderSubmittedPromptAccentsEveryLine(t *testing.T) {
	out := renderSubmittedPrompt("first\nsecond", 80)
	if got := strings.Count(out, "▌ "); got != 2 {
		t.Fatalf("accent bars = %d, want 2:\n%s", got, out)
	}
	if strings.Contains(out, "❯") {
		t.Fatalf("old marker should be gone:\n%s", out)
	}
}

func TestRenderCompactionShowsStatsAndSummary(t *testing.T) {
	summary := api.Message{
		Role:    api.RoleUser,
		Content: []api.Block{{Type: api.BlockText, Text: "[earlier conversation summary]\nwe debugged the spinner\nand fixed the timer"}},
	}
	c := api.Compaction{
		Strategy:    "Summarize",
		OldMessages: 4,
		Summary:     &summary,
		Usage:       api.Usage{InputTokens: 107300, OutputTokens: 1700},
	}
	out := RenderCompaction(c, 80)
	if !strings.Contains(out, "Compaction") ||
		!strings.Contains(out, "107.3K in") ||
		!strings.Contains(out, "1.7K out") {
		t.Fatalf("divider missing label/stats:\n%s", out)
	}
	if strings.Contains(out, "[earlier conversation summary]") {
		t.Fatalf("raw summary prefix should not be shown:\n%s", out)
	}
	for _, want := range []string{"we debugged the spinner", "and fixed the timer"} {
		if !strings.Contains(out, want) {
			t.Fatalf("summary missing %q:\n%s", want, out)
		}
	}
	if got := strings.Count(out, "▌ "); got != 2 {
		t.Fatalf("summary bar count = %d, want 2:\n%s", got, out)
	}
	divider := strings.SplitN(out, "\n", 2)[0]
	idx := strings.Index(divider, "Compaction")
	if idx < 0 {
		t.Fatalf("divider missing label: %q", divider)
	}
	left := strings.Count(divider[:idx], "─")
	right := strings.Count(divider[idx:], "─")
	if left-right > 1 || right-left > 1 {
		t.Fatalf("label not centered: left=%d right=%d\n%s", left, right, divider)
	}
}

func TestRenderCompactionWithoutStatsOmitsDividerStats(t *testing.T) {
	out := RenderCompaction(api.Compaction{Strategy: "TokenBudget", OldMessages: 4}, 80)
	if !strings.Contains(out, "Compaction") {
		t.Fatalf("missing divider:\n%s", out)
	}
	if strings.Contains(out, " in") || strings.Contains(out, " out") {
		t.Fatalf("drop-only compaction should not show token stats:\n%s", out)
	}
}

func TestRenderSnapshotTranscriptOrdersOldMessagesCompactionAndRecent(t *testing.T) {
	oldQ := api.Message{Role: api.RoleUser, Content: []api.Block{{Type: api.BlockText, Text: "old question"}}}
	oldA := api.Message{Role: api.RoleAssistant, Content: []api.Block{{Type: api.BlockText, Text: "old answer"}}}
	recentQ := api.Message{Role: api.RoleUser, Content: []api.Block{{Type: api.BlockText, Text: "recent question"}}}
	recentA := api.Message{Role: api.RoleAssistant, Content: []api.Block{{Type: api.BlockText, Text: "recent answer"}}}
	summary := api.Message{Role: api.RoleUser, Content: []api.Block{{Type: api.BlockText, Text: "[earlier conversation summary]\nshort summary"}}}
	comp := api.Compaction{OldMessages: 2, Summary: &summary, Usage: api.Usage{InputTokens: 107300, OutputTokens: 1700}}
	snap := session.Snapshot{
		Messages: []api.Message{summary, recentQ, recentA},
		Transcript: []session.TranscriptEntry{
			{Message: &oldQ},
			{Message: &oldA},
			{Compaction: &comp},
			{Message: &recentQ},
			{Message: &recentA},
		},
		TurnUsages: []session.TurnUsage{
			{Usage: api.Usage{InputTokens: 100, OutputTokens: 10}, CostUSD: 0.01, CostKnown: true},
			{Usage: api.Usage{InputTokens: 200, OutputTokens: 20}, CostUSD: 0.02, CostKnown: true},
		},
	}
	out := renderSnapshotTranscript(snap, 80)
	ordered := []string{
		"old question",
		"old answer",
		"  100 in · 10 out · ~$0.0100",
		"Compaction",
		"107.3K in",
		"short summary",
		"recent question",
		"recent answer",
		"  200 in · 20 out · ~$0.0200",
	}
	pos := 0
	for _, want := range ordered {
		idx := strings.Index(out[pos:], want)
		if idx < 0 {
			t.Fatalf("missing or out of order %q after offset %d:\n%s", want, pos, out)
		}
		pos += idx + len(want)
	}
	if strings.Count(out, "short summary") != 1 {
		t.Fatalf("summary should appear exactly once:\n%s", out)
	}
	if strings.Count(out, "recent question") != 1 {
		t.Fatalf("recent message should appear exactly once:\n%s", out)
	}
}

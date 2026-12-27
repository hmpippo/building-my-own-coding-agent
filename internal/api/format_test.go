package api

import (
	"strings"
	"testing"
)

func TestFormatToolCallCollapsesAndTruncates(t *testing.T) {
	got := FormatToolCall("bash", "{\n  \"cmd\": \"ls -la\"\n}")
	if got != `  [tool] bash { "cmd": "ls -la" }` {
		t.Fatalf("got %q", got)
	}
	if got := FormatToolCall("noop", ""); got != "  [tool] noop" {
		t.Fatalf("empty input got %q", got)
	}
	long := strings.Repeat("x", ToolSummaryLimit+10)
	got = FormatToolCall("t", long)
	if !strings.HasSuffix(got, "…") {
		t.Fatalf("long input not truncated: %q", got)
	}
	if n := len([]rune(strings.TrimPrefix(got, "  [tool] t "))); n != ToolSummaryLimit+1 {
		t.Fatalf("truncated length = %d, want %d", n, ToolSummaryLimit+1)
	}
}

func TestFormatToolResult(t *testing.T) {
	if got := FormatToolResult("line1\nline2\t x", false); got != "  [result] line1 line2 x" {
		t.Fatalf("got %q", got)
	}
	if got := FormatToolResult("boom", true); got != "  [result: error] boom" {
		t.Fatalf("error got %q", got)
	}
	if got := FormatToolResult("  \n\t", false); got != "  [result] (empty)" {
		t.Fatalf("empty got %q", got)
	}
}

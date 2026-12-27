package api

import "strings"

// ToolSummaryLimit bounds the one-line tool call/result summaries printed to
// scrollback, both live and when replaying a saved session.
const ToolSummaryLimit = 120

// FormatToolCall renders a tool call as the dim one-liner shown in the live
// scrollback and in replayed transcripts. Shared so both paths look identical.
func FormatToolCall(name, rawInput string) string {
	line := "  [tool] " + name
	if summary := oneLine(rawInput, ToolSummaryLimit); summary != "" {
		line += " " + summary
	}
	return line
}

// FormatToolResult renders a tool result as the dim one-liner shown in the
// live scrollback and in replayed transcripts. Full output is kept in the
// message history for the model; scrollback only needs enough to recognise it.
func FormatToolResult(text string, isError bool) string {
	tag := "[result]"
	if isError {
		tag = "[result: error]"
	}
	summary := oneLine(text, ToolSummaryLimit)
	if summary == "" {
		summary = "(empty)"
	}
	return "  " + tag + " " + summary
}

// oneLine collapses whitespace/newlines and clips to limit runes.
func oneLine(s string, limit int) string {
	s = strings.Join(strings.Fields(s), " ")
	runes := []rune(s)
	if limit > 0 && len(runes) > limit {
		return string(runes[:limit]) + "…"
	}
	return s
}

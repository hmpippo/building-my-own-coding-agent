package api

import (
	"fmt"
	"unicode/utf8"
)

// Per-message size limits. Compaction drops whole turns, so a single huge
// tool result (or a pasted prompt) survives until its entire turn is evicted;
// these caps bound any one message before it reaches the model.
//
// Bytes are the unit deliberately: like compact's countBytes proxy this
// overestimates tokens for prose, which is the safe direction.
const (
	// MaxToolResultBytes caps one tool_result block and, via the per-message
	// budget below, everything in a single message. Tools that cap their own
	// output (read_file, web_fetch) must not exceed this.
	MaxToolResultBytes = 32 << 10
	// MaxMessageBytes caps the sum of all content in one message, so several
	// parallel tool calls in one turn can't add up past the budget.
	MaxMessageBytes = 64 << 10
	// maxMessageToolResultFloor keeps a share of the budget for every
	// tool_result block when a message holds many of them.
	maxMessageToolResultFloor = 4 << 10
	// headFraction is the share of a clamped string kept from the front; the
	// rest is kept from the tail because errors and exit lines live there.
	headFraction = 7
	headDenom    = 10
)

// ClampText bounds s to at most max bytes, keeping a head and tail split
// and inserting a marker that tells the model what was dropped and how to
// get the rest. Strings within max are returned unchanged. The result never
// exceeds max, so clamping an already-clamped string is a no-op — callers
// can apply the cap again at request time without further shrinking.
func ClampText(s string, max int) string {
	if max <= 0 || len(s) <= max {
		return s
	}
	head, tail := max*headFraction/headDenom, max-max*headFraction/headDenom
	var marker string
	// The marker's own length depends on the head/tail numbers it reports, so
	// settle those numbers before taking the final slices.
	for i := 0; i < 4; i++ {
		marker = truncationMarker(head, tail, len(s))
		avail := max - len(marker)
		if avail < 2 {
			// Too small to hold a marker: plain cut is the only option.
			cut := max
			for cut > 0 && !utf8.RuneStart(s[cut]) {
				cut--
			}
			return s[:cut]
		}
		nh := avail * headFraction / headDenom
		nt := avail - nh
		// Don't split a UTF-8 rune at either cut.
		for nh > 0 && !utf8.RuneStart(s[nh]) {
			nh--
		}
		start := len(s) - nt
		for nt > 0 && !utf8.RuneStart(s[start]) {
			nt--
			start--
		}
		if nh == head && nt == tail {
			break
		}
		head, tail = nh, nt
	}
	marker = truncationMarker(head, tail, len(s))
	if excess := head + tail + len(marker) - max; excess > 0 && tail > excess {
		tail -= excess
	}
	return s[:head] + marker + s[len(s)-tail:]
}

func truncationMarker(head, tail, total int) string {
	return fmt.Sprintf(
		"\n… [truncated: kept first %d + last %d of %d bytes; middle removed — "+
			"re-run with narrower scope (read_file offset/limit, or pipe through head/tail)] …\n",
		head, tail, total)
}

// ClampMessage returns a bounded copy of m and reports whether anything
// changed. The input is never mutated, and the result is deterministic for a
// given message so repeated turns send identical bytes (prompt caching).
func ClampMessage(m Message) (Message, bool) {
	out := Message{Role: m.Role, Content: append([]Block(nil), m.Content...)}
	changed := false

	// Pass 1: each tool_result block gets the per-result cap.
	var resultIdx []int
	for i := range out.Content {
		b := &out.Content[i]
		switch b.Type {
		case BlockToolResult:
			if len(b.ToolResult) > MaxToolResultBytes {
				b.ToolResult = ClampText(b.ToolResult, MaxToolResultBytes)
				changed = true
			}
			resultIdx = append(resultIdx, i)
		case BlockText:
			if len(b.Text) > MaxMessageBytes {
				b.Text = ClampText(b.Text, MaxMessageBytes)
				changed = true
			}
		}
	}

	// Pass 2: the whole message shares MaxMessageBytes. Only tool_result
	// blocks are shrunk further — text blocks already passed the whole-message
	// cap on their own, and mixing a prompt with tool results doesn't happen.
	if total := messageTextBytes(out.Content); total > MaxMessageBytes && len(resultIdx) > 0 {
		budget := MaxMessageBytes / len(resultIdx)
		if budget < maxMessageToolResultFloor {
			budget = maxMessageToolResultFloor
		}
		for _, i := range resultIdx {
			b := &out.Content[i]
			if len(b.ToolResult) > budget {
				b.ToolResult = ClampText(b.ToolResult, budget)
				changed = true
			}
		}
	}
	return out, changed
}

// ClampMessages clamps every message in a request, copying only messages that
// changed. Used as a request-time guard for histories that never passed
// through the agent loop's capture-time cap (loaded sessions, prompts).
func ClampMessages(msgs []Message) ([]Message, bool) {
	out := make([]Message, len(msgs))
	changed := false
	for i, m := range msgs {
		c, ok := ClampMessage(m)
		out[i] = c
		changed = changed || ok
	}
	return out, changed
}

func messageTextBytes(content []Block) int {
	total := 0
	for _, b := range content {
		switch b.Type {
		case BlockText:
			total += len(b.Text)
		case BlockToolResult:
			total += len(b.ToolResult)
		case BlockToolUse:
			total += len(b.ToolName) + len(b.ToolInput)
		}
	}
	return total
}

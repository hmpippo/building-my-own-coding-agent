package ui

import (
	"fmt"
	"io"

	"github.com/hmpippo/building-my-own-coding-agent/internal/api"
)

// PrintCompaction writes a before/after diff. Used by verbose mode
// when a compaction strategy shortens the history.
func PrintCompaction(out io.Writer, before, after []api.Message) {
	fmt.Fprintln(out, Dimmed("─── compaction ───"))
	fmt.Fprintf(out, "BEFORE (%d messages):\n%s", len(before), api.RenderTranscript(before))
	fmt.Fprintln(out, Dimmed("─── after ───"))
	fmt.Fprintf(out, "AFTER (%d messages):\n%s", len(after), api.RenderTranscript(after))
	fmt.Fprintln(out, Dimmed("──────────────"))
}

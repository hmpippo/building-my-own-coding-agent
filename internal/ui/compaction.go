package ui

import (
	"fmt"
	"io"
	"strings"

	"github.com/charmbracelet/lipgloss"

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

// Compaction scrollback styles: amber label/bar distinguishes the boundary
// from the dim crosshatch tool logs and cyan user-prompt blocks.
var (
	compactionDividerStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("240"))
	compactionLabelStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("220")).Bold(true)
	compactionBarStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("220"))
	compactionTextStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("250"))
)

// RenderCompaction renders a compaction divider (with token stats when the
// strategy called a model) followed by the compacted summary block, if any.
// Shared by live compaction output and resumed-session replay.
func RenderCompaction(c api.Compaction, width int) string {
	if width <= 0 {
		width = 80
	}
	if width < 24 {
		width = 80
	}
	text := "Compaction"
	if c.Usage.InputTokens > 0 || c.Usage.OutputTokens > 0 {
		text += " · " + formatCompactTokens(c.Usage.InputTokens) + " in · " +
			formatCompactTokens(c.Usage.OutputTokens) + " out"
	}
	label := " " + text + " "
	remaining := width - lipgloss.Width(label)
	if remaining < 2 {
		remaining = 2
	}
	left := remaining / 2
	right := remaining - left
	var sb strings.Builder
	sb.WriteString(compactionDividerStyle.Render(strings.Repeat("─", left)))
	sb.WriteString(compactionLabelStyle.Render(label))
	sb.WriteString(compactionDividerStyle.Render(strings.Repeat("─", right)))
	sb.WriteString("\n")
	if body := compactionSummaryText(c.Summary); body != "" {
		sb.WriteString(renderSummaryBlock(body, width))
	}
	return sb.String()
}

func compactionSummaryText(m *api.Message) string {
	if m == nil {
		return ""
	}
	var parts []string
	for _, b := range m.Content {
		if b.Type == api.BlockText && b.Text != "" {
			parts = append(parts, b.Text)
		}
	}
	text := strings.Join(parts, "\n")
	const prefix = "[earlier conversation summary]"
	if strings.HasPrefix(text, prefix) {
		text = strings.TrimPrefix(text, prefix)
		text = strings.TrimPrefix(text, "\n")
	}
	return text
}

func renderSummaryBlock(text string, width int) string {
	textWidth := width - 2 // room for the "▌ " bar
	if textWidth < 10 {
		textWidth = 10
	}
	wrap := lipgloss.NewStyle().Width(textWidth)
	var sb strings.Builder
	for _, raw := range strings.Split(text, "\n") {
		line := raw
		if line != "" {
			line = wrap.Render(line)
		}
		for _, wrapped := range strings.Split(line, "\n") {
			sb.WriteString(compactionBarStyle.Render("▌ "))
			sb.WriteString(compactionTextStyle.Render(wrapped))
			sb.WriteString("\n")
		}
	}
	return sb.String()
}

// formatCompactTokens formats token counts for the narrow divider label
// (107300 -> "107.3K", 1700 -> "1.7K").
func formatCompactTokens(n int) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 1_000:
		return fmt.Sprintf("%.1fK", float64(n)/1_000)
	default:
		return fmt.Sprintf("%d", n)
	}
}

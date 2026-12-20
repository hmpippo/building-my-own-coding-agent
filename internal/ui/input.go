package ui

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	bkey "github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/textarea"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// ── styles ────────────────────────────────────────────────────────────────

var (
	boxStyle = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(lipgloss.Color("36")). // cyan
			Padding(0, 1)
	hintStyle   = lipgloss.NewStyle().Faint(true)
	promptStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("36")).Bold(true)
	confirmMark = lipgloss.NewStyle().Foreground(lipgloss.Color("220")).Bold(true) // yellow
)

// ── shared textarea setup ─────────────────────────────────────────────────

// maxInputRows caps how tall the growing input box gets. Beyond this the
// textarea scrolls internally so the conversation viewport stays usable.
const maxInputRows = 10

// newChatTextarea builds the multi-line input widget shared by the main TUI
// and the one-shot prompt. Enter is reserved for submit by the caller, so
// newline insertion is bound to ctrl-j (what most terminals send for
// ctrl-enter; Bubble Tea v1 can't distinguish a real ctrl-enter from enter)
// plus alt-enter as a reliable fallback. ctrl-p/ctrl-n are stripped from the
// movement keys so history navigation owns them.
func newChatTextarea(width int) textarea.Model {
	ta := textarea.New()
	ta.ShowLineNumbers = false
	ta.CharLimit = 0
	// MaxHeight in bubbles/textarea also caps the total number of lines, not
	// just the visible rows. Lift it; we control visible height via SetHeight.
	ta.MaxHeight = 0
	ta.FocusedStyle.Prompt = promptStyle
	ta.BlurredStyle.Prompt = promptStyle
	// Only the first display line gets the ❯ marker; wrapped/continuation
	// lines stay indented under the text.
	ta.SetPromptFunc(2, func(line int) string {
		if line == 0 {
			return "❯ "
		}
		return "  "
	})
	ta.KeyMap.InsertNewline = bkey.NewBinding(bkey.WithKeys("ctrl+j", "alt+enter", "ctrl+enter"))
	ta.KeyMap.LinePrevious = bkey.NewBinding(bkey.WithKeys("up"))
	ta.KeyMap.LineNext = bkey.NewBinding(bkey.WithKeys("down"))
	ta.SetWidth(max(width-6, 20)) // leave room for borders + padding
	ta.SetHeight(1)
	ta.Focus()
	return ta
}

// contentRows reports how many display rows the textarea needs for its
// current value, accounting for soft wrapping.
func contentRows(ta *textarea.Model) int {
	textWidth := max(ta.Width(), 1)
	rows := 0
	for _, line := range strings.Split(ta.Value(), "\n") {
		w := lipgloss.Width(line)
		// bubbles/textarea keeps a trailing space on every display line, so
		// a line that exactly fills the width wraps onto one more row.
		rows += w/textWidth + 1
	}
	if rows < 1 {
		rows = 1
	}
	return rows
}

// inputRows is contentRows clamped to the visible box cap.
func inputRows(ta *textarea.Model) int {
	return min(contentRows(ta), maxInputRows)
}

// textareaRepositionMsg is a no-op message that runs textarea.Update's
// internal viewport repositioning without changing the content.
type textareaRepositionMsg struct{}

func repositionTextarea(ta *textarea.Model) {
	*ta, _ = ta.Update(textareaRepositionMsg{})
}

// resetTextareaScroll rebuilds the textarea's internal viewport from the top
// while preserving the value and cursor. bubbles/textarea scrolls its
// viewport during Update using the height from before the edit, so growing
// the box (e.g. ctrl-j adding a line) can leave a stale YOffset that hides
// the line above. Rebuilding drops that offset.
func resetTextareaScroll(ta *textarea.Model) {
	row := ta.Line()
	li := ta.LineInfo()
	col := li.StartColumn + li.ColumnOffset
	value := ta.Value()
	focused := ta.Focused()
	if !focused {
		ta.Focus()
	}
	ta.SetValue(value) // Reset()s the viewport to the top, cursor at the end
	for ta.Line() > row {
		*ta, _ = ta.Update(tea.KeyMsg{Type: tea.KeyUp})
	}
	ta.SetCursor(col)
	repositionTextarea(ta)
	if !focused {
		ta.Blur()
	}
}

// fitTextarea matches the textarea's height to its content and keeps the
// internal viewport consistent: a height change resets the scroll offset,
// otherwise a no-op update lets the textarea keep the cursor in view.
func fitTextarea(ta *textarea.Model) {
	rows := inputRows(ta)
	if rows != ta.Height() {
		ta.SetHeight(rows)
		resetTextareaScroll(ta)
		return
	}
	repositionTextarea(ta)
}

// ── main message input ────────────────────────────────────────────────────

type chatInputModel struct {
	ti         textarea.Model
	history    []string
	histIdx    int    // -1 = not navigating; otherwise index from end (0 = most recent)
	bufferText string // text typed before the user started navigating history
	width      int
	submitted  string
	done       bool
}

func newChatInput(width int, history []string) chatInputModel {
	return chatInputModel{
		ti:      newChatTextarea(width),
		history: history,
		histIdx: -1,
		width:   width,
	}
}

func (m chatInputModel) Init() tea.Cmd { return textarea.Blink }

func (m chatInputModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.ti.SetWidth(max(msg.Width-6, 20))
		fitTextarea(&m.ti)
	case tea.KeyMsg:
		switch msg.Type {
		case tea.KeyEnter:
			if msg.Alt {
				// alt-enter is a newline, not submit; fall through to textarea.
				break
			}
			m.submitted = m.ti.Value()
			m.done = true
			return m, tea.Quit
		case tea.KeyCtrlD:
			if m.ti.Value() == "" {
				return m, tea.Quit
			}
		case tea.KeyCtrlC:
			m.ti.SetValue("")
			m.histIdx = -1
			fitTextarea(&m.ti)
			return m, nil
		case tea.KeyCtrlP:
			if len(m.history) == 0 {
				return m, nil
			}
			if m.histIdx == -1 {
				m.bufferText = m.ti.Value()
				m.histIdx = 0
			} else if m.histIdx < len(m.history)-1 {
				m.histIdx++
			}
			m.ti.SetValue(m.history[len(m.history)-1-m.histIdx])
			m.ti.CursorEnd()
			fitTextarea(&m.ti)
			return m, nil
		case tea.KeyCtrlN:
			if m.histIdx == -1 {
				return m, nil
			}
			if m.histIdx == 0 {
				m.histIdx = -1
				m.ti.SetValue(m.bufferText)
			} else {
				m.histIdx--
				m.ti.SetValue(m.history[len(m.history)-1-m.histIdx])
			}
			m.ti.CursorEnd()
			fitTextarea(&m.ti)
			return m, nil
		}
	}
	var cmd tea.Cmd
	m.ti, cmd = m.ti.Update(msg)
	fitTextarea(&m.ti)
	return m, cmd
}

func (m chatInputModel) View() string {
	w := m.width - 2
	if w < 20 {
		w = 20
	}
	box := boxStyle.Width(w).Render(m.ti.View())
	hint := hintStyle.Render("  enter: send · ctrl-j: newline · ctrl-p/n: history · ctrl-d: exit")
	return box + "\n" + hint
}

// ReadChatInput shows the bordered input box and blocks until the user
// submits or hits ctrl-d. Returns (text, ok). ok=false on exit.
func ReadChatInput() (string, bool) {
	w := TermWidth()
	if w == 0 {
		w = 80
	}
	m := newChatInput(w, loadHistory())
	final, err := tea.NewProgram(m).Run()
	if err != nil {
		return "", false
	}
	result := final.(chatInputModel)
	if !result.done {
		return "", false
	}
	if result.submitted != "" {
		appendHistory(result.submitted)
	}
	return result.submitted, true
}

// ── confirm prompt ────────────────────────────────────────────────────────

type confirmModel struct {
	prompt string
	answer bool
}

func (m confirmModel) Init() tea.Cmd { return nil }

func (m confirmModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if key, ok := msg.(tea.KeyMsg); ok {
		switch key.String() {
		case "y", "Y":
			m.answer = true
			return m, tea.Quit
		case "n", "N", "esc", "ctrl-c", "ctrl-d", "enter":
			m.answer = false
			return m, tea.Quit
		}
	}
	return m, nil
}

func (m confirmModel) View() string {
	return confirmMark.Render(" ? ") + m.prompt + hintStyle.Render(" (y/n) ")
}

// Confirm shows a single-line y/n prompt and returns the user's answer.
// Default (Enter, Esc, Ctrl-C) is deny — safer for destructive tools.
func Confirm(prompt string) bool {
	final, err := tea.NewProgram(confirmModel{prompt: prompt}).Run()
	if err != nil {
		return false
	}
	return final.(confirmModel).answer
}

// ── history persistence ───────────────────────────────────────────────────

func historyPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".alexcode_harness_history")
}

// encodeHistoryEntry escapes backslashes and newlines so a multi-line prompt
// can be stored as one line in the newline-delimited history file. Single-line
// entries without backslashes stay identical to the old on-disk format.
func encodeHistoryEntry(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, "\n", `\n`)
	return s
}

func decodeHistoryEntry(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			switch s[i+1] {
			case 'n':
				b.WriteByte('\n')
				i++
				continue
			case '\\':
				b.WriteByte('\\')
				i++
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func loadHistory() []string {
	path := historyPath()
	if path == "" {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var lines []string
	s := bufio.NewScanner(f)
	s.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for s.Scan() {
		if s.Text() != "" {
			lines = append(lines, decodeHistoryEntry(s.Text()))
		}
	}
	return lines
}

func appendHistory(line string) {
	path := historyPath()
	if path == "" {
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintln(f, encodeHistoryEntry(line))
}

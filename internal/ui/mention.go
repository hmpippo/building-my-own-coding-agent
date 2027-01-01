package ui

import (
	"os"
	"strings"

	"github.com/charmbracelet/bubbles/textarea"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/hmpippo/building-my-own-coding-agent/internal/mention"
)

const (
	// mentionPopupMaxRows caps how tall the picker can grow; more
	// candidates are still selectable by scrolling the window.
	mentionPopupMaxRows = 8
	// mentionCandidateLimit is how many filtered entries the picker keeps
	// around. Generous enough that scrolling finds things, small enough
	// that re-filtering on every keystroke is instant.
	mentionCandidateLimit = 50
)

var (
	mentionSelectedStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("36")).Bold(true)
	mentionItemStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("245"))
)

// inputCursorOffset returns the textarea cursor's rune offset into Value().
func inputCursorOffset(ta textarea.Model) int {
	lines := strings.Split(ta.Value(), "\n")
	row := ta.Line()
	if row < 0 {
		row = 0
	}
	if row >= len(lines) {
		row = len(lines) - 1
	}
	off := 0
	for i := 0; i < row; i++ {
		off += len([]rune(lines[i])) + 1
	}
	li := ta.LineInfo()
	col := li.StartColumn + li.ColumnOffset
	lineLen := len([]rune(lines[row]))
	if col < 0 {
		col = 0
	}
	if col > lineLen {
		col = lineLen
	}
	return off + col
}

// setInputValueAndCursor replaces the input value and puts the cursor at
// the given rune offset. The textarea has no exported row setter, so we
// walk up from the end (where SetValue leaves the cursor) to the target row.
func setInputValueAndCursor(ta *textarea.Model, text string, cursor int) {
	ta.SetValue(text)
	runes := []rune(text)
	if cursor < 0 {
		cursor = 0
	}
	if cursor > len(runes) {
		cursor = len(runes)
	}
	row, col := 0, 0
	for i := 0; i < cursor; i++ {
		if runes[i] == '\n' {
			row++
			col = 0
		} else {
			col++
		}
	}
	for guard := 0; ta.Line() > row && guard < 100000; guard++ {
		ta.CursorUp()
	}
	ta.SetCursor(col)
}

// expandMentions replaces @path tokens with a marker block for the model.
// The raw text (with @paths intact) stays in scrollback and history.
func expandMentions(text string) string {
	refs := mention.Parse(text)
	if len(refs) == 0 {
		return text
	}
	base, _ := os.Getwd()
	return mention.Expand(text, refs, base)
}

// rewritePastedImages turns a drag-and-drop paste of image path(s) into the
// same @path markers the picker inserts. Non-image pastes pass through
// unchanged.
func rewritePastedImages(pasted string) string {
	base, _ := os.Getwd()
	if out, ok := mention.NormalizePastedImagePaths(pasted, base); ok {
		return out
	}
	return pasted
}

func (m *harness) closeMention() {
	m.mentionOpen = false
	m.mentionStart = 0
	m.mentionQuery = ""
	m.mentionEntries = nil
	m.mentionIdx = 0
}

// mentionIndexFor returns the cached index for the current working dir,
// rebuilding if the process chdir'd. Hidden entries get their own index so
// typing a leading '.' can still browse dotfiles without polluting the
// normal listing.
func (m *harness) mentionIndexFor(query string) *mention.Index {
	root, err := os.Getwd()
	if err != nil {
		root = ""
	}
	if root != m.mentionRoot {
		m.mentionRoot = root
		m.mentionIndex = nil
		m.mentionHidden = nil
	}
	wantHidden := strings.HasPrefix(query, ".") || strings.Contains(query, "/.")
	if wantHidden {
		if m.mentionHidden == nil {
			m.mentionHidden = mention.Build(root, true)
		}
		return m.mentionHidden
	}
	if m.mentionIndex == nil {
		m.mentionIndex = mention.Build(root, false)
	}
	return m.mentionIndex
}

// refreshMention recomputes the picker from the current input value and
// cursor. It only filters the in-memory index — no disk walk per keystroke.
func (m *harness) refreshMention() {
	if m.state != stateIdle {
		m.closeMention()
		return
	}
	start, query, ok := mention.TokenAt(m.input.Value(), inputCursorOffset(m.input))
	if !ok {
		m.closeMention()
		return
	}
	if !m.mentionOpen || m.mentionStart != start || m.mentionQuery != query {
		m.mentionIdx = 0
	}
	idx := m.mentionIndexFor(query)
	entries := idx.Candidates(query, mentionCandidateLimit)
	if m.slashOpen {
		m.closeSlash()
	}
	m.mentionOpen = true
	m.mentionStart = start
	m.mentionQuery = query
	m.mentionEntries = entries
	if m.mentionIdx >= len(entries) {
		m.mentionIdx = max(len(entries)-1, 0)
	}
	if m.mentionIdx < 0 {
		m.mentionIdx = 0
	}
}

// updateMentionKey handles keys while the picker is open. handled=false
// means the key should fall through to the normal input path (e.g. enter
// with no matches submits what the user typed).
func (m harness) updateMentionKey(msg tea.KeyMsg) (harness, tea.Cmd, bool) {
	switch msg.Type {
	case tea.KeyUp:
		if len(m.mentionEntries) > 0 {
			m.mentionIdx--
			if m.mentionIdx < 0 {
				m.mentionIdx = len(m.mentionEntries) - 1
			}
		}
		return m, nil, true

	case tea.KeyDown:
		if len(m.mentionEntries) > 0 {
			m.mentionIdx++
			if m.mentionIdx >= len(m.mentionEntries) {
				m.mentionIdx = 0
			}
		}
		return m, nil, true

	case tea.KeyTab, tea.KeyEnter:
		if len(m.mentionEntries) == 0 {
			if msg.Type == tea.KeyTab {
				m.closeMention()
				return m, nil, true
			}
			return m, nil, false
		}
		entry := m.mentionEntries[m.mentionIdx]
		m.acceptMention(entry)
		if !entry.IsDir {
			m.closeMention()
		}
		return m, nil, true

	case tea.KeyEsc:
		m.closeMention()
		return m, nil, true
	}
	return m, nil, false
}

// acceptMention replaces the @token under the cursor with the selected
// path. Files insert "@path " and close the picker; directories insert
// "@path/" and keep it open so the user can drill in.
func (m *harness) acceptMention(e mention.Entry) {
	runes := []rune(m.input.Value())
	start := m.mentionStart
	if start < 0 || start > len(runes) {
		return
	}
	end := inputCursorOffset(m.input)
	if end < start+1 {
		end = start + 1
	}
	if end > len(runes) {
		end = len(runes)
	}
	refPath := e.Path
	if e.IsDir {
		refPath += "/"
	}
	token := mention.FormatRef(refPath)
	if !e.IsDir {
		token += " "
	}
	insert := []rune(token)
	next := make([]rune, 0, len(runes)-(end-start)+len(insert))
	next = append(next, runes[:start]...)
	next = append(next, insert...)
	next = append(next, runes[end:]...)
	setInputValueAndCursor(&m.input, string(next), start+len(insert))
	if e.IsDir {
		m.refreshMention()
	}
}

// mentionPopupHeight is the number of terminal rows the picker occupies,
// including its border. Zero when closed.
func (m harness) mentionPopupHeight() int {
	if !m.mentionOpen {
		return 0
	}
	rows := len(m.mentionEntries)
	if rows == 0 {
		rows = 1
	}
	if rows > mentionPopupMaxRows {
		rows = mentionPopupMaxRows
	}
	return rows + 2
}

func (m harness) mentionPopup() string {
	w := m.width - 2
	if w < 20 {
		w = 20
	}
	maxLabel := w - 8
	rows := make([]string, 0, mentionPopupMaxRows)
	if len(m.mentionEntries) == 0 {
		rows = append(rows, Dimmed("  no matches"))
	} else {
		start := 0
		if m.mentionIdx >= mentionPopupMaxRows {
			start = m.mentionIdx - mentionPopupMaxRows + 1
		}
		if start > len(m.mentionEntries)-mentionPopupMaxRows {
			start = len(m.mentionEntries) - mentionPopupMaxRows
		}
		if start < 0 {
			start = 0
		}
		end := min(start+mentionPopupMaxRows, len(m.mentionEntries))
		for i := start; i < end; i++ {
			e := m.mentionEntries[i]
			label := e.Path
			if e.IsDir {
				label += "/"
			}
			if maxLabel > 0 {
				label = truncateRunes(label, maxLabel)
			}
			if i == m.mentionIdx {
				rows = append(rows, mentionSelectedStyle.Render("› "+label))
			} else {
				rows = append(rows, mentionItemStyle.Render("  "+label))
			}
		}
	}
	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("240")).
		Padding(0, 1).
		Width(w).
		Render(strings.Join(rows, "\n"))
}

package ui

import (
	"sort"
	"strings"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

const slashPopupMaxRows = 8

// SlashCommand is one candidate shown by the slash-command mention picker.
type SlashCommand struct {
	Name        string
	Usage       string
	Description string
}

// SlashHooks supplies slash-command completion candidates. Commands are
// re-read on every refresh so a caller can return a fresh list without the
// UI needing to know how they are registered.
type SlashHooks struct {
	Commands func() []SlashCommand
}

func (m *harness) closeSlash() {
	m.slashOpen = false
	m.slashQuery = ""
	m.slashMatches = nil
	m.slashIdx = 0
}

// slashQueryAt returns the text typed after a leading "/" up to cursor, if
// the cursor is still inside that first token. Slash commands are only
// recognised at the start of an input line (runCommand checks the prefix),
// so anywhere else yields no popup.
func slashQueryAt(value string, cursor int) (string, bool) {
	runes := []rune(value)
	if cursor < 1 || cursor > len(runes) {
		return "", false
	}
	if runes[0] != '/' {
		return "", false
	}
	for _, r := range runes[1:cursor] {
		if unicode.IsSpace(r) {
			return "", false
		}
	}
	return string(runes[1:cursor]), true
}

// filterSlashCommands ranks exact matches first, then prefix, then substring.
// Loose subsequence matching is deliberately avoided: Enter completes the
// highlighted row, so a typo should yield no suggestion rather than quietly
// selecting an unrelated command.
func filterSlashCommands(all []SlashCommand, query string) []SlashCommand {
	q := strings.ToLower(query)
	type scored struct {
		cmd  SlashCommand
		rank int
	}
	matches := make([]scored, 0, len(all))
	for _, c := range all {
		name := strings.ToLower(c.Name)
		rank := -1
		switch {
		case q == "", name == q:
			rank = 0
		case strings.HasPrefix(name, q):
			rank = 1
		case strings.Contains(name, q):
			rank = 2
		}
		if rank >= 0 {
			matches = append(matches, scored{cmd: c, rank: rank})
		}
	}
	sort.SliceStable(matches, func(i, j int) bool {
		if matches[i].rank != matches[j].rank {
			return matches[i].rank < matches[j].rank
		}
		return matches[i].cmd.Name < matches[j].cmd.Name
	})
	out := make([]SlashCommand, len(matches))
	for i, m := range matches {
		out[i] = m.cmd
	}
	return out
}

// refreshSlash recomputes the completion popup from the input value, cursor,
// and current command catalog. It is called after every textarea edit so the
// popup tracks typing and closes once the cursor leaves the command token.
func (m *harness) refreshSlash() {
	if m.state != stateIdle || m.slashHooks.Commands == nil {
		m.closeSlash()
		return
	}
	query, ok := slashQueryAt(m.input.Value(), inputCursorOffset(m.input))
	if !ok {
		m.closeSlash()
		return
	}
	if !m.slashOpen || m.slashQuery != query {
		m.slashIdx = 0
	}
	matches := filterSlashCommands(m.slashHooks.Commands(), query)
	if m.mentionOpen {
		m.closeMention()
	}
	m.slashOpen = true
	m.slashQuery = query
	m.slashMatches = matches
	if m.slashIdx >= len(matches) {
		m.slashIdx = max(len(matches)-1, 0)
	}
	if m.slashIdx < 0 {
		m.slashIdx = 0
	}
}

// updateSlashKey handles keys while the completion popup is open. It mirrors
// the mention picker: arrows select, Enter/Tab complete the highlighted
// command into the input (with a trailing space so args can follow), Esc
// dismisses. Completion never executes the command; a second Enter submits
// through the normal input path.
func (m harness) updateSlashKey(msg tea.KeyMsg) (harness, tea.Cmd, bool) {
	switch msg.Type {
	case tea.KeyUp:
		if len(m.slashMatches) > 0 {
			m.slashIdx--
			if m.slashIdx < 0 {
				m.slashIdx = len(m.slashMatches) - 1
			}
		}
		return m, nil, true

	case tea.KeyDown:
		if len(m.slashMatches) > 0 {
			m.slashIdx++
			if m.slashIdx >= len(m.slashMatches) {
				m.slashIdx = 0
			}
		}
		return m, nil, true

	case tea.KeyTab, tea.KeyEnter:
		if msg.Type == tea.KeyEnter && msg.Alt {
			// alt-enter inserts a newline; let the textarea handle it.
			return m, nil, false
		}
		if len(m.slashMatches) == 0 {
			if msg.Type == tea.KeyTab {
				m.closeSlash()
				return m, nil, true
			}
			return m, nil, false
		}
		m.acceptSlash(m.slashMatches[m.slashIdx])
		return m, nil, true

	case tea.KeyEsc:
		m.closeSlash()
		return m, nil, true
	}
	return m, nil, false
}

// acceptSlash replaces the leading "/query" token with "/name " and puts the
// cursor after the space so the user can type optional arguments or press
// Enter again to run the command.
func (m *harness) acceptSlash(c SlashCommand) {
	runes := []rune(m.input.Value())
	end := inputCursorOffset(m.input)
	if end < 1 {
		end = 1
	}
	if end > len(runes) {
		end = len(runes)
	}
	insert := []rune("/" + c.Name + " ")
	next := make([]rune, 0, len(runes)-end+len(insert))
	next = append(next, insert...)
	next = append(next, runes[end:]...)
	setInputValueAndCursor(&m.input, string(next), len(insert))
	m.closeSlash()
	// The inserted trailing space ends any @ token, but preserve/recompute
	// mention state for callers that accepted mid-edit.
	m.refreshMention()
}

// slashPopupHeight is the number of terminal rows the completion popup
// occupies, including its border. Zero when closed.
func (m harness) slashPopupHeight() int {
	if !m.slashOpen {
		return 0
	}
	rows := len(m.slashMatches)
	if rows == 0 {
		rows = 1
	}
	if rows > slashPopupMaxRows {
		rows = slashPopupMaxRows
	}
	return rows + 2
}

func (m harness) slashPopup() string {
	w := m.width - 2
	if w < 20 {
		w = 20
	}
	maxLabel := w - 6
	if maxLabel < 1 {
		maxLabel = 1
	}

	rows := make([]string, 0, slashPopupMaxRows)
	if len(m.slashMatches) == 0 {
		rows = append(rows, Dimmed("  no matches"))
	} else {
		nameCol := 0
		for _, c := range m.slashMatches {
			nameCol = max(nameCol, len([]rune("/"+c.Name)))
		}
		start := 0
		if m.slashIdx >= slashPopupMaxRows {
			start = m.slashIdx - slashPopupMaxRows + 1
		}
		if start > len(m.slashMatches)-slashPopupMaxRows {
			start = len(m.slashMatches) - slashPopupMaxRows
		}
		if start < 0 {
			start = 0
		}
		end := min(start+slashPopupMaxRows, len(m.slashMatches))
		for i := start; i < end; i++ {
			c := m.slashMatches[i]
			name := "/" + c.Name
			line := name
			if c.Description != "" {
				pad := nameCol - len([]rune(name))
				if pad < 1 {
					pad = 1
				}
				line = name + strings.Repeat(" ", pad+1) + c.Description
			}
			if maxLabel > 0 {
				line = truncateRunes(line, maxLabel)
			}
			if i == m.slashIdx {
				rows = append(rows, mentionSelectedStyle.Render("› "+line))
			} else {
				rows = append(rows, mentionItemStyle.Render("  "+line))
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

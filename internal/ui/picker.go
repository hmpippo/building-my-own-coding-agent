package ui

import (
	"errors"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// PickerItem is one selectable row in the /provider, /model and /connect
// picker modals. Value is what the hook receives when the row is chosen; Label
// is what the user sees (falling back to Value when empty). Note is an
// optional dim annotation such as "loaded", "configured", or "no API key —
// /connect".
type PickerItem struct {
	Value   string
	Label   string
	Note    string
	Current bool
}

// PickerHooks connects the /provider and /model pickers to main's provider
// registry. Every callback is optional; a nil Providers or Models disables
// the corresponding picker.
type PickerHooks struct {
	Providers      func() []PickerItem
	SelectProvider func(name string) error
	// Models lists the models for the active provider. note is rendered as a
	// dim footer under the modal (e.g. why a built-in list was used).
	Models      func() (items []PickerItem, note string, err error)
	SelectModel func(id string) error
	// KeyWarning returns a short status-line warning when the active
	// provider has no saved API key (empty when fine).
	KeyWarning func() string
	// ConnectProviders lists key-requiring providers for the /connect picker.
	// SaveKey persists the entered key and makes it take effect immediately
	// when it belongs to the active provider.
	ConnectProviders func() []PickerItem
	SaveKey          func(provider, key string) error
}

// ConnectOpenMsg asks the TUI to open the /connect flow. With Provider empty
// it starts at the provider picker; otherwise it jumps straight to the masked
// key prompt for that provider.
type ConnectOpenMsg struct {
	Provider string
}

// ProviderPickerOpenMsg asks the TUI to open the /provider picker modal.
// Sent by the no-arg /provider command.
type ProviderPickerOpenMsg struct{}

// ModelPickerOpenMsg asks the TUI to open the /model picker modal. Sent by
// the no-arg /model command.
type ModelPickerOpenMsg struct{}

type pickerMode int

const (
	pickerProviders pickerMode = iota
	pickerModels
	pickerConnect
	pickerConnectKey
)

// pickerModelsMsg carries the result of PickerHooks.Models back into Update.
type pickerModelsMsg struct {
	items []PickerItem
	note  string
	err   error
}

// pickerSwitchMsg carries the result of selecting a provider — the switch
// itself plus the model list for the newly active provider — back into
// Update, so the provider picker can chain into the model picker.
type pickerSwitchMsg struct {
	provider string
	models   []PickerItem
	note     string
	listErr  error
	err      error
}

// pickerSelectMsg carries the result of PickerHooks.SelectModel into Update.
type pickerSelectMsg struct {
	value string
	err   error
}

// connectSaveMsg carries the result of PickerHooks.SaveKey into Update.
type connectSaveMsg struct {
	provider string
	err      error
}

func (m harness) openProviderPicker() (tea.Model, tea.Cmd) {
	if m.pickerOpen || m.pickerHooks.Providers == nil {
		return m, nil
	}
	m.pickerOpen = true
	m.pickerMode = pickerProviders
	m.pickerItems = m.pickerHooks.Providers()
	m.pickerFilter = ""
	m.pickerNote = ""
	m.pickerErr = nil
	m.pickerBusy = false
	m.pickerSel = currentPickerIndex(m.pickerItems)
	m.layout()
	return m, nil
}

func (m harness) openConnectPicker(provider string) (tea.Model, tea.Cmd) {
	if m.pickerOpen || m.pickerHooks.ConnectProviders == nil {
		return m, nil
	}
	items := m.pickerHooks.ConnectProviders()
	m.pickerOpen = true
	m.pickerMode = pickerConnect
	m.pickerItems = items
	m.pickerFilter = ""
	m.pickerNote = ""
	m.pickerErr = nil
	m.pickerBusy = false
	m.pickerSel = currentPickerIndex(items)
	if provider != "" {
		idx := -1
		for i, it := range items {
			if it.Value == provider {
				idx = i
				break
			}
		}
		if idx < 0 {
			m.pickerErr = errors.New("no such key-requiring provider: " + provider)
			m.layout()
			return m, nil
		}
		m.pickerSel = idx
		return m.startConnectKeyEntry(provider)
	}
	m.layout()
	return m, nil
}

// startConnectKeyEntry swaps the connect modal into its masked input step.
// The textinput uses password echo and lives only in picker state, so the key
// never reaches the main input box, its history, or the scrollback.
func (m harness) startConnectKeyEntry(provider string) (tea.Model, tea.Cmd) {
	m.pickerMode = pickerConnectKey
	m.pickerConnectFor = provider
	m.pickerErr = nil
	m.pickerNote = ""
	m.pickerBusy = false

	ti := textinput.New()
	ti.Prompt = ""
	ti.Placeholder = "paste or type API key"
	ti.EchoMode = textinput.EchoPassword
	ti.EchoCharacter = '•'
	ti.CharLimit = 512
	m.keyInput = ti
	cmd := m.keyInput.Focus()
	m.layout()
	return m, cmd
}

func (m harness) handleConnectSave(msg connectSaveMsg) (tea.Model, tea.Cmd) {
	if !m.pickerOpen || m.pickerMode != pickerConnectKey {
		// Dismissed while the save was in flight; still ack the outcome.
		if msg.err != nil {
			m.appendPickerAck("  ↳ connect: " + msg.err.Error())
		} else {
			m.appendPickerAck("saved API key for " + Cyan(msg.provider))
		}
		return m, nil
	}
	m.pickerBusy = false
	if msg.err != nil {
		m.pickerErr = msg.err
		return m, nil
	}
	provider := msg.provider
	m.closePicker()
	m.appendPickerAck("saved API key for " + Cyan(provider))
	return m, nil
}

func (m harness) openModelPicker() (tea.Model, tea.Cmd) {
	if m.pickerOpen || m.pickerHooks.Models == nil {
		return m, nil
	}
	m.pickerOpen = true
	m.pickerMode = pickerModels
	m.pickerItems = nil
	m.pickerFilter = ""
	m.pickerNote = ""
	m.pickerErr = nil
	m.pickerBusy = true
	m.pickerSel = 0
	m.layout()
	return m, m.fetchPickerModelsCmd()
}

func (m harness) fetchPickerModelsCmd() tea.Cmd {
	hooks := m.pickerHooks
	return func() tea.Msg {
		items, note, err := hooks.Models()
		return pickerModelsMsg{items: items, note: note, err: err}
	}
}

func (m harness) handlePickerModels(msg pickerModelsMsg) (tea.Model, tea.Cmd) {
	if !m.pickerOpen || m.pickerMode != pickerModels {
		return m, nil
	}
	m.pickerBusy = false
	m.pickerItems = msg.items
	m.pickerNote = msg.note
	m.pickerErr = msg.err
	m.pickerSel = currentPickerIndex(msg.items)
	m.layout()
	return m, nil
}

func (m harness) handlePickerSwitch(msg pickerSwitchMsg) (tea.Model, tea.Cmd) {
	if !m.pickerOpen || m.pickerMode != pickerProviders {
		// The modal was dismissed while the switch was in flight. Still
		// record the outcome so the swap doesn't happen silently.
		if msg.err != nil {
			m.appendPickerAck("  ↳ provider: " + msg.err.Error())
		} else {
			m.appendPickerAck("provider: " + Cyan(msg.provider))
		}
		return m, nil
	}
	if msg.err != nil {
		m.pickerBusy = false
		m.pickerErr = msg.err
		return m, nil
	}
	m.appendPickerAck("provider: " + Cyan(msg.provider))
	m.pickerMode = pickerModels
	m.pickerItems = msg.models
	m.pickerNote = msg.note
	m.pickerErr = msg.listErr
	m.pickerBusy = false
	m.pickerFilter = ""
	m.pickerSel = currentPickerIndex(msg.models)
	m.layout()
	return m, nil
}

func (m harness) handlePickerSelect(msg pickerSelectMsg) (tea.Model, tea.Cmd) {
	if !m.pickerOpen {
		// Dismissed while the selection was in flight; still ack the outcome
		// so a model change doesn't happen silently.
		if msg.err != nil {
			m.appendPickerAck("  ↳ model: " + msg.err.Error())
		} else {
			m.appendPickerAck("model: " + Cyan(msg.value))
		}
		return m, nil
	}
	if m.pickerMode != pickerModels {
		return m, nil
	}
	m.pickerBusy = false
	if msg.err != nil {
		m.pickerErr = msg.err
		return m, nil
	}
	m.closePicker()
	m.appendPickerAck("model: " + Cyan(msg.value))
	return m, nil
}

// updatePicker handles keys while the provider/model picker modal is open.
// Provider mode is a plain list (↑/↓, j/k, g/G, home/end, enter, esc). Model
// mode is type-to-filter: printable keys narrow the list, ↑/↓ and ctrl+p/n
// move, ctrl+u clears the filter, enter selects, esc cancels.
func (m harness) updatePicker(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if msg.String() == "esc" || msg.String() == "ctrl+c" {
		m.closePicker()
		return m, nil
	}
	if m.pickerBusy {
		return m, nil
	}
	if m.pickerMode == pickerConnectKey {
		switch msg.String() {
		case "enter":
			key := strings.TrimSpace(m.keyInput.Value())
			if key == "" {
				m.pickerErr = errors.New("API key cannot be empty")
				return m, nil
			}
			if m.pickerHooks.SaveKey == nil {
				m.pickerErr = errors.New("credential saving is not wired up")
				return m, nil
			}
			provider := m.pickerConnectFor
			save := m.pickerHooks.SaveKey
			m.pickerBusy = true
			m.pickerErr = nil
			return m, func() tea.Msg {
				return connectSaveMsg{provider: provider, err: save(provider, key)}
			}
		}
		var cmd tea.Cmd
		m.keyInput, cmd = m.keyInput.Update(msg)
		return m, cmd
	}
	if m.pickerMode == pickerModels {
		switch msg.String() {
		case "up", "ctrl+p":
			m.pickerMove(-1)
			return m, nil
		case "down", "ctrl+n":
			m.pickerMove(+1)
			return m, nil
		case "enter":
			return m.choosePickerItem()
		case "backspace":
			if r := []rune(m.pickerFilter); len(r) > 0 {
				m.pickerFilter = string(r[:len(r)-1])
				m.pickerSel = 0
			}
			return m, nil
		case "ctrl+u":
			m.pickerFilter = ""
			m.pickerSel = 0
			return m, nil
		}
		if msg.Type == tea.KeyRunes && !msg.Alt {
			m.pickerFilter += string(msg.Runes)
			m.pickerSel = 0
		}
		return m, nil
	}
	switch msg.String() {
	case "up", "k":
		m.pickerMove(-1)
	case "down", "j":
		m.pickerMove(+1)
	case "home", "g":
		m.pickerSel = 0
	case "end", "G":
		if n := len(m.pickerFiltered()); n > 0 {
			m.pickerSel = n - 1
		}
	case "enter":
		return m.choosePickerItem()
	}
	return m, nil
}

func (m harness) choosePickerItem() (tea.Model, tea.Cmd) {
	items := m.pickerFiltered()
	if m.pickerSel < 0 || m.pickerSel >= len(items) {
		return m, nil
	}
	chosen := items[m.pickerSel]
	hooks := m.pickerHooks
	if m.pickerMode == pickerConnect {
		if hooks.SaveKey == nil {
			m.pickerErr = errors.New("credential saving is not wired up")
			return m, nil
		}
		return m.startConnectKeyEntry(chosen.Value)
	}
	if m.pickerMode == pickerProviders {
		if hooks.SelectProvider == nil {
			m.pickerErr = errors.New("provider switching is not wired up")
			return m, nil
		}
		m.pickerBusy = true
		m.pickerErr = nil
		return m, func() tea.Msg {
			if err := hooks.SelectProvider(chosen.Value); err != nil {
				return pickerSwitchMsg{err: err}
			}
			if hooks.Models == nil {
				return pickerSwitchMsg{provider: chosen.Value}
			}
			models, note, lerr := hooks.Models()
			return pickerSwitchMsg{
				provider: chosen.Value,
				models:   models,
				note:     note,
				listErr:  lerr,
			}
		}
	}
	if hooks.SelectModel == nil {
		m.pickerErr = errors.New("model selection is not wired up")
		return m, nil
	}
	m.pickerBusy = true
	m.pickerErr = nil
	return m, func() tea.Msg {
		return pickerSelectMsg{value: chosen.Value, err: hooks.SelectModel(chosen.Value)}
	}
}

func (m *harness) pickerMove(delta int) {
	n := len(m.pickerFiltered())
	if n == 0 {
		m.pickerSel = 0
		return
	}
	m.pickerSel += delta
	if m.pickerSel < 0 {
		m.pickerSel = 0
	}
	if m.pickerSel >= n {
		m.pickerSel = n - 1
	}
}

func (m harness) pickerFiltered() []PickerItem {
	if m.pickerMode != pickerModels {
		return m.pickerItems
	}
	q := strings.ToLower(strings.TrimSpace(m.pickerFilter))
	if q == "" {
		return m.pickerItems
	}
	out := make([]PickerItem, 0, len(m.pickerItems))
	for _, it := range m.pickerItems {
		label := it.Label
		if label == "" {
			label = it.Value
		}
		if strings.Contains(strings.ToLower(label), q) ||
			strings.Contains(strings.ToLower(it.Value), q) {
			out = append(out, it)
		}
	}
	return out
}

func (m *harness) closePicker() {
	m.pickerOpen = false
	m.pickerItems = nil
	m.pickerFilter = ""
	m.pickerNote = ""
	m.pickerErr = nil
	m.pickerBusy = false
	m.pickerSel = 0
	// Drop the entered key from memory as soon as the modal closes.
	m.keyInput = textinput.Model{}
	m.pickerConnectFor = ""
	m.layout()
}

func (m *harness) appendPickerAck(text string) {
	m.output.WriteString(text + "\n")
	m.setConversationContent()
	if m.followBottom {
		m.viewport.GotoBottom()
	}
}

func currentPickerIndex(items []PickerItem) int {
	for i, it := range items {
		if it.Current {
			return i
		}
	}
	return 0
}

// viewPickerModal renders the /provider and /model picker: the same centered
// modal chrome as /sessions, with a filter line in model mode and an
// optional error/note footer below the hint.
func (m harness) viewPickerModal() string {
	modalW, modalH := m.modalSize()

	titleStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("36")).Bold(true)
	sep := lipgloss.NewStyle().Foreground(lipgloss.Color("240")).
		Render(strings.Repeat("─", max(modalW-4, 1)))

	title := " provider"
	hintText := "  ↑/↓ or j/k: select · enter: switch & choose model · esc: cancel"
	bodyRows := max(modalH-4, 1)
	var body strings.Builder
	if m.pickerMode == pickerModels {
		title = " model"
		hintText = "  type: filter · ↑/↓ or ctrl+p/n: select · enter: use · ctrl+u: clear · esc: cancel"
		bodyRows = max(bodyRows-1, 1)
		body.WriteString(Dimmed(" filter: ") + m.pickerFilter + "\n")
	}
	if m.pickerMode == pickerConnect {
		title = " connect"
		hintText = "  ↑/↓ or j/k: select · enter: enter API key · esc: cancel"
	}
	if m.pickerMode == pickerConnectKey {
		title = " " + m.pickerConnectFor + " api key"
		hintText = "  enter: save · esc: cancel"
		bodyRows = max(bodyRows-2, 1)
		body.WriteString(Dimmed(" enter your API key (input is masked):") + "\n")
		body.WriteString(m.keyInput.View() + "\n")
	} else {
		items := m.pickerFiltered()
		switch {
		case m.pickerBusy && len(items) == 0:
			body.WriteString(Dimmed(" loading models…"))
		case m.pickerErr != nil && len(items) == 0:
			body.WriteString(lipgloss.NewStyle().Foreground(lipgloss.Color("203")).
				Render(" " + m.pickerErr.Error()))
		case len(items) == 0:
			if m.pickerMode == pickerModels && m.pickerFilter != "" {
				body.WriteString(Dimmed(" no matches — esc to cancel"))
			} else {
				body.WriteString(Dimmed(" nothing to choose from"))
			}
		default:
			start := 0
			if m.pickerSel >= bodyRows {
				start = m.pickerSel - bodyRows + 1
			}
			for i := start; i < len(items) && i < start+bodyRows; i++ {
				row := formatPickerRow(items[i], modalW-6)
				if i == m.pickerSel {
					row = selectedLineStyle.Render(row)
				}
				body.WriteString(row)
				body.WriteString("\n")
			}
		}
	}

	inner := titleStyle.Render(title) + "\n" + sep + "\n" + body.String()
	modal := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("36")).
		Padding(0, 1).
		Width(modalW).
		Height(modalH).
		Render(inner)

	if m.pickerBusy && m.pickerMode == pickerProviders {
		hintText = "  switching provider…"
	} else if m.pickerBusy && m.pickerMode == pickerConnectKey {
		hintText = "  saving key…"
	} else if m.pickerBusy {
		hintText = "  saving…"
	}
	lines := []string{
		lipgloss.PlaceHorizontal(m.width, lipgloss.Center, modal),
		lipgloss.PlaceHorizontal(m.width, lipgloss.Center, Dimmed(hintText)),
	}
	if m.pickerErr != nil {
		lines = append(lines, lipgloss.PlaceHorizontal(m.width, lipgloss.Center,
			lipgloss.NewStyle().Foreground(lipgloss.Color("203")).Render("  "+m.pickerErr.Error())))
	}
	if m.pickerNote != "" {
		lines = append(lines, lipgloss.PlaceHorizontal(m.width, lipgloss.Center,
			Dimmed("  "+m.pickerNote)))
	}
	content := strings.Join(lines, "\n")

	pad := (m.height - lipgloss.Height(content)) / 2
	if pad < 0 {
		pad = 0
	}
	return strings.Repeat("\n", pad) + content
}

func formatPickerRow(it PickerItem, contentW int) string {
	marker := "  "
	if it.Current {
		marker = "● "
	}
	label := it.Label
	if label == "" {
		label = it.Value
	}
	suffix := ""
	if it.Note != "" {
		suffix = "  " + Dimmed(it.Note)
	}
	avail := contentW - lipgloss.Width(marker) - lipgloss.Width(suffix)
	if avail < 8 {
		suffix = ""
		avail = contentW - lipgloss.Width(marker)
	}
	label = truncateRunes(label, avail)
	return marker + label + suffix
}

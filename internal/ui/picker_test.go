package ui

import (
	"errors"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

func runeKey(s string) tea.KeyMsg {
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)}
}

func openModelPickerForTest(t *testing.T, m harness) harness {
	t.Helper()
	next, cmd := m.Update(ModelPickerOpenMsg{})
	m = next.(harness)
	if !m.pickerOpen || m.pickerMode != pickerModels || cmd == nil {
		t.Fatalf("ModelPickerOpenMsg did not open model picker (open=%v mode=%v cmd=%v)",
			m.pickerOpen, m.pickerMode, cmd)
	}
	next, _ = m.Update(cmd())
	return next.(harness)
}

func TestProviderPickerListsCurrentAndKeyNote(t *testing.T) {
	m := newTestHarness()
	m.width, m.height = 100, 30
	m.layout()
	m.pickerHooks = PickerHooks{
		Providers: func() []PickerItem {
			return []PickerItem{
				{Value: "anthropic", Label: "anthropic", Note: "no ANTHROPIC_API_KEY"},
				{Value: "openai", Label: "openai", Note: "no OPENAI_API_KEY", Current: true},
				{Value: "mlx", Label: "mlx"},
			}
		},
	}
	next, cmd := m.Update(ProviderPickerOpenMsg{})
	m = next.(harness)
	if !m.pickerOpen || m.pickerMode != pickerProviders || cmd != nil {
		t.Fatalf("ProviderPickerOpenMsg: open=%v mode=%v cmd=%v", m.pickerOpen, m.pickerMode, cmd)
	}
	if !m.inModal() {
		t.Fatal("provider picker should put harness in modal state")
	}
	if m.pickerSel != 1 {
		t.Fatalf("initial selection = %d, want current provider index 1", m.pickerSel)
	}
	view := m.View()
	for _, want := range []string{"provider", "● openai", "no ANTHROPIC_API_KEY", "no OPENAI_API_KEY", "mlx"} {
		if !strings.Contains(view, want) {
			t.Fatalf("provider picker view missing %q:\n%s", want, view)
		}
	}
}

func TestProviderPickerEscCloses(t *testing.T) {
	m := newTestHarness()
	m.width, m.height = 100, 30
	m.layout()
	m.pickerHooks = PickerHooks{
		Providers: func() []PickerItem { return []PickerItem{{Value: "openai", Label: "openai"}} },
	}
	next, _ := m.Update(ProviderPickerOpenMsg{})
	m = next.(harness)
	m = sendKey(t, m, key(tea.KeyEsc))
	if m.pickerOpen {
		t.Fatal("esc did not close provider picker")
	}
	if m.inModal() {
		t.Fatal("harness should leave modal state after esc")
	}
}

func TestProviderPickerSelectChainsIntoModelPicker(t *testing.T) {
	var gotProvider string
	m := newTestHarness()
	m.width, m.height = 100, 30
	m.layout()
	m.pickerHooks = PickerHooks{
		Providers: func() []PickerItem {
			return []PickerItem{
				{Value: "anthropic", Label: "anthropic"},
				{Value: "openai", Label: "openai"},
			}
		},
		SelectProvider: func(name string) error {
			gotProvider = name
			return nil
		},
		Models: func() ([]PickerItem, string, error) {
			return []PickerItem{
				{Value: "gpt-5-codex", Label: "gpt-5-codex", Current: true},
				{Value: "gpt-5-mini", Label: "gpt-5-mini", Note: "no OPENAI_API_KEY"},
			}, "no OPENAI_API_KEY — showing built-in suggestions", nil
		},
	}
	next, _ := m.Update(ProviderPickerOpenMsg{})
	m = next.(harness)
	m = sendKey(t, m, key(tea.KeyDown))
	next, cmd := m.Update(key(tea.KeyEnter))
	m = next.(harness)
	if !m.pickerBusy || cmd == nil {
		t.Fatalf("enter on provider should start switch command (busy=%v cmd=%v)", m.pickerBusy, cmd)
	}
	if view := m.View(); !strings.Contains(view, "switching provider…") {
		t.Fatalf("busy provider picker missing switching hint:\n%s", view)
	}
	next, _ = m.Update(cmd())
	m = next.(harness)
	if gotProvider != "openai" {
		t.Fatalf("SelectProvider called with %q, want openai", gotProvider)
	}
	if m.pickerMode != pickerModels || m.pickerBusy || m.pickerErr != nil {
		t.Fatalf("after switch: mode=%v busy=%v err=%v, want model picker ready",
			m.pickerMode, m.pickerBusy, m.pickerErr)
	}
	if m.pickerSel != 0 {
		t.Fatalf("model picker selection = %d, want current model at 0", m.pickerSel)
	}
	if !strings.Contains(m.output.String(), "provider: ") {
		t.Fatalf("provider switch ack missing from scrollback: %q", m.output.String())
	}
	view := m.View()
	for _, want := range []string{"model", "● gpt-5-codex", "gpt-5-mini", "filter:", "built-in suggestions"} {
		if !strings.Contains(view, want) {
			t.Fatalf("chained model picker view missing %q:\n%s", want, view)
		}
	}
}

func TestProviderPickerSwitchErrorStaysOpen(t *testing.T) {
	m := newTestHarness()
	m.width, m.height = 100, 30
	m.layout()
	m.pickerHooks = PickerHooks{
		Providers:      func() []PickerItem { return []PickerItem{{Value: "openai", Label: "openai"}} },
		SelectProvider: func(string) error { return errors.New("no credentials") },
	}
	next, _ := m.Update(ProviderPickerOpenMsg{})
	m = next.(harness)
	next, cmd := m.Update(key(tea.KeyEnter))
	m = next.(harness)
	next, _ = m.Update(cmd())
	m = next.(harness)
	if !m.pickerOpen || m.pickerMode != pickerProviders {
		t.Fatalf("failed switch should stay on provider picker (open=%v mode=%v)", m.pickerOpen, m.pickerMode)
	}
	if m.pickerBusy || m.pickerErr == nil {
		t.Fatalf("failed switch: busy=%v err=%v", m.pickerBusy, m.pickerErr)
	}
	if view := m.View(); !strings.Contains(view, "no credentials") {
		t.Fatalf("switch error not shown:\n%s", view)
	}
	if strings.Contains(m.output.String(), "provider: ") {
		t.Fatalf("failed switch should not write a success ack: %q", m.output.String())
	}
}

func TestModelPickerBusyFilterAndSelect(t *testing.T) {
	var gotModel string
	m := newTestHarness()
	m.width, m.height = 100, 30
	m.layout()
	m.pickerHooks = PickerHooks{
		Models: func() ([]PickerItem, string, error) {
			return []PickerItem{
				{Value: "gpt-5-codex", Label: "gpt-5-codex", Current: true},
				{Value: "gpt-5", Label: "gpt-5"},
				{Value: "gpt-4o", Label: "gpt-4o"},
				{Value: "gpt-4o-mini", Label: "gpt-4o-mini"},
			}, "", nil
		},
		SelectModel: func(id string) error {
			gotModel = id
			return nil
		},
	}
	next, cmd := m.Update(ModelPickerOpenMsg{})
	m = next.(harness)
	if !m.pickerOpen || !m.pickerBusy || cmd == nil {
		t.Fatalf("model picker should open busy (open=%v busy=%v cmd=%v)", m.pickerOpen, m.pickerBusy, cmd)
	}
	if view := m.View(); !strings.Contains(view, "loading models…") {
		t.Fatalf("busy model picker missing loading text:\n%s", view)
	}
	// Keys while busy are ignored (except esc).
	m = sendKey(t, m, key(tea.KeyDown))
	if m.pickerSel != 0 {
		t.Fatalf("selection moved while busy: %d", m.pickerSel)
	}

	next, _ = m.Update(cmd())
	m = next.(harness)
	if m.pickerBusy {
		t.Fatal("model picker still busy after list arrived")
	}
	if m.pickerSel != 0 {
		t.Fatalf("initial selection = %d, want current model index 0", m.pickerSel)
	}

	// Type-to-filter narrows the list and maps selection back to the item.
	m = sendKey(t, m, runeKey("4o-m"))
	if len(m.pickerFiltered()) != 1 {
		t.Fatalf("filtered count = %d, want 1", len(m.pickerFiltered()))
	}
	if view := m.View(); !strings.Contains(view, "gpt-4o-mini") || strings.Contains(view, "gpt-5-codex") {
		t.Fatalf("filtered view wrong:\n%s", view)
	}
	// Backspace widens the filter again ("4o-m" → "4o-" → "4o").
	m = sendKey(t, m, key(tea.KeyBackspace))
	if len(m.pickerFiltered()) != 1 {
		t.Fatalf("after one backspace filtered count = %d, want 1", len(m.pickerFiltered()))
	}
	m = sendKey(t, m, key(tea.KeyBackspace))
	if len(m.pickerFiltered()) != 2 {
		t.Fatalf("after second backspace filtered count = %d, want 2", len(m.pickerFiltered()))
	}
	// ctrl+u clears the filter entirely.
	m = sendKey(t, m, key(tea.KeyCtrlU))
	if m.pickerFilter != "" || len(m.pickerFiltered()) != 4 {
		t.Fatalf("ctrl+u did not clear filter: %q (%d)", m.pickerFilter, len(m.pickerFiltered()))
	}

	m = sendKey(t, m, runeKey("mini"))
	if len(m.pickerFiltered()) != 1 {
		t.Fatalf("filter 'mini' matched %d, want 1", len(m.pickerFiltered()))
	}
	next, cmd = m.Update(key(tea.KeyEnter))
	m = next.(harness)
	if cmd == nil || !m.pickerBusy {
		t.Fatalf("enter on model should start select command (cmd=%v busy=%v)", cmd, m.pickerBusy)
	}
	next, _ = m.Update(cmd())
	m = next.(harness)
	if gotModel != "gpt-4o-mini" {
		t.Fatalf("SelectModel called with %q, want gpt-4o-mini", gotModel)
	}
	if m.pickerOpen {
		t.Fatal("picker should close after model selection")
	}
	if !strings.Contains(m.output.String(), "model: ") || !strings.Contains(m.output.String(), "gpt-4o-mini") {
		t.Fatalf("model ack missing from scrollback: %q", m.output.String())
	}
}

func TestModelPickerNoMatchesAndSelectionClamp(t *testing.T) {
	selectCalled := false
	m := newTestHarness()
	m.width, m.height = 100, 30
	m.layout()
	m.pickerHooks = PickerHooks{
		Models: func() ([]PickerItem, string, error) {
			return []PickerItem{
				{Value: "a-model", Label: "a-model"},
				{Value: "b-model", Label: "b-model"},
			}, "", nil
		},
		SelectModel: func(string) error {
			selectCalled = true
			return nil
		},
	}
	m = openModelPickerForTest(t, m)

	m = sendKey(t, m, runeKey("zzz"))
	if len(m.pickerFiltered()) != 0 {
		t.Fatalf("filter zzz matched %d", len(m.pickerFiltered()))
	}
	if view := m.View(); !strings.Contains(view, "no matches") {
		t.Fatalf("no-match view missing hint:\n%s", view)
	}
	next, cmd := m.Update(key(tea.KeyEnter))
	m = next.(harness)
	if cmd != nil || selectCalled {
		t.Fatal("enter on empty filtered list must not select")
	}
	// Movement clamps to zero without panicking on an empty list.
	m = sendKey(t, m, key(tea.KeyDown))
	m = sendKey(t, m, key(tea.KeyUp))
	if m.pickerSel != 0 {
		t.Fatalf("selection on empty list = %d, want 0", m.pickerSel)
	}

	m = sendKey(t, m, key(tea.KeyCtrlU))
	m = sendKey(t, m, key(tea.KeyDown))
	m = sendKey(t, m, key(tea.KeyDown))
	if m.pickerSel != 1 {
		t.Fatalf("selection after two downs = %d, want clamped at 1", m.pickerSel)
	}
}

func TestModelPickerSelectErrorStaysOpen(t *testing.T) {
	m := newTestHarness()
	m.width, m.height = 100, 30
	m.layout()
	m.pickerHooks = PickerHooks{
		Models: func() ([]PickerItem, string, error) {
			return []PickerItem{{Value: "m1", Label: "m1"}}, "", nil
		},
		SelectModel: func(string) error { return errors.New("disk full") },
	}
	m = openModelPickerForTest(t, m)
	next, cmd := m.Update(key(tea.KeyEnter))
	m = next.(harness)
	next, _ = m.Update(cmd())
	m = next.(harness)
	if !m.pickerOpen || m.pickerBusy || m.pickerErr == nil {
		t.Fatalf("select error: open=%v busy=%v err=%v", m.pickerOpen, m.pickerBusy, m.pickerErr)
	}
	if view := m.View(); !strings.Contains(view, "disk full") {
		t.Fatalf("select error not shown:\n%s", view)
	}
}

func TestModelPickerListErrorShown(t *testing.T) {
	m := newTestHarness()
	m.width, m.height = 100, 30
	m.layout()
	m.pickerHooks = PickerHooks{
		Models: func() ([]PickerItem, string, error) { return nil, "", errors.New("models unreachable") },
	}
	m = openModelPickerForTest(t, m)
	if m.pickerBusy {
		t.Fatal("model picker still busy after error result")
	}
	if view := m.View(); !strings.Contains(view, "models unreachable") {
		t.Fatalf("list error not shown:\n%s", view)
	}
}

func TestPickerSurvivesAgentDone(t *testing.T) {
	m := newTestHarness()
	m.width, m.height = 100, 30
	m.layout()
	m.pickerHooks = PickerHooks{
		Providers: func() []PickerItem { return []PickerItem{{Value: "openai", Label: "openai"}} },
	}
	next, _ := m.Update(ProviderPickerOpenMsg{})
	m = next.(harness)
	next, _ = m.Update(agentDoneMsg{})
	m = next.(harness)
	if !m.pickerOpen {
		t.Fatal("agentDoneMsg closed the picker")
	}
}

func TestIdleStatusShowsKeyWarning(t *testing.T) {
	m := newTestHarness()
	m.policyFunc = func() string { return "ask" }
	m.pickerHooks.KeyWarning = func() string { return "⚠ OPENAI_API_KEY not set" }
	status := m.idleStatus()
	if !strings.HasPrefix(status, "⚠ OPENAI_API_KEY not set") {
		t.Fatalf("idle status = %q, want key warning first", status)
	}
	if !strings.Contains(status, "permission: ask") {
		t.Fatalf("idle status missing permission segment: %q", status)
	}
	m.pickerHooks.KeyWarning = func() string { return "" }
	if got := m.idleStatus(); strings.Contains(got, "not set") {
		t.Fatalf("empty warning still rendered: %q", got)
	}
}

func TestConnectFlowPickerMaskedInputAndSave(t *testing.T) {
	var gotProvider, gotKey string
	m := newTestHarness()
	m.width, m.height = 100, 30
	m.layout()
	m.pickerHooks = PickerHooks{
		ConnectProviders: func() []PickerItem {
			return []PickerItem{
				{Value: "anthropic", Label: "anthropic", Note: "not configured"},
				{Value: "openai", Label: "openai", Note: "configured", Current: true},
			}
		},
		SaveKey: func(provider, key string) error {
			gotProvider, gotKey = provider, key
			return nil
		},
	}

	next, _ := m.Update(ConnectOpenMsg{})
	m = next.(harness)
	if !m.pickerOpen || m.pickerMode != pickerConnect {
		t.Fatalf("ConnectOpenMsg: open=%v mode=%v", m.pickerOpen, m.pickerMode)
	}
	if view := m.View(); !strings.Contains(view, "connect") || !strings.Contains(view, "not configured") ||
		!strings.Contains(view, "configured") {
		t.Fatalf("connect picker view wrong:\n%s", view)
	}

	m = sendKey(t, m, key(tea.KeyUp))
	next, cmd := m.Update(key(tea.KeyEnter))
	m = next.(harness)
	if m.pickerMode != pickerConnectKey || m.pickerConnectFor != "anthropic" {
		t.Fatalf("after enter: mode=%v provider=%q", m.pickerMode, m.pickerConnectFor)
	}
	if cmd == nil {
		t.Fatal("entering key mode should focus the input")
	}
	if view := m.View(); !strings.Contains(view, "anthropic api key") {
		t.Fatalf("key prompt view missing title:\n%s", view)
	}

	m = sendKey(t, m, runeKey(" sk-secret "))
	view := m.View()
	if strings.Contains(view, "sk-secret") {
		t.Fatalf("key prompt leaked plaintext input:\n%s", view)
	}
	if !strings.Contains(view, "•") {
		t.Fatalf("key prompt should render password mask:\n%s", view)
	}

	next, cmd = m.Update(key(tea.KeyEnter))
	m = next.(harness)
	if !m.pickerBusy || cmd == nil {
		t.Fatalf("enter on key should start save command (busy=%v cmd=%v)", m.pickerBusy, cmd)
	}
	next, _ = m.Update(cmd())
	m = next.(harness)
	if gotProvider != "anthropic" || gotKey != "sk-secret" {
		t.Fatalf("SaveKey got (%q, %q), want (anthropic, trimmed sk-secret)", gotProvider, gotKey)
	}
	if m.pickerOpen {
		t.Fatal("connect modal should close after save")
	}
	if m.keyInput.Value() != "" {
		t.Fatalf("key input retained secret after close: %q", m.keyInput.Value())
	}
	if !strings.Contains(m.output.String(), "saved API key for") || !strings.Contains(m.output.String(), "anthropic") {
		t.Fatalf("save ack missing: %q", m.output.String())
	}
	if strings.Contains(m.output.String(), "sk-secret") {
		t.Fatalf("scrollback leaked key: %q", m.output.String())
	}
}

func TestConnectEmptyKeyAndSaveError(t *testing.T) {
	saveCalls := 0
	m := newTestHarness()
	m.width, m.height = 100, 30
	m.layout()
	m.pickerHooks = PickerHooks{
		ConnectProviders: func() []PickerItem {
			return []PickerItem{{Value: "openai", Label: "openai"}}
		},
		SaveKey: func(provider, key string) error {
			saveCalls++
			return errors.New("disk full")
		},
	}
	next, _ := m.Update(ConnectOpenMsg{Provider: "openai"})
	m = next.(harness)
	if !m.pickerOpen || m.pickerMode != pickerConnectKey || m.pickerConnectFor != "openai" {
		t.Fatalf("direct ConnectOpenMsg: open=%v mode=%v provider=%q",
			m.pickerOpen, m.pickerMode, m.pickerConnectFor)
	}

	// Empty input must not call SaveKey.
	next, cmd := m.Update(key(tea.KeyEnter))
	m = next.(harness)
	if cmd != nil || saveCalls != 0 || m.pickerErr == nil {
		t.Fatalf("empty key: cmd=%v calls=%d err=%v", cmd, saveCalls, m.pickerErr)
	}
	if !strings.Contains(m.View(), "cannot be empty") {
		t.Fatalf("empty-key error not shown:\n%s", m.View())
	}

	m = sendKey(t, m, runeKey("sk-x"))
	next, cmd = m.Update(key(tea.KeyEnter))
	m = next.(harness)
	next, _ = m.Update(cmd())
	m = next.(harness)
	if saveCalls != 1 {
		t.Fatalf("SaveKey calls = %d, want 1", saveCalls)
	}
	if !m.pickerOpen || m.pickerMode != pickerConnectKey || m.pickerErr == nil {
		t.Fatalf("save error should keep modal open with error: open=%v mode=%v err=%v",
			m.pickerOpen, m.pickerMode, m.pickerErr)
	}
	if !strings.Contains(m.View(), "disk full") {
		t.Fatalf("save error not shown:\n%s", m.View())
	}

	m = sendKey(t, m, key(tea.KeyEsc))
	if m.pickerOpen || m.keyInput.Value() != "" {
		t.Fatalf("esc should close and clear key state: open=%v value=%q", m.pickerOpen, m.keyInput.Value())
	}
}

func TestConnectPickerUnknownDirectProviderShowsError(t *testing.T) {
	m := newTestHarness()
	m.width, m.height = 100, 30
	m.layout()
	m.pickerHooks = PickerHooks{
		ConnectProviders: func() []PickerItem {
			return []PickerItem{{Value: "openai", Label: "openai"}}
		},
		SaveKey: func(string, string) error { return nil },
	}
	next, _ := m.Update(ConnectOpenMsg{Provider: "mlx"})
	m = next.(harness)
	if !m.pickerOpen || m.pickerMode != pickerConnect || m.pickerErr == nil {
		t.Fatalf("unknown direct provider: open=%v mode=%v err=%v", m.pickerOpen, m.pickerMode, m.pickerErr)
	}
}

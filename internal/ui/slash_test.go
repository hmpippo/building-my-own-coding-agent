package ui

import (
	"context"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

func testSlashCommands() []SlashCommand {
	return []SlashCommand{
		{Name: "exit", Description: "exit the harness"},
		{Name: "help", Description: "show available commands"},
		{Name: "model", Description: "show or change the model", Usage: "/model [name]"},
		{Name: "mouse", Description: "toggle mouse reporting"},
		{Name: "new", Description: "start a new session"},
		{Name: "permission", Description: "show or change permission policy"},
		{Name: "provider", Description: "show or change the provider"},
	}
}

func newSlashHarness(runner AgentRunner) harness {
	m := newHarness(runner, nil, nil, "")
	m.history = nil
	m.histIdx = -1
	m.width = 80
	m.height = 30
	m.slashHooks = SlashHooks{Commands: testSlashCommands}
	return m
}

func TestSlashPopupOpensImmediatelyAndFilters(t *testing.T) {
	m := newSlashHarness(nil)
	m = typeRunes(t, m, "/")
	if !m.slashOpen {
		t.Fatal("typing / did not open the completion popup")
	}
	if len(m.slashMatches) != len(testSlashCommands()) {
		t.Fatalf("bare / matches = %d, want all %d", len(m.slashMatches), len(testSlashCommands()))
	}
	if m.slashMatches[0].Name != "exit" {
		t.Fatalf("first match = %q, want alphabetically first exit", m.slashMatches[0].Name)
	}

	m = typeRunes(t, m, "mo")
	if m.slashQuery != "mo" {
		t.Fatalf("query = %q, want mo", m.slashQuery)
	}
	if len(m.slashMatches) != 2 || m.slashMatches[0].Name != "model" || m.slashMatches[1].Name != "mouse" {
		t.Fatalf("filtered matches = %+v, want model then mouse", m.slashMatches)
	}

	// Typing a space leaves the command token, so the popup closes.
	m = typeRunes(t, m, " ")
	if m.slashOpen {
		t.Fatal("popup stayed open after whitespace ended the command token")
	}
}

func TestSlashPopupOnlyTriggersAtInputStart(t *testing.T) {
	m := newSlashHarness(nil)
	m = typeRunes(t, m, "see /mo")
	if m.slashOpen {
		t.Fatal("popup opened for a slash inside a normal message")
	}

	m = newSlashHarness(nil)
	m = typeRunes(t, m, "/")
	m = typeRunes(t, m, " ")
	if m.slashOpen {
		t.Fatal("popup stayed open on a bare / followed by space")
	}
}

func TestSlashFilterRanksExactPrefixSubstring(t *testing.T) {
	all := []SlashCommand{
		{Name: "xmodel"},
		{Name: "amodel"},
		{Name: "modelx"},
		{Name: "model"},
		{Name: "provider"},
	}
	got := filterSlashCommands(all, "model")
	want := []string{"model", "modelx", "amodel", "xmodel"}
	if len(got) != len(want) {
		t.Fatalf("matches = %+v, want %v", got, want)
	}
	for i := range want {
		if got[i].Name != want[i] {
			t.Fatalf("match[%d] = %q, want %q", i, got[i].Name, want[i])
		}
	}
	// No loose subsequence matching: a typo should not silently match a
	// different command.
	if got := filterSlashCommands(all, "zzz"); len(got) != 0 {
		t.Fatalf("typo matched %+v, want none", got)
	}
}

func TestSlashEnterCompletesThenSecondEnterRuns(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	var got string
	m := newSlashHarness(func(_ context.Context, input string) error {
		got = input
		return nil
	})
	m = typeRunes(t, m, "/mo")
	m = sendKey(t, m, key(tea.KeyEnter))
	if gotText := m.input.Value(); gotText != "/model " {
		t.Fatalf("after first enter input = %q, want /model ", gotText)
	}
	if m.slashOpen {
		t.Fatal("popup should close after completing a command")
	}
	if m.state != stateIdle {
		t.Fatalf("first enter ran the command (state = %v), want just completion", m.state)
	}
	m = typeRunes(t, m, "gpt-5")
	model, cmd := m.Update(key(tea.KeyEnter))
	next := model.(harness)
	if next.state != stateRunning {
		t.Fatalf("state = %v, want stateRunning", next.state)
	}
	runBatchCmds(cmd)
	if got != "/model gpt-5" {
		t.Fatalf("runner input = %q, want /model gpt-5", got)
	}
}

func TestSlashTabCompletesAndArrowsSelect(t *testing.T) {
	m := newSlashHarness(nil)
	m = typeRunes(t, m, "/")
	// exit, help, model, mouse, new, permission, provider
	m = sendKey(t, m, key(tea.KeyDown))
	m = sendKey(t, m, key(tea.KeyTab))
	if got := m.input.Value(); got != "/help " {
		t.Fatalf("after down+tab input = %q, want /help ", got)
	}
	if m.slashOpen {
		t.Fatal("popup should close after tab completion")
	}
}

func TestSlashBareEnterOnlyCompletesFirstCandidate(t *testing.T) {
	m := newSlashHarness(nil)
	m = typeRunes(t, m, "/")
	m = sendKey(t, m, key(tea.KeyEnter))
	if got := m.input.Value(); got != "/exit " {
		t.Fatalf("bare / + enter input = %q, want /exit ", got)
	}
	if m.state != stateIdle {
		t.Fatalf("bare / + enter executed a command (state = %v)", m.state)
	}
}

func TestSlashEscKeepsTypedTextAndEnterSubmitsRaw(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	var got string
	m := newSlashHarness(func(_ context.Context, input string) error {
		got = input
		return nil
	})
	m = typeRunes(t, m, "/mo")
	m = sendKey(t, m, key(tea.KeyEsc))
	if m.slashOpen {
		t.Fatal("esc did not close the popup")
	}
	if gotText := m.input.Value(); gotText != "/mo" {
		t.Fatalf("esc changed input to %q", gotText)
	}
	model, cmd := m.Update(key(tea.KeyEnter))
	_ = model.(harness)
	runBatchCmds(cmd)
	if got != "/mo" {
		t.Fatalf("runner input = %q, want raw /mo", got)
	}
}

func TestSlashNoMatchesEnterSubmitsRaw(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	var got string
	m := newSlashHarness(func(_ context.Context, input string) error {
		got = input
		return nil
	})
	m = typeRunes(t, m, "/zzz")
	if !m.slashOpen || len(m.slashMatches) != 0 {
		t.Fatalf("popup open=%v matches=%d, want open with no matches", m.slashOpen, len(m.slashMatches))
	}
	model, cmd := m.Update(key(tea.KeyEnter))
	_ = model.(harness)
	runBatchCmds(cmd)
	if got != "/zzz" {
		t.Fatalf("runner input = %q, want raw /zzz", got)
	}
}

func TestSlashPopupRendersDescriptionsAndHeight(t *testing.T) {
	m := newSlashHarness(nil)
	m = typeRunes(t, m, "/mo")
	view := m.slashPopup()
	if !strings.Contains(view, "/model") || !strings.Contains(view, "show or change the model") {
		t.Fatalf("popup missing command name or description:\n%s", view)
	}
	if got := m.slashPopupHeight(); got != len(m.slashMatches)+2 {
		t.Fatalf("popup height = %d, want %d", got, len(m.slashMatches)+2)
	}
	if got := m.hintText(); !strings.Contains(got, "complete") {
		t.Fatalf("hint = %q, want completion hint", got)
	}
}

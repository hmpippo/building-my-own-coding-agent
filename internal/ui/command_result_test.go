package ui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

func openCommandResult(t *testing.T, m harness, title, body string) harness {
	t.Helper()
	next, _ := m.Update(CommandOutputMsg{Title: title, Body: body})
	m = next.(harness)
	if !m.commandResultOpen {
		t.Fatal("CommandOutputMsg did not open the result modal")
	}
	if !m.inModal() {
		t.Fatal("result modal must count as modal for layout/view routing")
	}
	return m
}

func TestCommandResultModalOpensAndCloses(t *testing.T) {
	m := newTestHarness()
	m.width, m.height = 100, 30
	m.layout()

	m = openCommandResult(t, m, "/tools", "tool one\ntool two\n")
	view := m.View()
	if !strings.Contains(view, "/tools") {
		t.Fatalf("result modal missing title:\n%s", view)
	}
	if !strings.Contains(view, "tool one") || !strings.Contains(view, "tool two") {
		t.Fatalf("result modal missing body:\n%s", view)
	}

	m = sendKey(t, m, key(tea.KeyEsc))
	if m.commandResultOpen || m.inModal() {
		t.Fatal("esc did not close the result modal")
	}
}

func TestCommandResultModalScrollsFromTop(t *testing.T) {
	m := newTestHarness()
	m.width, m.height = 100, 30
	m.layout()

	m = openCommandResult(t, m, "/big", strings.Repeat("line\n", 100))
	if m.resultView.YOffset != 0 {
		t.Fatalf("result modal opened at offset %d, want top", m.resultView.YOffset)
	}
	m = sendKey(t, m, key(tea.KeyPgDown))
	if m.resultView.YOffset == 0 {
		t.Fatal("pgdown did not scroll the result modal")
	}
}

func TestAgentDoneLeavesCommandResultOpen(t *testing.T) {
	// Slash commands run through the same runner as agent turns, so the
	// trailing agentDoneMsg lands while the modal is up. It must not close it.
	m := newTestHarness()
	m.width, m.height = 100, 30
	m.layout()
	m.state = stateRunning

	m = openCommandResult(t, m, "/help", "one\ntwo\nthree")
	next, _ := m.Update(agentDoneMsg{})
	m = next.(harness)
	if !m.commandResultOpen {
		t.Fatal("agentDoneMsg closed the command result modal")
	}
	if m.state != stateIdle {
		t.Fatalf("state = %v, want stateIdle", m.state)
	}
}

func TestSlashCommandNotEchoedIntoScrollback(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	m := newHarness(nil, nil, nil, "")
	m.width, m.height = 100, 30
	m.layout()
	m.history, m.histIdx = nil, -1
	m.input.SetValue("/tokens")

	next, _ := m.Update(key(tea.KeyEnter))
	got := next.(harness)
	if out := got.output.String(); strings.Contains(out, "/tokens") {
		t.Fatalf("slash command was echoed into scrollback: %q", out)
	}
}

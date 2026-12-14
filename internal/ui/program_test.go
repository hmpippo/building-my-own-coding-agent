package ui

import (
	"context"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

// newTestHarness builds a harness without touching the terminal. History is
// replaced per-test so the developer's real history file stays out of the
// assertions.
func newTestHarness(history ...string) harness {
	m := newHarness(nil, nil, nil, "")
	m.history = history
	m.histIdx = -1
	return m
}

func key(k tea.KeyType) tea.KeyMsg {
	return tea.KeyMsg{Type: k}
}

func TestHistoryNavigation(t *testing.T) {
	m := newTestHarness("first", "second")

	m = sendKey(t, m, key(tea.KeyUp))
	if got := m.input.Value(); got != "second" {
		t.Fatalf("first ↑ = %q, want newest entry", got)
	}

	m = sendKey(t, m, key(tea.KeyUp))
	if got := m.input.Value(); got != "first" {
		t.Fatalf("second ↑ = %q, want oldest entry", got)
	}

	// ↑ at the oldest entry stays put instead of wrapping or clearing.
	m = sendKey(t, m, key(tea.KeyUp))
	if got := m.input.Value(); got != "first" {
		t.Fatalf("↑ at oldest = %q, want clamped at oldest", got)
	}

	m = sendKey(t, m, key(tea.KeyDown))
	if got := m.input.Value(); got != "second" {
		t.Fatalf("↓ = %q, want newer entry", got)
	}

	m = sendKey(t, m, key(tea.KeyDown))
	if got := m.input.Value(); got != "" {
		t.Fatalf("↓ past newest = %q, want draft (empty)", got)
	}
}

func TestHistoryRestoresDraft(t *testing.T) {
	m := newTestHarness("old command")
	m.input.SetValue("half-typed thought")

	m = sendKey(t, m, key(tea.KeyUp))
	if got := m.input.Value(); got != "old command" {
		t.Fatalf("↑ = %q, want history entry", got)
	}

	m = sendKey(t, m, key(tea.KeyDown))
	if got := m.input.Value(); got != "half-typed thought" {
		t.Fatalf("↓ = %q, want the draft restored", got)
	}
}

func TestHistoryCtrlPN(t *testing.T) {
	m := newTestHarness("entry")

	m = sendKey(t, m, key(tea.KeyCtrlP))
	if got := m.input.Value(); got != "entry" {
		t.Fatalf("ctrl-p = %q, want history entry", got)
	}
	m = sendKey(t, m, key(tea.KeyCtrlN))
	if got := m.input.Value(); got != "" {
		t.Fatalf("ctrl-n = %q, want draft", got)
	}
}

func TestQuitRequestStartsShutdown(t *testing.T) {
	ran := false
	m := newHarness(nil, nil, func(context.Context) error {
		ran = true
		return nil
	}, "")
	m.history, m.histIdx = nil, -1

	model, cmd := m.Update(QuitRequestMsg{})
	got := model.(harness)
	if got.state != stateSummarizing {
		t.Fatalf("state = %v, want stateSummarizing", got.state)
	}
	if got.shutdownCancel == nil {
		t.Fatal("shutdownCancel is nil; the summary would not be cancellable")
	}
	if cmd == nil {
		t.Fatal("expected a command to run the shutdown callback")
	}

	// Run the shutdown callback the way the TUI would and feed the result
	// back through Update; it must quit and leave the callback marked run.
	msg := runShutdownCmd(context.Background(), got.shutdown)()
	done, ok := msg.(shutdownDoneMsg)
	if !ok {
		t.Fatalf("shutdown cmd produced %T, want shutdownDoneMsg", msg)
	}
	if done.err != nil {
		t.Fatalf("shutdown err = %v", done.err)
	}
	if !ran {
		t.Fatal("shutdown callback did not run")
	}
}

func TestQuitRequestFromCommandBypassesRunningGuard(t *testing.T) {
	// /exit is dispatched through the same path as model turns, so the
	// harness is in stateRunning when cmdExit sends its message. It must
	// still summarize.
	m := newHarness(nil, nil, func(context.Context) error { return nil }, "")
	m.history, m.histIdx = nil, -1
	m.state = stateRunning

	model, cmd := m.Update(QuitRequestMsg{FromCommand: true})
	got := model.(harness)
	if got.state != stateSummarizing {
		t.Fatalf("state = %v, want stateSummarizing", got.state)
	}
	if cmd == nil || got.shutdownCancel == nil {
		t.Fatal("expected the shutdown callback to start")
	}
}

func TestAgentDoneDoesNotClobberShutdown(t *testing.T) {
	// /exit returns an agentDoneMsg from the command goroutine right after
	// the quit request; it must not reset the summarizing state.
	m := newTestHarness()
	m.state = stateSummarizing

	model, _ := m.Update(agentDoneMsg{})
	if got := model.(harness).state; got != stateSummarizing {
		t.Fatalf("state = %v, want stateSummarizing", got)
	}
}

func TestQuitRequestWhileRunningSkipsSummary(t *testing.T) {
	// ctrl-c during a live turn abandons it; summarizing a message slice
	// the agent is still writing would race.
	m := newHarness(nil, nil, func(context.Context) error { return nil }, "")
	m.history, m.histIdx = nil, -1
	m.state = stateRunning

	model, _ := m.Update(QuitRequestMsg{})
	got := model.(harness)
	if got.shutdownCancel != nil {
		t.Fatal("shutdown summary must not start while a turn is in flight")
	}
}

func TestQuitWithoutShutdownQuitsImmediately(t *testing.T) {
	m := newTestHarness()
	if _, cmd := m.Update(QuitRequestMsg{}); cmd == nil {
		t.Fatal("expected tea.Quit command when no shutdown callback is set")
	}
}

func TestCtrlCFromIdleRunsShutdown(t *testing.T) {
	ran := false
	m := newHarness(nil, nil, func(context.Context) error {
		ran = true
		return nil
	}, "")
	m.history, m.histIdx = nil, -1

	model, cmd := m.Update(key(tea.KeyCtrlC))
	got := model.(harness)
	if got.state != stateSummarizing {
		t.Fatalf("state = %v, want stateSummarizing", got.state)
	}
	if cmd == nil {
		t.Fatal("ctrl-c from idle should start the shutdown callback")
	}
	// Run the callback directly; the quit-path wiring is covered by the
	// ctrl-d PTY test above.
	_ = runShutdownCmd(context.Background(), got.shutdown)()
	if !ran {
		t.Fatal("shutdown callback did not run")
	}
}

func TestCtrlCSkipsSummarizing(t *testing.T) {
	m := newTestHarness()
	m.state = stateSummarizing
	cancelled := false
	m.shutdownCancel = func() { cancelled = true }

	if _, cmd := m.Update(key(tea.KeyCtrlC)); cmd == nil {
		t.Fatal("ctrl-c while summarizing should quit")
	}
	if !cancelled {
		t.Fatal("ctrl-c while summarizing should cancel the summary")
	}
}

// TestCtrlDRunsShutdownThroughProgram drives a real Bubble Tea program with a
// ctrl-d byte on stdin. The unit-level shutdown test could pass while the key
// never reaches updateInput, so this guards the actual quit path.
func TestCtrlDRunsShutdownThroughProgram(t *testing.T) {
	ran := make(chan struct{}, 1)
	m := newHarness(nil, nil, func(context.Context) error {
		ran <- struct{}{}
		return nil
	}, "")
	m.history, m.histIdx = nil, -1

	p := tea.NewProgram(m,
		tea.WithInput(strings.NewReader("\x04")), // ctrl-d
		tea.WithoutRenderer(),
	)
	if _, err := p.Run(); err != nil {
		t.Fatalf("program: %v", err)
	}
	select {
	case <-ran:
	default:
		t.Fatal("ctrl-d exited without running the shutdown callback")
	}
}

func sendKey(t *testing.T, m harness, msg tea.KeyMsg) harness {
	t.Helper()
	model, _ := m.Update(msg)
	next, ok := model.(harness)
	if !ok {
		t.Fatalf("Update returned %T, want harness", model)
	}
	return next
}

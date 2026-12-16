package ui

import (
	"context"
	"errors"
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

func TestSubmitCreatesCancellableContext(t *testing.T) {
	m := newHarness(func(ctx context.Context, input string) error {
		<-ctx.Done()
		return ctx.Err()
	}, nil, nil, "")
	m.history, m.histIdx = nil, -1
	m.input.SetValue("hello")

	model, cmd := m.Update(key(tea.KeyEnter))
	got := model.(harness)
	if got.state != stateRunning {
		t.Fatalf("state = %v, want stateRunning", got.state)
	}
	if got.runCancel == nil {
		t.Fatal("runCancel is nil; the turn would not be cancellable")
	}
	got.runCancel()

	var done *agentDoneMsg
	for _, msg := range runBatchCmds(cmd) {
		if d, ok := msg.(agentDoneMsg); ok {
			done = &d
		}
	}
	if done == nil {
		t.Fatal("runner command produced no agentDoneMsg")
	}
	if !errors.Is(done.err, context.Canceled) {
		t.Fatalf("runner err = %v, want context.Canceled", done.err)
	}
}

func TestEscCancelsInFlightTurn(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	m := newTestHarness()
	m.state = stateRunning
	m.runCancel = cancel

	model, cmd := m.Update(key(tea.KeyEsc))
	got := model.(harness)
	if ctx.Err() == nil {
		t.Fatal("esc did not cancel the in-flight turn context")
	}
	if cmd != nil {
		t.Fatal("esc while running must not return a quit command")
	}
	if got.state != stateRunning || !got.runCancelled {
		t.Fatalf("after esc: state=%v cancelled=%v, want running/cancelling", got.state, got.runCancelled)
	}
	if got.output.String() != "" {
		t.Fatalf("esc should not append output immediately, got %q", got.output.String())
	}

	model, _ = got.Update(agentDoneMsg{err: context.Canceled})
	after := model.(harness)
	if after.state != stateIdle {
		t.Fatalf("state = %v, want stateIdle", after.state)
	}
	if after.runCancel != nil || after.runCancelled {
		t.Fatal("run cancellation state not cleared after agentDoneMsg")
	}
	if strings.Contains(after.output.String(), "error:") {
		t.Fatalf("cancelled turn rendered as an error: %q", after.output.String())
	}
	if !strings.Contains(after.output.String(), "interrupted") {
		t.Fatalf("cancelled turn output = %q, want interrupted notice", after.output.String())
	}
}

func TestEscFromIdleDoesNotMarkCancelled(t *testing.T) {
	m := newTestHarness()
	model, _ := m.Update(key(tea.KeyEsc))
	got := model.(harness)
	if got.state != stateIdle || got.runCancelled {
		t.Fatalf("esc from idle changed state: state=%v cancelled=%v", got.state, got.runCancelled)
	}
}

func TestEscStillDeniesApproval(t *testing.T) {
	m := newTestHarness()
	m.state = stateAwaitingApproval
	reply := make(chan bool, 1)
	m.approvalReply = reply

	model, _ := m.Update(key(tea.KeyEsc))
	got := model.(harness)
	if got.state != stateRunning {
		t.Fatalf("state = %v, want stateRunning after denial", got.state)
	}
	if got.runCancelled {
		t.Fatal("esc on approval should deny, not cancel the turn")
	}
	if <-reply {
		t.Fatal("esc on approval should deny the tool call")
	}
}

// runBatchCmds unwraps a tea.Batch command and executes each sub-command so
// tests can inspect the resulting messages without a running program.
func runBatchCmds(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	msg := cmd()
	batch, ok := msg.(tea.BatchMsg)
	if !ok {
		return []tea.Msg{msg}
	}
	var out []tea.Msg
	for _, c := range batch {
		if c == nil {
			continue
		}
		if m := c(); m != nil {
			out = append(out, m)
		}
	}
	return out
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

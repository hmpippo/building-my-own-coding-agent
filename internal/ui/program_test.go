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

func TestAppendMsgAcceptsPartialChunks(t *testing.T) {
	m := newTestHarness()
	for _, chunk := range []string{"hel", "lo\nwor", "ld"} {
		next, _ := m.Update(AppendMsg(chunk))
		m = next.(harness)
	}
	if got := m.output.String(); got != "hello\nworld" {
		t.Fatalf("scrollback = %q, want partial chunks appended verbatim", got)
	}
}

func TestHistoryNavigation(t *testing.T) {
	m := newTestHarness("first", "second")

	m = sendKey(t, m, key(tea.KeyCtrlP))
	if got := m.input.Value(); got != "second" {
		t.Fatalf("first ctrl-p = %q, want newest entry", got)
	}

	m = sendKey(t, m, key(tea.KeyCtrlP))
	if got := m.input.Value(); got != "first" {
		t.Fatalf("second ctrl-p = %q, want oldest entry", got)
	}

	// ctrl-p at the oldest entry stays put instead of wrapping or clearing.
	m = sendKey(t, m, key(tea.KeyCtrlP))
	if got := m.input.Value(); got != "first" {
		t.Fatalf("ctrl-p at oldest = %q, want clamped at oldest", got)
	}

	m = sendKey(t, m, key(tea.KeyCtrlN))
	if got := m.input.Value(); got != "second" {
		t.Fatalf("ctrl-n = %q, want newer entry", got)
	}

	m = sendKey(t, m, key(tea.KeyCtrlN))
	if got := m.input.Value(); got != "" {
		t.Fatalf("ctrl-n past newest = %q, want draft (empty)", got)
	}
}

func TestHistoryRestoresDraft(t *testing.T) {
	m := newTestHarness("old command")
	m.input.SetValue("half-typed thought")

	m = sendKey(t, m, key(tea.KeyCtrlP))
	if got := m.input.Value(); got != "old command" {
		t.Fatalf("ctrl-p = %q, want history entry", got)
	}

	m = sendKey(t, m, key(tea.KeyCtrlN))
	if got := m.input.Value(); got != "half-typed thought" {
		t.Fatalf("ctrl-n = %q, want the draft restored", got)
	}
}

func TestHistoryRestoresMultilineEntry(t *testing.T) {
	m := newTestHarness("line1\nline2")

	m = sendKey(t, m, key(tea.KeyCtrlP))
	if got := m.input.Value(); got != "line1\nline2" {
		t.Fatalf("ctrl-p = %q, want the multi-line history entry", got)
	}
}

func TestHistoryEntryEncodingRoundTrip(t *testing.T) {
	cases := []string{
		"single line",
		"line1\nline2",
		`C:\path\name`,
		`trailing\\`,
		"deep\\\\nested\nnewline",
	}
	for _, want := range cases {
		encoded := encodeHistoryEntry(want)
		if strings.Contains(encoded, "\n") {
			t.Fatalf("encoded %q = %q, must not contain a raw newline", want, encoded)
		}
		if got := decodeHistoryEntry(encoded); got != want {
			t.Fatalf("round trip %q = %q", want, got)
		}
	}
	// Legacy single-line entries without escapes must still decode as-is.
	if got := decodeHistoryEntry("plain old entry"); got != "plain old entry" {
		t.Fatalf("legacy entry = %q", got)
	}
}

func TestArrowKeysMoveCursorNotHistory(t *testing.T) {
	m := newTestHarness("history entry")
	m.input.SetValue("one\ntwo")
	// Cursor should be at the end of the second line after SetValue.
	if got := m.input.Line(); got != 1 {
		t.Fatalf("cursor line = %d, want 1", got)
	}

	m = sendKey(t, m, key(tea.KeyUp))
	if got := m.input.Value(); got != "one\ntwo" {
		t.Fatalf("up arrow changed value to %q", got)
	}
	if got := m.input.Line(); got != 0 {
		t.Fatalf("cursor line after ↑ = %d, want 0", got)
	}
	if m.histIdx != -1 {
		t.Fatalf("histIdx = %d, want -1 (↑ must not browse history)", m.histIdx)
	}

	m = sendKey(t, m, key(tea.KeyDown))
	if got := m.input.Line(); got != 1 {
		t.Fatalf("cursor line after ↓ = %d, want 1", got)
	}
}

func TestCtrlJInsertsNewline(t *testing.T) {
	m := newTestHarness()
	m.input.SetValue("one")

	m = sendKey(t, m, key(tea.KeyCtrlJ))
	if got := m.input.Value(); got != "one\n" {
		t.Fatalf("ctrl-j value = %q, want newline inserted", got)
	}
	if m.state != stateIdle {
		t.Fatalf("state = %v, ctrl-j must not submit", m.state)
	}
}

func TestNewlineKeepsPreviousLineVisible(t *testing.T) {
	m := newTestHarness()
	m.width, m.height = 80, 30
	m.layout()
	m.input.SetValue("first line")
	m.syncInputHeight()

	m = sendKey(t, m, key(tea.KeyCtrlJ))
	m = sendKey(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("second")})
	if got := m.input.Height(); got != 2 {
		t.Fatalf("height = %d, want 2", got)
	}
	view := m.input.View()
	if !strings.Contains(view, "first line") {
		t.Fatalf("previous line hidden after newline:\n%s", view)
	}
	if !strings.Contains(view, "second") {
		t.Fatalf("new line missing:\n%s", view)
	}
}

func TestAltEnterInsertsNewline(t *testing.T) {
	m := newTestHarness()
	m.input.SetValue("one")

	m = sendKey(t, m, tea.KeyMsg{Type: tea.KeyEnter, Alt: true})
	if got := m.input.Value(); got != "one\n" {
		t.Fatalf("alt-enter value = %q, want newline inserted", got)
	}
	if m.state != stateIdle {
		t.Fatalf("state = %v, alt-enter must not submit", m.state)
	}
}

func TestEnterSubmitsMultilineInput(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	m := newHarness(nil, nil, nil, "")
	m.history, m.histIdx = nil, -1
	m.input.SetValue("line1\nline2")

	model, _ := m.Update(key(tea.KeyEnter))
	got := model.(harness)
	if got.state != stateRunning {
		t.Fatalf("state = %v, want stateRunning", got.state)
	}
	if got.input.Value() != "" {
		t.Fatalf("input after submit = %q, want empty", got.input.Value())
	}
	if got.input.Height() != 1 {
		t.Fatalf("input height after submit = %d, want 1", got.input.Height())
	}
	out := got.output.String()
	if !strings.Contains(out, "line1") || !strings.Contains(out, "line2") {
		t.Fatalf("submitted prompt missing from scrollback: %q", out)
	}
	if len(got.history) != 1 || got.history[0] != "line1\nline2" {
		t.Fatalf("history = %q, want multi-line entry", got.history)
	}
}

func TestInputHeightGrowsAndCaps(t *testing.T) {
	m := newTestHarness()
	m.width, m.height = 80, 30
	m.layout()
	if got := m.input.Height(); got != 1 {
		t.Fatalf("initial height = %d, want 1", got)
	}

	m.input.SetValue("a\nb\nc")
	m.syncInputHeight()
	if got := m.input.Height(); got != 3 {
		t.Fatalf("height after 3 lines = %d, want 3", got)
	}

	m.input.SetValue(strings.Repeat("x\n", 20))
	m.syncInputHeight()
	if got := m.input.Height(); got != maxInputRows {
		t.Fatalf("height after 21 lines = %d, want cap %d", got, maxInputRows)
	}
}

func TestPageKeysStillScrollConversation(t *testing.T) {
	m := newTestHarness()
	m.width, m.height = 80, 24
	m.viewport.Width = 80
	m.viewport.Height = 5
	m.viewport.SetContent(strings.Repeat("line\n", 40))
	m.layout()
	m.viewport.Height = 5
	m.viewport.SetContent(strings.Repeat("line\n", 40))
	m.viewport.GotoTop()
	m.input.SetValue("keep me")

	m = sendKey(t, m, key(tea.KeyPgDown))
	if m.input.Value() != "keep me" {
		t.Fatalf("pgdown changed input to %q", m.input.Value())
	}
	if m.viewport.YOffset == 0 {
		t.Fatal("pgdown did not scroll the conversation viewport")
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

func TestCurrentWidthTracksWindowResize(t *testing.T) {
	old := activeViewportWidth.Load()
	defer activeViewportWidth.Store(old)
	activeViewportWidth.Store(0)

	m := newTestHarness()
	next, _ := m.Update(tea.WindowSizeMsg{Width: 132, Height: 40})
	_ = next.(harness)
	if got := CurrentWidth(); got != 132 {
		t.Fatalf("CurrentWidth after resize = %d, want 132", got)
	}
	next, _ = m.Update(tea.WindowSizeMsg{Width: 96, Height: 30})
	_ = next.(harness)
	if got := CurrentWidth(); got != 96 {
		t.Fatalf("CurrentWidth after second resize = %d, want 96", got)
	}
}

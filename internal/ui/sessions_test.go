package ui

import (
	"errors"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/hmpippo/building-my-own-coding-agent/internal/api"
	"github.com/hmpippo/building-my-own-coding-agent/internal/session"
)

func testSummaries() []session.Summary {
	now := time.Now()
	return []session.Summary{
		{
			ID: "ses_aaa", Title: "First session", Provider: "anthropic", Model: "m1",
			MessageCount: 4, UpdatedAt: now.Add(-time.Minute), CreatedAt: now.Add(-time.Hour),
		},
		{
			ID: "ses_bbb", Title: "Second session", Provider: "openai", Model: "gpt-5",
			MessageCount: 9, UpdatedAt: now.Add(-2 * time.Hour), CreatedAt: now.Add(-3 * time.Hour),
		},
	}
}

// openPicker drives the open → list round trip and returns the harness with
// the modal populated.
func openPicker(t *testing.T, m harness) harness {
	t.Helper()
	next, cmd := m.Update(SessionsOpenMsg{})
	m = next.(harness)
	if !m.sessionsOpen || cmd == nil {
		t.Fatalf("SessionsOpenMsg did not open picker (open=%v cmd=%v)", m.sessionsOpen, cmd)
	}
	next, _ = m.Update(cmd())
	m = next.(harness)
	if m.sessionBusy || (len(m.sessionList) == 0 && m.sessionErr == nil) {
		t.Fatalf("picker not populated: busy=%v list=%d err=%v", m.sessionBusy, len(m.sessionList), m.sessionErr)
	}
	return m
}

func TestSessionsPickerListsAndMarksCurrent(t *testing.T) {
	m := newTestHarness()
	m.width, m.height = 100, 30
	m.layout()
	m.sessionHooks = SessionHooks{
		ActiveID: func() string { return "ses_aaa" },
		List:     func() ([]session.Summary, error) { return testSummaries(), nil },
	}
	m = openPicker(t, m)

	view := m.View()
	if !strings.Contains(view, "First session") || !strings.Contains(view, "Second session") {
		t.Fatalf("picker view missing titles:\n%s", view)
	}
	if !strings.Contains(view, "● First session") {
		t.Fatalf("current session not marked:\n%s", view)
	}
	if !strings.Contains(view, "4 msgs") || !strings.Contains(view, "anthropic/m1") {
		t.Fatalf("picker view missing metadata:\n%s", view)
	}
}

func TestSessionsPickerEscCloses(t *testing.T) {
	m := newTestHarness()
	m.sessionHooks = SessionHooks{
		List: func() ([]session.Summary, error) { return testSummaries(), nil },
	}
	m = openPicker(t, m)
	m = sendKey(t, m, key(tea.KeyEsc))
	if m.sessionsOpen {
		t.Fatal("esc did not close picker")
	}
}

func TestSessionsPickerEnterOnCurrentIsNoop(t *testing.T) {
	resumed := false
	m := newTestHarness()
	m.sessionHooks = SessionHooks{
		ActiveID: func() string { return "ses_aaa" },
		List:     func() ([]session.Summary, error) { return testSummaries(), nil },
		Resume: func(id string) (SessionSwitch, error) {
			resumed = true
			return SessionSwitch{}, nil
		},
	}
	m = openPicker(t, m)
	next, cmd := m.Update(key(tea.KeyEnter))
	m = next.(harness)
	if m.sessionsOpen {
		t.Fatal("enter on current session should close picker")
	}
	if cmd != nil || resumed {
		t.Fatal("enter on current session must not invoke Resume")
	}
}

func TestSessionsPickerResumeResetsScrollback(t *testing.T) {
	var gotID string
	summary := session.Summary{
		ID: "ses_bbb", Title: "Second session", MessageCount: 2,
		Usage:     api.Usage{InputTokens: 250, OutputTokens: 12, CacheReadTokens: 100},
		CostUSD:   0.005,
		CostKnown: true,
	}
	m := newTestHarness()
	m.width, m.height = 100, 30
	m.layout()
	m.output.WriteString("old scrollback that should disappear\n")
	m.sessionHooks = SessionHooks{
		ActiveID: func() string { return "ses_aaa" },
		List:     func() ([]session.Summary, error) { return testSummaries(), nil },
		Resume: func(id string) (SessionSwitch, error) {
			gotID = id
			return SessionSwitch{
				Snapshot: session.Snapshot{
					Summary: summary,
					Messages: []api.Message{
						{Role: api.RoleUser, Content: []api.Block{{Type: api.BlockText, Text: "continued question"}}},
						{Role: api.RoleAssistant, Content: []api.Block{{Type: api.BlockText, Text: "continued answer"}}},
					},
					TurnUsages: []session.TurnUsage{{
						Usage:     api.Usage{InputTokens: 250, OutputTokens: 12, CacheReadTokens: 100},
						CostUSD:   0.005,
						CostKnown: true,
					}},
				},
				Warning: "note: provider mismatch",
			}, nil
		},
	}
	m = openPicker(t, m)
	m = sendKey(t, m, key(tea.KeyDown))
	next, cmd := m.Update(key(tea.KeyEnter))
	m = next.(harness)
	if m.sessionsOpen {
		t.Fatal("picker should close once a session is chosen")
	}
	if cmd == nil {
		t.Fatal("enter on another session should return a resume command")
	}
	next, _ = m.Update(cmd())
	m = next.(harness)
	if gotID != "ses_bbb" {
		t.Fatalf("Resume called with %q, want ses_bbb", gotID)
	}
	out := m.output.String()
	if strings.Contains(out, "old scrollback") {
		t.Fatalf("old scrollback survived resume:\n%s", out)
	}
	for _, want := range []string{
		"provider mismatch",
		"continued question",
		"continued answer",
		"  250 in · 12 out · cache 100 in/0 out · ~$0.0050",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("resumed scrollback missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "session usage:") {
		t.Fatalf("resumed scrollback should not repeat session total (status line shows it):\n%s", out)
	}
	if strings.Contains(out, "resumed ses_bbb") {
		t.Fatalf("resumed scrollback should not render session lifecycle marker:\n%s", out)
	}
}

func TestSessionsPickerResumeErrorLeavesScrollback(t *testing.T) {
	m := newTestHarness()
	m.width, m.height = 100, 30
	m.layout()
	m.output.WriteString("existing scrollback\n")
	m.sessionHooks = SessionHooks{
		ActiveID: func() string { return "ses_aaa" },
		List:     func() ([]session.Summary, error) { return testSummaries(), nil },
		Resume: func(id string) (SessionSwitch, error) {
			return SessionSwitch{}, errors.New("boom")
		},
	}
	m = openPicker(t, m)
	m = sendKey(t, m, key(tea.KeyDown))
	next, cmd := m.Update(key(tea.KeyEnter))
	m = next.(harness)
	next, _ = m.Update(cmd())
	m = next.(harness)
	out := m.output.String()
	if !strings.Contains(out, "existing scrollback") || !strings.Contains(out, "resume: boom") {
		t.Fatalf("resume error should append, not erase:\n%s", out)
	}
}

func TestNewSessionMsgResetsScrollback(t *testing.T) {
	m := newTestHarness()
	m.width, m.height = 100, 30
	m.layout()
	m.output.WriteString("old conversation\n")
	next, _ := m.Update(NewSessionMsg{})
	m = next.(harness)
	out := m.output.String()
	if strings.Contains(out, "old conversation") {
		t.Fatalf("/new did not clear scrollback:\n%s", out)
	}
	if !strings.Contains(out, "new session") {
		t.Fatalf("/new notice missing:\n%s", out)
	}
}

func TestSessionsPickerListErrorShown(t *testing.T) {
	m := newTestHarness()
	m.width, m.height = 100, 30
	m.layout()
	m.sessionHooks = SessionHooks{
		List: func() ([]session.Summary, error) { return nil, errors.New("disk on fire") },
	}
	m = openPicker(t, m)
	if view := m.View(); !strings.Contains(view, "disk on fire") {
		t.Fatalf("list error not shown in modal:\n%s", view)
	}
}

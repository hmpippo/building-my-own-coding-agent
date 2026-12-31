package ui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/hmpippo/building-my-own-coding-agent/internal/mention"
)

func writeTestFile(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func typeRunes(t *testing.T, m harness, s string) harness {
	t.Helper()
	for _, r := range s {
		m = sendKey(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
	return m
}

func mentionPaths(entries []mention.Entry) []string {
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = e.Path
	}
	return out
}

func TestMentionPickerOpensAndFilters(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, "README.md"))
	writeTestFile(t, filepath.Join(root, "main.go"))
	writeTestFile(t, filepath.Join(root, "internal", "debug", "debug.go"))
	t.Chdir(root)

	m := newTestHarness()
	m = typeRunes(t, m, "@")
	if !m.mentionOpen {
		t.Fatal("typing @ did not open the picker")
	}
	if got := mentionPaths(m.mentionEntries); len(got) == 0 {
		t.Fatal("picker opened with no candidates")
	}

	m = typeRunes(t, m, "debug")
	if m.mentionQuery != "debug" {
		t.Fatalf("query = %q, want debug", m.mentionQuery)
	}
	if len(m.mentionEntries) == 0 || m.mentionEntries[0].Path != "internal/debug" {
		t.Fatalf("filtered entries = %v, want internal/debug first", mentionPaths(m.mentionEntries))
	}

	// Deleting the query back to nothing closes the picker when the @ is
	// removed too.
	for i := 0; i < len("debug@"); i++ {
		m = sendKey(t, m, key(tea.KeyBackspace))
	}
	if m.mentionOpen {
		t.Fatalf("picker stayed open after input cleared: %q", m.input.Value())
	}
}

func TestMentionTabAcceptsFile(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, "README.md"))
	t.Chdir(root)

	m := newTestHarness()
	m = typeRunes(t, m, "@READ")
	if !m.mentionOpen {
		t.Fatal("picker did not open")
	}
	m = sendKey(t, m, key(tea.KeyTab))
	if got := m.input.Value(); got != "@README.md " {
		t.Fatalf("after tab input = %q, want @README.md ", got)
	}
	if m.mentionOpen {
		t.Fatal("picker should close after accepting a file")
	}
}

func TestMentionDirDrillsThenAcceptsFile(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, "sub", "file.txt"))
	t.Chdir(root)

	m := newTestHarness()
	m = typeRunes(t, m, "@su")
	if len(m.mentionEntries) == 0 || m.mentionEntries[0].Path != "sub" {
		t.Fatalf("entries = %v, want sub first", mentionPaths(m.mentionEntries))
	}

	// Enter on a directory inserts "@sub/" and keeps the picker open.
	m = sendKey(t, m, key(tea.KeyEnter))
	if got := m.input.Value(); got != "@sub/" {
		t.Fatalf("after accepting dir input = %q, want @sub/", got)
	}
	if !m.mentionOpen {
		t.Fatal("picker should stay open after accepting a directory")
	}
	if len(m.mentionEntries) == 0 || m.mentionEntries[0].Path != "sub/file.txt" {
		t.Fatalf("drilled entries = %v, want sub/file.txt", mentionPaths(m.mentionEntries))
	}

	m = sendKey(t, m, key(tea.KeyEnter))
	if got := m.input.Value(); got != "@sub/file.txt " {
		t.Fatalf("after accepting file input = %q, want @sub/file.txt ", got)
	}
	if m.mentionOpen {
		t.Fatal("picker should close after accepting a file")
	}
}

func TestMentionEscClosesPicker(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, "main.go"))
	t.Chdir(root)

	m := newTestHarness()
	m = typeRunes(t, m, "@ma")
	if !m.mentionOpen {
		t.Fatal("picker did not open")
	}
	m = sendKey(t, m, key(tea.KeyEsc))
	if m.mentionOpen {
		t.Fatal("esc did not close the picker")
	}
	if got := m.input.Value(); got != "@ma" {
		t.Fatalf("esc changed input to %q", got)
	}
}

func TestMentionAcceptsSpacedImageAndAnnotates(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, "my shot.png"))
	t.Chdir(root)

	m := newTestHarness()
	m = typeRunes(t, m, "@my")
	if !m.mentionOpen {
		t.Fatal("picker did not open")
	}
	m = sendKey(t, m, key(tea.KeyTab))
	if got, want := m.input.Value(), `@"my shot.png" `; got != want {
		t.Fatalf("input = %q, want %q", got, want)
	}
	expanded := expandMentions(m.input.Value())
	if !strings.Contains(expanded, `- my shot.png (image; call inspect_image with path "my shot.png")`) {
		t.Fatalf("expanded marker missing image annotation:\n%s", expanded)
	}
}

func TestPasteImagePathBecomesMention(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, "my shot.png"))
	t.Chdir(root)

	m := newTestHarness()
	abs := filepath.Join(root, "my shot.png")
	m = sendKey(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(abs), Paste: true})
	if got, want := m.input.Value(), mention.FormatRef(filepath.ToSlash(abs))+" "; got != want {
		t.Fatalf("pasted input = %q, want %q", got, want)
	}

	// Non-image pastes stay verbatim.
	m = newTestHarness()
	m = sendKey(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("just some code()"), Paste: true})
	if got := m.input.Value(); got != "just some code()" {
		t.Fatalf("non-image paste = %q, want unchanged", got)
	}
}

func TestMentionSubmitExpandsAndEchoesRaw(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, "README.md"))
	t.Chdir(root)

	var got string
	m := newHarness(func(_ context.Context, input string) error {
		got = input
		return nil
	}, nil, nil, "")
	m.history, m.histIdx = nil, -1
	m.input.SetValue("@README.md summarize this")

	model, cmd := m.Update(key(tea.KeyEnter))
	next := model.(harness)
	if next.state != stateRunning {
		t.Fatalf("state = %v, want stateRunning", next.state)
	}
	runBatchCmds(cmd)

	wantPrefix := "Referenced paths:\n- README.md (file)\n\n@README.md summarize this"
	if got != wantPrefix {
		t.Fatalf("runner input =\n%q\nwant\n%q", got, wantPrefix)
	}
	if !strings.Contains(next.output.String(), "@README.md summarize this") {
		t.Fatalf("scrollback should echo raw @path text, got %q", next.output.String())
	}
	if len(next.history) == 0 || next.history[len(next.history)-1] != "@README.md summarize this" {
		t.Fatalf("history = %v, want raw @path text", next.history)
	}
}

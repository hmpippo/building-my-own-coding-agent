package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/hmpippo/building-my-own-coding-agent/internal/agent"
	"github.com/hmpippo/building-my-own-coding-agent/internal/api"
	"github.com/hmpippo/building-my-own-coding-agent/internal/memory"
	"github.com/hmpippo/building-my-own-coding-agent/internal/provider"
	"github.com/hmpippo/building-my-own-coding-agent/internal/skill"
)

// testDoc exercises every block kind so a round-trip failure points at the
// persisted shape rather than at the command bodies.
func testDoc() conversationDoc {
	return conversationDoc{
		Version:  conversationVersion,
		Provider: "anthropic",
		Model:    "claude-sonnet-4-6",
		Messages: []api.Message{
			{Role: api.RoleUser, Content: []api.Block{{Type: api.BlockText, Text: "list the files"}}},
			{Role: api.RoleAssistant, Content: []api.Block{
				{Type: api.BlockText, Text: "on it"},
				{Type: api.BlockToolUse, ToolUseID: "t1", ToolName: "bash", ToolInput: `{"cmd":"ls"}`},
			}},
			{Role: api.RoleUser, Content: []api.Block{
				{Type: api.BlockToolResult, ToolUseID: "t1", ToolResult: "main.go"},
			}},
		},
	}
}

func TestSaveLoadConversationRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "conversation.json")
	want := testDoc()

	if err := saveConversation(path, want); err != nil {
		t.Fatalf("saveConversation: %v", err)
	}
	got, err := loadConversation(path)
	if err != nil {
		t.Fatalf("loadConversation: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("round-trip mismatch\n got: %+v\nwant: %+v", got, want)
	}

	// Guard the on-disk shape, not just symmetry: someone hand-editing the
	// file should see snake_case keys.
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"tool_use_id": "t1"`, `"saved_at"`, `"messages"`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("saved file missing %s\nfull:\n%s", want, raw)
		}
	}
}

func TestLoadConversationRejectsBadFiles(t *testing.T) {
	dir := t.TempDir()

	missing := filepath.Join(dir, "nope.json")
	if _, err := loadConversation(missing); err == nil {
		t.Error("missing file should error")
	}

	garbage := filepath.Join(dir, "garbage.json")
	if err := os.WriteFile(garbage, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadConversation(garbage); err == nil {
		t.Error("malformed JSON should error")
	}

	empty := filepath.Join(dir, "empty.json")
	if err := saveConversation(empty, conversationDoc{Version: conversationVersion}); err != nil {
		t.Fatal(err)
	}
	if _, err := loadConversation(empty); err == nil {
		t.Error("a file with no messages should error")
	}

	future := filepath.Join(dir, "future.json")
	doc := testDoc()
	doc.Version = conversationVersion + 1
	if err := saveConversation(future, doc); err != nil {
		t.Fatal(err)
	}
	if _, err := loadConversation(future); err == nil {
		t.Error("a newer file version should error")
	}
}

func TestHelpCommandAndCompletionCatalog(t *testing.T) {
	if _, ok := commands["help"]; !ok {
		t.Error("/help command not registered")
	}
	if _, ok := commands["h"]; ok {
		t.Error("/h should be replaced by /help")
	}
	var foundHelp, foundH bool
	for _, c := range slashCommandCatalog() {
		switch c.Name {
		case "help":
			foundHelp = c.Description != ""
		case "h":
			foundH = true
		}
	}
	if !foundHelp {
		t.Error("/help missing from slash completion catalog")
	}
	if foundH {
		t.Error("/h still present in slash completion catalog")
	}
}

func TestSessionCommandsRegistered(t *testing.T) {
	if _, ok := commands["sessions"]; !ok {
		t.Error("/sessions command not registered")
	}
	if _, ok := commands["new"]; !ok {
		t.Error("/new command not registered")
	}
	if _, ok := commands["clear"]; ok {
		t.Error("/clear should be replaced by /new")
	}
}

func TestCommandOutputModalHeuristic(t *testing.T) {
	cases := []struct {
		name string
		text string
		want bool
	}{
		{"one line", "verbose: on\n", false},
		{"two short lines", "provider: openai\nwarning: key not set\n", false},
		{"three lines", "line one\nline two\nline three\n", true},
		{"one long line", strings.Repeat("x", inlineMaxBytes+1) + "\n", true},
	}
	for _, tc := range cases {
		if got := commandOutputShouldOpenModal(tc.text); got != tc.want {
			t.Errorf("%s: commandOutputShouldOpenModal = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// withSkills swaps the package-level skill registry for one built from a temp
// root, restoring the original when the test ends.
func withSkills(t *testing.T, files map[string]string) {
	t.Helper()
	root := t.TempDir()
	for rel, content := range files {
		path := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	reg, warnings := skill.Load(root)
	if len(warnings) != 0 {
		t.Fatalf("unexpected skill warnings: %v", warnings)
	}
	old := skill.Default
	skill.Default = reg
	t.Cleanup(func() { skill.Default = old })
}

func TestSkillsCommandListsAndReportsEmpty(t *testing.T) {
	if _, ok := commands["skills"]; !ok {
		t.Fatal("/skills command not registered")
	}

	withSkills(t, nil)
	var buf bytes.Buffer
	cmdSkills("", &buf)
	if !strings.Contains(buf.String(), "no skills installed") {
		t.Errorf("empty state output = %q", buf.String())
	}

	withSkills(t, map[string]string{
		"deploy/SKILL.md": "---\nname: deploy\ndescription: Use when shipping.\n---\nbody",
	})
	buf.Reset()
	cmdSkills("", &buf)
	out := buf.String()
	for _, want := range []string{"deploy", "Use when shipping.", "SKILL.md"} {
		if !strings.Contains(out, want) {
			t.Errorf("/skills output missing %q:\n%s", want, out)
		}
	}
}

func TestContextCommandIncludesSkillsCatalog(t *testing.T) {
	withSkills(t, map[string]string{
		"deploy/SKILL.md": "---\nname: deploy\ndescription: Use when shipping.\n---\nbody",
	})
	var buf bytes.Buffer
	cmdContext("", &buf)
	out := buf.String()
	if !strings.Contains(out, "# Skills") || !strings.Contains(out, "`deploy`") {
		t.Errorf("/context output should include the skills catalog:\n%s", out)
	}
}

// fixedPreamble is a memory.Store that only answers Preamble; the other
// methods stay no-ops because /context never calls them.
type fixedPreamble string

func (fixedPreamble) Save(context.Context, memory.Entry) error { return nil }
func (fixedPreamble) Recall(context.Context, string, int) ([]memory.Entry, error) {
	return nil, nil
}
func (p fixedPreamble) Preamble(context.Context) (string, error) { return string(p), nil }

func TestContextCommandIncludesMemoryPreamble(t *testing.T) {
	withSkills(t, map[string]string{
		"deploy/SKILL.md": "---\nname: deploy\ndescription: Use when shipping.\n---\nbody",
	})
	old := memory.Default
	memory.Default = fixedPreamble("\n\n# Recent sessions (most recent first)\n\n- 2027-01-01 (bugfix): fixed the parser\n")
	t.Cleanup(func() { memory.Default = old })

	var buf bytes.Buffer
	cmdContext("", &buf)
	out := buf.String()
	if !strings.Contains(out, "fixed the parser") {
		t.Errorf("/context output should include the memory preamble:\n%s", out)
	}
	pre := strings.Index(out, "# Recent sessions")
	cat := strings.Index(out, "# Skills")
	if pre < 0 || cat < 0 || pre > cat {
		t.Errorf("/context should print the memory preamble before the skills catalog:\n%s", out)
	}
}

func TestResolveConversationPath(t *testing.T) {
	if got := resolveConversationPath(""); got != conversationDefault {
		t.Errorf("empty arg = %q, want default %q", got, conversationDefault)
	}
	if got := resolveConversationPath("./sessions/../demo.json"); got != "demo.json" {
		t.Errorf("explicit arg = %q, want cleaned demo.json", got)
	}
}

func TestConnectCommandHeadlessAndRegistered(t *testing.T) {
	if _, ok := commands["connect"]; !ok {
		t.Fatal("/connect command not registered")
	}
	store := withCredentials(t)
	if err := store.Set("openai", "sk-test"); err != nil {
		t.Fatal(err)
	}
	oldProgram := activeProgram
	activeProgram = nil
	t.Cleanup(func() { activeProgram = oldProgram })

	var buf bytes.Buffer
	cmdConnect("", &buf)
	out := buf.String()
	for _, want := range []string{"anthropic", "not configured", "openai", "configured", "openrouter"} {
		if !strings.Contains(out, want) {
			t.Errorf("/connect headless output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "mlx") {
		t.Errorf("/connect headless output should exclude keyless mlx:\n%s", out)
	}

	buf.Reset()
	cmdConnect("mlx", &buf)
	if !strings.Contains(buf.String(), "needs no API key") {
		t.Errorf("/connect mlx output = %q", buf.String())
	}
	buf.Reset()
	cmdConnect("bogus", &buf)
	if !strings.Contains(buf.String(), "unknown provider") {
		t.Errorf("/connect bogus output = %q", buf.String())
	}
}

func TestProviderAndModelCommandsFallbackToTextWithoutProgram(t *testing.T) {
	oldAgent, oldProgram := rootAgent, activeProgram
	activeProgram = nil
	rootAgent = agent.New(&provider.MockProvider{ModelName: "gpt-5"}, "", nil)
	t.Cleanup(func() {
		rootAgent, activeProgram = oldAgent, oldProgram
	})

	var buf bytes.Buffer
	cmdProvider("", &buf)
	out := buf.String()
	for _, want := range []string{"choices:", "anthropic", "mlx", "usage: /provider"} {
		if !strings.Contains(out, want) {
			t.Errorf("/provider fallback missing %q:\n%s", want, out)
		}
	}

	buf.Reset()
	cmdModel("", &buf)
	out = buf.String()
	if !strings.Contains(out, "current:") || !strings.Contains(out, "or pass any model id") {
		t.Errorf("/model fallback output unexpected:\n%s", out)
	}
}

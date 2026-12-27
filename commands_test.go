package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/hmpippo/building-my-own-coding-agent/internal/api"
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

func TestResolveConversationPath(t *testing.T) {
	if got := resolveConversationPath(""); got != conversationDefault {
		t.Errorf("empty arg = %q, want default %q", got, conversationDefault)
	}
	if got := resolveConversationPath("./sessions/../demo.json"); got != "demo.json" {
		t.Errorf("explicit arg = %q, want cleaned demo.json", got)
	}
}

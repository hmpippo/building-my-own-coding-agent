package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestWorkspaceLocationNonRepo(t *testing.T) {
	dir := t.TempDir()
	loc := NewWorkspaceLocation(dir, "")
	if loc.Branch != "" {
		t.Fatalf("branch = %q, want empty outside a repo", loc.Branch)
	}
	if got := loc.label(false); strings.Contains(got, ":") {
		t.Fatalf("label = %q, want no branch suffix", got)
	}
}

func TestWorkspaceLocationBranch(t *testing.T) {
	repo := t.TempDir()
	writeFile(t, filepath.Join(repo, ".git", "HEAD"), "ref: refs/heads/feature/x\n")
	nested := filepath.Join(repo, "a", "b")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}

	if got := NewWorkspaceLocation(nested, "").Branch; got != "feature/x" {
		t.Fatalf("branch = %q, want feature/x", got)
	}
}

func TestWorkspaceLocationDetachedHEAD(t *testing.T) {
	repo := t.TempDir()
	writeFile(t, filepath.Join(repo, ".git", "HEAD"), "0123456789abcdef0123456789abcdef01234567\n")
	if got := NewWorkspaceLocation(repo, "").Branch; got != "0123456" {
		t.Fatalf("branch = %q, want abbreviated sha", got)
	}
}

func TestWorkspaceLocationGitFileWorktree(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "worktree")
	realGit := filepath.Join(root, "gitdir")
	writeFile(t, filepath.Join(repo, ".git"), "gitdir: ../gitdir\n")
	writeFile(t, filepath.Join(realGit, "HEAD"), "ref: refs/heads/wt\n")

	if got := NewWorkspaceLocation(repo, "").Branch; got != "wt" {
		t.Fatalf("branch = %q, want wt from worktree .git file", got)
	}
}

func TestWorkspaceLocationDisplayAndCompact(t *testing.T) {
	home := "/Users/sasha"
	loc := WorkspaceLocation{
		Cwd:    "/Users/sasha/projects/my-project",
		Home:   home,
		Branch: "main",
	}
	if got := loc.displayPath(); got != "~/projects/my-project" {
		t.Fatalf("displayPath = %q", got)
	}
	if got := loc.compactPath(); got != "~/…/my-project" {
		t.Fatalf("compactPath = %q", got)
	}
	if got := NewWorkspaceLocation(home, home).displayPath(); got != "~" {
		t.Fatalf("home displayPath = %q, want ~", got)
	}
	if got := NewWorkspaceLocation("/tmp/other", home).displayPath(); got != "/tmp/other" {
		t.Fatalf("outside-home displayPath = %q", got)
	}
}

func TestComposeStatusLineFitsWidth(t *testing.T) {
	m := newHarness(nil, nil, nil, "")
	m.width = 70
	m.location = WorkspaceLocation{
		Cwd:    "/Users/sasha/projects/my-project",
		Home:   "/Users/sasha",
		Branch: "main",
	}
	line := m.composeStatusLine("  idle status")
	if w := lipgloss.Width(line); w != 70 {
		t.Fatalf("width = %d, want 70: %q", w, line)
	}
	if !strings.HasPrefix(line, "  idle status") {
		t.Fatalf("left status shifted: %q", line)
	}
	for _, want := range []string{"~/projects/my-project", "main"} {
		if !strings.Contains(line, want) {
			t.Fatalf("line missing %q: %q", want, line)
		}
	}
	if !strings.HasSuffix(line, strings.Repeat(" ", statusRightMargin)) {
		t.Fatalf("line lacks right margin: %q", line)
	}
}

func TestComposeStatusLineDegradesWithWidth(t *testing.T) {
	m := newHarness(nil, nil, nil, "")
	m.location = WorkspaceLocation{
		Cwd:    "/Users/sasha/projects/my-project",
		Home:   "/Users/sasha",
		Branch: "main",
	}
	left := "  x"

	// Compact path + branch fits, full path doesn't.
	m.width = 28
	line := m.composeStatusLine(left)
	if w := lipgloss.Width(line); w > 28 {
		t.Fatalf("width = %d > 28: %q", w, line)
	}
	if !strings.Contains(line, "~/…/my-project") || !strings.Contains(line, "main") {
		t.Fatalf("want compact path with branch, got %q", line)
	}
	if strings.Contains(line, "projects/my-project") {
		t.Fatalf("full path should have compacted: %q", line)
	}

	// Room for compact path only (21 cols available after left and margins).
	m.width = 23
	line = m.composeStatusLine(left)
	if w := lipgloss.Width(line); w > 23 {
		t.Fatalf("width = %d > 23: %q", w, line)
	}
	if !strings.Contains(line, "~/…/my-project") || strings.Contains(line, "main") {
		t.Fatalf("want compact path without branch, got %q", line)
	}

	// Too narrow for even the compact path: label disappears completely.
	m.width = 15
	if got := m.composeStatusLine(left); got != left {
		t.Fatalf("narrow status = %q, want bare left %q", got, left)
	}
}

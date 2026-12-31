package ui

import (
	"os"
	"path/filepath"
	"strings"
)

// WorkspaceLocation is the cwd/branch pair shown on the right side of the
// status line. It is computed once at startup: changing branch means
// restarting the harness.
type WorkspaceLocation struct {
	Cwd    string
	Home   string
	Branch string
}

// NewWorkspaceLocation snapshots the working directory and its git branch
// (empty when cwd isn't inside a repository).
func NewWorkspaceLocation(cwd, home string) WorkspaceLocation {
	return WorkspaceLocation{Cwd: cwd, Home: home, Branch: gitBranch(cwd)}
}

// gitBranch finds the nearest .git entry walking up from dir and reads HEAD.
// Both a .git directory and a .git file (worktrees/submodules) are handled.
func gitBranch(dir string) string {
	if dir == "" {
		return ""
	}
	dir = filepath.Clean(dir)
	for {
		gitPath := filepath.Join(dir, ".git")
		info, err := os.Stat(gitPath)
		if err == nil {
			gitDir := gitPath
			if !info.IsDir() {
				gitDir = resolveGitDir(gitPath)
				if gitDir == "" {
					return ""
				}
			}
			return branchFromHEAD(filepath.Join(gitDir, "HEAD"))
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// resolveGitDir reads a `.git` file ("gitdir: <path>") and resolves the
// target relative to the file's directory.
func resolveGitDir(gitFile string) string {
	data, err := os.ReadFile(gitFile)
	if err != nil {
		return ""
	}
	rest, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir:")
	if !ok {
		return ""
	}
	target := strings.TrimSpace(rest)
	if target == "" {
		return ""
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(filepath.Dir(gitFile), target)
	}
	return target
}

// branchFromHEAD parses a HEAD file: symbolic refs yield the branch name
// (refs/heads/ stripped), detached HEADs the abbreviated commit hash.
func branchFromHEAD(headPath string) string {
	data, err := os.ReadFile(headPath)
	if err != nil {
		return ""
	}
	head := strings.TrimSpace(string(data))
	if ref, ok := strings.CutPrefix(head, "ref:"); ok {
		ref = strings.TrimSpace(ref)
		if name, ok := strings.CutPrefix(ref, "refs/heads/"); ok {
			return name
		}
		if i := strings.LastIndex(ref, "/"); i >= 0 && i+1 < len(ref) {
			return ref[i+1:]
		}
		return ref
	}
	if len(head) > 7 {
		return head[:7]
	}
	return head
}

// displayPath shows cwd with the home prefix collapsed to "~".
func (l WorkspaceLocation) displayPath() string {
	if l.Cwd == "" {
		return ""
	}
	cwd := filepath.Clean(l.Cwd)
	if l.Home == "" {
		return cwd
	}
	home := filepath.Clean(l.Home)
	if cwd == home {
		return "~"
	}
	rel, err := filepath.Rel(home, cwd)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return cwd
	}
	return filepath.Join("~", rel)
}

// compactPath keeps only the leading "~" (if any) and the final directory,
// e.g. "~/projects/byo-coding-agent" → "~/…/byo-coding-agent".
func (l WorkspaceLocation) compactPath() string {
	full := l.displayPath()
	if full == "" {
		return ""
	}
	base := filepath.Base(full)
	if full == base || full == "~" || full == "/" {
		return full
	}
	if strings.HasPrefix(full, "~"+string(filepath.Separator)) {
		return filepath.Join("~", "…", base)
	}
	return "…/" + base
}

// label returns the styled "path:branch" text, or "" when there's no path.
func (l WorkspaceLocation) label(compacted bool) string {
	p := l.displayPath()
	if compacted {
		p = l.compactPath()
	}
	if p == "" {
		return ""
	}
	out := Dimmed(p)
	if l.Branch != "" {
		out += Dimmed(":") + Cyan(l.Branch)
	}
	return out
}

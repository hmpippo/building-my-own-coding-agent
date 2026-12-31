package mention

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTokenAt(t *testing.T) {
	cases := []struct {
		name   string
		text   string
		cursor int
		start  int
		query  string
		ok     bool
	}{
		{"bare at", "@", 1, 0, "", true},
		{"at after space", "hi @int", 7, 3, "int", true},
		{"cursor mid token", "hi @foo bar", 7, 3, "foo", true},
		{"email does not trigger", "me@example.com", 15, 0, "", false},
		{"at mid word", "foo@bar", 7, 0, "", false},
		{"no token", "hello", 5, 0, "", false},
		{"after newline", "line\n@x", 7, 5, "x", true},
		{"second at in token ignored", "@a@b", 4, 0, "a@b", true},
		{"cursor out of range", "@x", -1, 0, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			start, query, ok := TokenAt(tc.text, tc.cursor)
			if start != tc.start || query != tc.query || ok != tc.ok {
				t.Fatalf("TokenAt(%q, %d) = (%d, %q, %v), want (%d, %q, %v)",
					tc.text, tc.cursor, start, query, ok, tc.start, tc.query, tc.ok)
			}
		})
	}
}

func TestParse(t *testing.T) {
	text := "look @internal/debug/debug.go and\n@README.md plus me@example.com"
	got := Parse(text)
	want := []string{"internal/debug/debug.go", "README.md"}
	if len(got) != len(want) {
		t.Fatalf("Parse = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("Parse[%d] = %q, want %q", i, got[i], want[i])
		}
	}
	if refs := Parse("no refs here @ alone"); len(refs) != 0 {
		t.Fatalf("Parse with bare @ = %v, want none", refs)
	}
}

func writeFile(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func fixtureTree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for _, p := range []string{
		"README.md",
		"main.go",
		"internal/debug/debug.go",
		"internal/ui/program.go",
		"node_modules/pkg/index.js",
		".git/config",
		".env",
	} {
		writeFile(t, filepath.Join(root, filepath.FromSlash(p)))
	}
	return root
}

func paths(entries []Entry) []string {
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = e.Path
	}
	return out
}

func TestCandidatesMatchesSegments(t *testing.T) {
	root := fixtureTree(t)
	idx := Build(root, false)

	got := paths(idx.Candidates("deb", 20))
	found := false
	for _, p := range got {
		if p == "internal/debug/debug.go" {
			found = true
		}
	}
	if !found {
		t.Fatalf("Candidates(deb) = %v, want internal/debug/debug.go", got)
	}

	got = paths(idx.Candidates("ui/pro", 20))
	if len(got) == 0 || got[0] != "internal/ui/program.go" {
		t.Fatalf("Candidates(ui/pro) = %v, want internal/ui/program.go first", got)
	}
}

func TestCandidatesPrunesNoiseButStatEscapeHatch(t *testing.T) {
	root := fixtureTree(t)
	idx := Build(root, false)

	// Noise and hidden paths never show up in ordinary results.
	for _, p := range paths(idx.Candidates("", 50)) {
		if strings.HasPrefix(p, "node_modules") || strings.HasPrefix(p, ".git") || p == ".env" {
			t.Fatalf("normal index leaked %q", p)
		}
	}

	// But typing an existing path under a pruned dir still offers it.
	got := paths(idx.Candidates("node_modules/pkg/index.js", 5))
	if len(got) == 0 || got[0] != "node_modules/pkg/index.js" {
		t.Fatalf("stat escape hatch = %v, want node_modules/pkg/index.js", got)
	}
}

func TestCandidatesHiddenIndex(t *testing.T) {
	root := fixtureTree(t)
	idx := Build(root, true)
	got := paths(idx.Candidates(".env", 5))
	if len(got) == 0 || got[0] != ".env" {
		t.Fatalf("hidden Candidates(.env) = %v, want .env", got)
	}
}

func TestCandidatesTrailingSlashDrills(t *testing.T) {
	root := fixtureTree(t)
	idx := Build(root, false)
	got := paths(idx.Candidates("internal/", 20))
	if len(got) == 0 {
		t.Fatal("Candidates(internal/) returned nothing")
	}
	for _, p := range got {
		if !strings.HasPrefix(p, "internal/") {
			t.Fatalf("Candidates(internal/) returned %q outside the dir", p)
		}
	}
	// Shallowest entries come first so accepting a dir shows its children.
	if !strings.Contains(got[0], "internal/debug") {
		t.Fatalf("Candidates(internal/) order = %v, want shallow children first", got)
	}
}

func TestExpand(t *testing.T) {
	root := fixtureTree(t)
	text := "check @README.md and @internal/debug/ and @missing.txt"
	got := Expand(text, []string{"README.md", "internal/debug/", "missing.txt", "README.md"}, root)
	wantPrefix := "Referenced paths:\n" +
		"- README.md (file)\n" +
		"- internal/debug/ (directory; list with the bash tool if needed)\n" +
		"- missing.txt\n\n" +
		text
	if got != wantPrefix {
		t.Fatalf("Expand =\n%s\nwant\n%s", got, wantPrefix)
	}
	if same := Expand(text, nil, root); same != text {
		t.Fatalf("Expand with no refs changed text: %q", same)
	}
}

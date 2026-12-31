package mention

import (
	"net/url"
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

func TestTokenAtQuoted(t *testing.T) {
	text := `see @"my pic.png" now`
	start, query, ok := TokenAt(text, strings.Index(text, "pic"))
	if !ok || start != 4 || query != "my " {
		t.Fatalf("TokenAt mid quote = (%d, %q, %v), want (4, %q, true)", start, query, ok, "my ")
	}
	end := strings.Index(text, `" now`) + 1 // cursor right after the closing quote
	start, query, ok = TokenAt(text, end)
	if !ok || start != 4 || query != "my pic.png" {
		t.Fatalf("TokenAt end quote = (%d, %q, %v), want (4, %q, true)", start, query, ok, "my pic.png")
	}
	if _, _, ok := TokenAt(text, end+1); ok {
		t.Fatal("TokenAt in trailing space should not match")
	}
}

func TestParseQuotedAndEscaped(t *testing.T) {
	text := `look @"my pic.png" and @my\ other.png plus @README.md`
	got := Parse(text)
	want := []string{"my pic.png", "my other.png", "README.md"}
	if len(got) != len(want) {
		t.Fatalf("Parse = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("Parse[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestFormatRefRoundTrip(t *testing.T) {
	for _, p := range []string{"shot.png", "dir with space/shot.png", `weird"name.png`} {
		ref := FormatRef(p)
		if strings.Contains(p, " ") && !strings.HasPrefix(ref, `@"`) {
			t.Fatalf("FormatRef(%q) = %q, want quoted", p, ref)
		}
		got := Parse("see " + ref)
		if len(got) != 1 || got[0] != p {
			t.Fatalf("Parse(FormatRef(%q)) = %v, want [%q]", p, got, p)
		}
	}
}

func TestExpandImageAnnotation(t *testing.T) {
	root := fixtureTree(t)
	writeFile(t, filepath.Join(root, "shot.png"))
	writeFile(t, filepath.Join(root, "dir with space", "pic.jpg"))
	got := Expand("look", []string{"shot.png", "dir with space/pic.jpg"}, root)
	if !strings.Contains(got, `- shot.png (image; call inspect_image with path "shot.png")`) {
		t.Fatalf("Expand missing image annotation:\n%s", got)
	}
	if !strings.Contains(got, `- dir with space/pic.jpg (image; call inspect_image with path "dir with space/pic.jpg")`) {
		t.Fatalf("Expand missing spaced image annotation:\n%s", got)
	}

	// Absolute image paths work too.
	abs := filepath.Join(root, "shot.png")
	got = Expand("look", []string{abs}, root)
	if !strings.Contains(got, `- `+filepath.ToSlash(abs)+` (image; call inspect_image with path "`+filepath.ToSlash(abs)+`")`) {
		t.Fatalf("Expand absolute image path:\n%s", got)
	}
}

func TestCleanRef(t *testing.T) {
	cases := map[string]string{
		"shot.png":            "shot.png",
		"@shot.png":           "shot.png",
		"  @shot.png  ":       "shot.png",
		`@"my shot.png"`:      "my shot.png",
		`@my\ shot.png`:       "my shot.png",
		`"my shot.png"`:       "my shot.png",
		`@dir\ with\ x/a.png`: "dir with x/a.png",
	}
	for in, want := range cases {
		if got := CleanRef(in); got != want {
			t.Errorf("CleanRef(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNormalizePastedImagePaths(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "shot.png"))
	writeFile(t, filepath.Join(root, "other.jpg"))
	writeFile(t, filepath.Join(root, "dir with space", "pic.png"))
	writeFile(t, filepath.Join(root, "notes.txt"))
	abs := filepath.Join(root, "shot.png")

	cases := []struct {
		name string
		in   string
		want string
		ok   bool
	}{
		{"absolute path", abs, FormatRef(filepath.ToSlash(abs)) + " ", true},
		{"already quoted", `"dir with space/pic.png"`, FormatRef("dir with space/pic.png") + " ", true},
		{"backslash escaped", `dir\ with\ space/pic.png`, FormatRef("dir with space/pic.png") + " ", true},
		{"already mention", "@shot.png", "@shot.png ", true},
		{"file uri", (&url.URL{Scheme: "file", Path: abs}).String(), FormatRef(filepath.ToSlash(abs)) + " ", true},
		{"multiple lines", "shot.png\nother.jpg\n", "@shot.png @other.jpg ", true},
		{"prose untouched", "look at shot.png", "", false},
		{"non-image untouched", "notes.txt", "", false},
		{"missing image untouched", "missing.png", "", false},
		{"empty", "  \n", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := NormalizePastedImagePaths(tc.in, root)
			if ok != tc.ok || got != tc.want {
				t.Fatalf("NormalizePastedImagePaths(%q) = (%q, %v), want (%q, %v)", tc.in, got, ok, tc.want, tc.ok)
			}
		})
	}
}

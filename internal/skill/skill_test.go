package skill

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeSkill(t *testing.T, root, dir, content string) string {
	t.Helper()
	d := filepath.Join(root, dir)
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(d, "SKILL.md")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadParsesAndSortsSkills(t *testing.T) {
	root := t.TempDir()
	writeSkill(t, root, "zeta", "---\nname: zeta\ndescription: Use when testing zeta.\n---\n\n# Zeta\n\nDo the zeta thing.\n")
	writeSkill(t, root, "alpha", "---\nname: alpha\ndescription: >\n  Use when the user asks for\n  alpha work.\n---\n\nAlpha body\n")
	// Not a skill: hidden directory, plain file, nested directory without SKILL.md.
	if err := os.MkdirAll(filepath.Join(root, ".hidden"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".hidden", "SKILL.md"), []byte("---\ndescription: hidden\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "notaskill", "nested"), 0o755); err != nil {
		t.Fatal(err)
	}

	reg, warnings := Load(root, filepath.Join(t.TempDir(), "missing"))
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", warnings)
	}
	all := reg.All()
	if len(all) != 2 {
		t.Fatalf("loaded %d skills, want 2: %+v", len(all), all)
	}
	if all[0].Name != "alpha" || all[1].Name != "zeta" {
		t.Errorf("skills not sorted by name: %q, %q", all[0].Name, all[1].Name)
	}
	if got, want := all[0].Description, "Use when the user asks for alpha work."; got != want {
		t.Errorf("folded description = %q, want %q", got, want)
	}
	if got, want := all[0].Body, "Alpha body"; got != want {
		t.Errorf("body = %q, want %q", got, want)
	}
	if !filepath.IsAbs(all[0].Dir) || !filepath.IsAbs(all[0].Source) {
		t.Errorf("Dir/Source should be absolute, got %q and %q", all[0].Dir, all[0].Source)
	}
	if got, ok := reg.Get("zeta"); !ok || got.Name != "zeta" {
		t.Errorf("Get(zeta) = %+v, %v", got, ok)
	}
}

func TestLoadAcceptsCRLFAndBOM(t *testing.T) {
	root := t.TempDir()
	content := "\uFEFF---\r\nname: crlf\r\ndescription: Use when line endings are weird.\r\n---\r\n\r\nBody here.\r\n"
	writeSkill(t, root, "crlf", content)
	reg, warnings := Load(root)
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", warnings)
	}
	s, ok := reg.Get("crlf")
	if !ok {
		t.Fatal("skill not loaded")
	}
	if s.Body != "Body here." {
		t.Errorf("body = %q, want %q", s.Body, "Body here.")
	}
}

func TestLoadLenientValidation(t *testing.T) {
	root := t.TempDir()
	// Missing description: skipped, not fatal.
	writeSkill(t, root, "nodesc", "---\nname: nodesc\n---\nbody")
	// No frontmatter: skipped.
	writeSkill(t, root, "plain", "# Just markdown\n")
	// Broken YAML: skipped.
	writeSkill(t, root, "broken", "---\nname: [unterminated\n---\nbody")
	// Missing name: falls back to directory name with a warning.
	writeSkill(t, root, "noname", "---\ndescription: Use when named by directory.\n---\nbody")
	// Name mismatch: loads under frontmatter name with a warning.
	writeSkill(t, root, "dir-name", "---\nname: real-name\ndescription: Use when mismatched.\n---\nbody")

	reg, warnings := Load(root)
	if _, ok := reg.Get("nodesc"); ok {
		t.Error("skill without description should be skipped")
	}
	if _, ok := reg.Get("plain"); ok {
		t.Error("skill without frontmatter should be skipped")
	}
	if _, ok := reg.Get("broken"); ok {
		t.Error("skill with invalid YAML should be skipped")
	}
	if s, ok := reg.Get("noname"); !ok || s.Name != "noname" {
		t.Errorf("missing-name skill should load under directory name, got %+v, %v", s, ok)
	}
	if _, ok := reg.Get("real-name"); !ok {
		t.Error("mismatched-name skill should load under its frontmatter name")
	}
	joined := strings.Join(warnings, "\n")
	if !strings.Contains(joined, "no name") {
		t.Errorf("expected missing-name warning, got: %s", joined)
	}
	if !strings.Contains(joined, "does not match directory") {
		t.Errorf("expected name-mismatch warning, got: %s", joined)
	}
	if !strings.Contains(joined, "missing a description") {
		t.Errorf("expected missing-description warning, got: %s", joined)
	}
}

func TestLoadFirstRootWins(t *testing.T) {
	project := t.TempDir()
	user := t.TempDir()
	first := writeSkill(t, project, "deploy", "---\nname: deploy\ndescription: project version\n---\nproject body")
	second := writeSkill(t, user, "deploy", "---\nname: deploy\ndescription: user version\n---\nuser body")

	reg, warnings := Load(project, user)
	s, ok := reg.Get("deploy")
	if !ok {
		t.Fatal("deploy not loaded")
	}
	if s.Description != "project version" {
		t.Errorf("description = %q, want project version", s.Description)
	}
	if len(warnings) != 1 {
		t.Fatalf("want 1 shadowing warning, got %v", warnings)
	}
	if !strings.Contains(warnings[0], second) || !strings.Contains(warnings[0], first) {
		t.Errorf("warning should name both paths, got %q", warnings[0])
	}
}

func TestDefaultRootsOrder(t *testing.T) {
	cwd := filepath.Join("home", "proj")
	home := filepath.Join("home", "user")
	got := DefaultRoots(cwd, home)
	want := []string{
		filepath.Join(cwd, ".agents", "skills"),
		filepath.Join(cwd, ".claude", "skills"),
		filepath.Join(home, ".agents", "skills"),
		filepath.Join(home, ".claude", "skills"),
	}
	if len(got) != len(want) {
		t.Fatalf("roots = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("root[%d] = %q, want %q", i, got[i], want[i])
		}
	}
	if roots := DefaultRoots("", ""); len(roots) != 0 {
		t.Errorf("empty cwd/home should yield no roots, got %v", roots)
	}
}

func TestIndex(t *testing.T) {
	if got := (*Registry)(nil).Index(); got != "" {
		t.Errorf("nil registry index = %q, want empty", got)
	}
	if got := NewRegistry().Index(); got != "" {
		t.Errorf("empty registry index = %q, want empty", got)
	}

	root := t.TempDir()
	writeSkill(t, root, "b", "---\nname: b\ndescription: Use when B.\n---\nbody")
	long := strings.Repeat("x", maxIndexDescriptionRunes+50)
	writeSkill(t, root, "a", fmt.Sprintf("---\nname: a\ndescription: %s\n---\nbody", long))
	reg, _ := Load(root)

	idx := reg.Index()
	if !strings.HasPrefix(idx, "\n\n# Skills\n\n") {
		t.Errorf("index missing heading: %q", idx)
	}
	if !strings.Contains(idx, "`load_skill`") {
		t.Error("index should tell the model how to load a skill")
	}
	if !strings.Contains(idx, "`a`: "+strings.Repeat("x", maxIndexDescriptionRunes)+"…") {
		t.Errorf("long description should be clipped to %d runes:\n%s", maxIndexDescriptionRunes, idx)
	}
	if strings.Contains(idx, "`b`: Use when B.") == false {
		t.Errorf("index missing short skill: %s", idx)
	}
	if strings.Index(idx, "`a`") > strings.Index(idx, "`b`") {
		t.Error("index should list skills sorted by name")
	}
}

func TestIndexCapsSkillCount(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < maxIndexSkills+3; i++ {
		name := fmt.Sprintf("skill-%03d", i)
		writeSkill(t, root, name, fmt.Sprintf("---\nname: %s\ndescription: Use when testing %s.\n---\nbody", name, name))
	}
	reg, _ := Load(root)
	idx := reg.Index()
	if got := strings.Count(idx, "\n- `"); got != maxIndexSkills {
		t.Errorf("index lists %d skills, want %d", got, maxIndexSkills)
	}
	if !strings.Contains(idx, "[3 more skills omitted") {
		t.Errorf("index should mention omitted skills:\n%s", idx)
	}
	if len(reg.All()) != maxIndexSkills+3 {
		t.Error("omitted skills should still be loadable")
	}
}

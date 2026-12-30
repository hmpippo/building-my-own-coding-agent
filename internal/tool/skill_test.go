package tool

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hmpippo/building-my-own-coding-agent/internal/skill"
)

func skillInput(t *testing.T, name string) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"name": name})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func loadTestRegistry(t *testing.T, files map[string]string) *skill.Registry {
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
	return reg
}

func TestLoadSkillReturnsBodyDirectoryAndFiles(t *testing.T) {
	reg := loadTestRegistry(t, map[string]string{
		"demo/SKILL.md":       "---\nname: demo\ndescription: Use when doing a demo.\n---\n\nStep one.\nStep two.\n",
		"demo/reference.md":   "reference notes",
		"demo/scripts/run.sh": "#!/bin/sh\necho hi\n",
	})
	tool := &LoadSkillTool{Registry: reg}
	out, isErr := tool.Execute(context.Background(), skillInput(t, "demo"))
	if isErr {
		t.Fatalf("unexpected error result: %s", out)
	}
	s, _ := reg.Get("demo")
	for _, want := range []string{
		"Directory: " + s.Dir,
		"Bundled files: reference.md, scripts/",
		"Step one.\nStep two.",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("result missing %q:\n%s", want, out)
		}
	}
}

func TestLoadSkillUnknownAndEmpty(t *testing.T) {
	reg := loadTestRegistry(t, map[string]string{
		"demo/SKILL.md": "---\nname: demo\ndescription: Use when doing a demo.\n---\nbody",
	})
	tool := &LoadSkillTool{Registry: reg}

	out, isErr := tool.Execute(context.Background(), skillInput(t, "nope"))
	if !isErr {
		t.Fatalf("unknown skill should be an error result, got: %s", out)
	}
	if !strings.Contains(out, "available skills: demo") {
		t.Errorf("unknown skill result should list names, got %q", out)
	}

	empty := &LoadSkillTool{Registry: skill.NewRegistry()}
	out, isErr = empty.Execute(context.Background(), skillInput(t, "demo"))
	if !isErr {
		t.Fatalf("empty registry should be an error result, got: %s", out)
	}
	if !strings.Contains(out, "no skills are installed") {
		t.Errorf("empty registry message = %q", out)
	}

	if out, isErr := tool.Execute(context.Background(), `{"name": ""}`); !isErr {
		t.Errorf("empty name should be an error result, got %q", out)
	}
	if _, isErr := tool.Execute(context.Background(), `{not json`); !isErr {
		t.Error("invalid JSON should be an error result")
	}
}

func TestLoadSkillTruncatesHugeBody(t *testing.T) {
	reg := loadTestRegistry(t, map[string]string{
		"big/SKILL.md": "---\nname: big\ndescription: Use when big.\n---\n" + strings.Repeat("a", maxSkillBodyBytes+1000),
	})
	tool := &LoadSkillTool{Registry: reg}
	out, isErr := tool.Execute(context.Background(), skillInput(t, "big"))
	if isErr {
		t.Fatalf("unexpected error result: %s", out)
	}
	if !strings.Contains(out, "[skill body truncated at 48 KiB") {
		t.Error("expected truncation footer")
	}
	if len(out) > maxSkillBodyBytes+1024 {
		t.Errorf("truncated result is %d bytes, want near %d", len(out), maxSkillBodyBytes)
	}
}

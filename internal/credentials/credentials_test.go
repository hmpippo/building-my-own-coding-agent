package credentials

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDefaultPathHonorsXDGAndFallsBack(t *testing.T) {
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	got, err := DefaultPath()
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(xdg, "harness", "credentials.json"); got != want {
		t.Fatalf("DefaultPath = %q, want %q", got, want)
	}

	// Relative XDG values are ignored per spec.
	t.Setenv("XDG_CONFIG_HOME", "relative/config")
	t.Setenv("HOME", t.TempDir())
	got, err = DefaultPath()
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(os.Getenv("HOME"), ".config", "harness", "credentials.json")
	if got != want {
		t.Fatalf("relative XDG: DefaultPath = %q, want %q", got, want)
	}
}

func TestStoreRoundTripAndPreservesOtherProviders(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "credentials.json")
	s := NewStore(path)

	if key, err := s.Get("anthropic"); err != nil || key != "" {
		t.Fatalf("missing file Get = %q, %v; want empty, nil", key, err)
	}
	if err := s.Set("anthropic", "  sk-ant-1 \n"); err != nil {
		t.Fatalf("Set anthropic: %v", err)
	}
	if err := s.Set("openai", "sk-openai-2"); err != nil {
		t.Fatalf("Set openai: %v", err)
	}
	if err := s.Set("anthropic", "sk-ant-3"); err != nil {
		t.Fatalf("overwrite anthropic: %v", err)
	}

	for provider, want := range map[string]string{
		"anthropic": "sk-ant-3",
		"openai":    "sk-openai-2",
	} {
		got, err := s.Get(provider)
		if err != nil {
			t.Fatalf("Get %s: %v", provider, err)
		}
		if got != want {
			t.Errorf("Get %s = %q, want %q", provider, got, want)
		}
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("file mode = %o, want 600", perm)
	}
	dirInfo, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if perm := dirInfo.Mode().Perm(); perm != 0o700 {
		t.Errorf("dir mode = %o, want 700", perm)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"anthropic"`) || !strings.Contains(string(raw), `"version": 1`) {
		t.Errorf("unexpected credentials file:\n%s", raw)
	}
}

func TestStoreRejectsEmptyKey(t *testing.T) {
	s := NewStore(filepath.Join(t.TempDir(), "credentials.json"))
	if err := s.Set("anthropic", "   "); err == nil {
		t.Fatal("empty key should error")
	}
}

func TestStoreTightensLoosePermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credentials.json")
	if err := os.WriteFile(path, []byte(`{"version":1,"credentials":{"openai":{"key":"k"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	s := NewStore(path)
	if _, err := s.Get("openai"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("file mode = %o, want tightened to 600", perm)
	}
}

func TestStoreMalformedOrFutureFileErrors(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(bad, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewStore(bad).Get("openai"); err == nil {
		t.Error("malformed JSON should error")
	}
	if err := NewStore(bad).Set("openai", "k"); err == nil {
		t.Error("Set on malformed file should error rather than clobber it")
	}

	future := filepath.Join(dir, "future.json")
	if err := os.WriteFile(future, []byte(`{"version":99,"credentials":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewStore(future).Get("openai"); err == nil {
		t.Error("newer file version should error")
	}
}

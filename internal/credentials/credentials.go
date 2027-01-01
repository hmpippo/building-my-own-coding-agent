// Package credentials persists per-provider API keys in a single user-level
// file. Keys are deliberately kept out of the project tree (.harness/) so a
// repo checkout can't accidentally carry — or share — someone's secrets.
package credentials

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const Version = 1

// document is the on-disk envelope. Version gates future migrations the same
// way conversation files do; credentials are a map so adding a provider never
// rewrites the others.
type document struct {
	Version     int                   `json:"version"`
	Credentials map[string]credential `json:"credentials"`
}

type credential struct {
	Key string `json:"key"`
}

// Store reads and writes one credentials file. The path is explicit so tests
// (and anyone embedding the harness) can point it somewhere disposable.
// The parsed file is cached after the first read because the TUI checks key
// presence on every render; Set refreshes the cache.
type Store struct {
	path   string
	mu     sync.Mutex
	loaded bool
	doc    document
}

func NewStore(path string) *Store { return &Store{path: path} }

func (s *Store) Path() string { return s.path }

// DefaultPath returns ~/.config/harness/credentials.json, honoring
// $XDG_CONFIG_HOME when it holds an absolute path. Relative values are
// ignored per the XDG spec, which keeps the location predictable regardless
// of the shell's working directory.
func DefaultPath() (string, error) {
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" || !filepath.IsAbs(dir) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		dir = filepath.Join(home, ".config")
	}
	return filepath.Join(dir, "harness", "credentials.json"), nil
}

// Get returns the stored key for provider, or "" when none is saved. A
// missing file is an empty store, not an error; a malformed file is an error
// so the caller can warn instead of silently pretending the key is absent.
func (s *Store) Get(provider string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.loaded {
		doc, err := s.load()
		if err != nil {
			return "", err
		}
		s.doc = doc
		s.loaded = true
	}
	return s.doc.Credentials[provider].Key, nil
}

// Set stores (or replaces) provider's key. Writes are atomic and the file is
// kept 0600 so a crash mid-save can't leave a truncated file or looser perms.
func (s *Store) Set(provider, key string) error {
	key = strings.TrimSpace(key)
	if key == "" {
		return errors.New("API key is empty")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// Read-modify-write even when cached: Set is rare, and reloading keeps
	// edits made by other tools between saves.
	doc, err := s.load()
	if err != nil {
		return err
	}
	if doc.Credentials == nil {
		doc.Credentials = map[string]credential{}
	}
	doc.Version = Version
	doc.Credentials[provider] = credential{Key: key}

	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')

	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	// MkdirAll honors the umask; tighten explicitly so the directory is
	// private even on shared machines.
	_ = os.Chmod(dir, 0o700)

	tmp, err := os.CreateTemp(dir, ".credentials-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, s.path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	s.doc = doc
	s.loaded = true
	return nil
}

func (s *Store) load() (document, error) {
	doc := document{Version: Version, Credentials: map[string]credential{}}

	info, err := os.Stat(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return doc, nil
	}
	if err != nil {
		return doc, err
	}
	// Older tools (or a hand-edited file) may have left the file readable by
	// others. Tighten it on sight; the key is still usable this run.
	if info.Mode().Perm()&0o077 != 0 {
		_ = os.Chmod(s.path, 0o600)
	}

	raw, err := os.ReadFile(s.path)
	if err != nil {
		return doc, err
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return doc, fmt.Errorf("parse %s: %w", s.path, err)
	}
	if doc.Version > Version {
		return doc, fmt.Errorf("%s needs a newer harness (file version %d, supported %d)",
			s.path, doc.Version, Version)
	}
	if doc.Credentials == nil {
		doc.Credentials = map[string]credential{}
	}
	return doc, nil
}

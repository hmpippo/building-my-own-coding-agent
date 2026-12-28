package session

import (
	"fmt"
	"strings"
	"sync"

	"github.com/hmpippo/building-my-own-coding-agent/internal/api"
)

// Manager owns the currently active session writer for the root agent. It
// implements the agent's observer hooks: the first appended message lazily
// creates a file (so idle launches leave no empty sessions), later messages
// append to it, and NewSession/Resume/Close rotate or end it.
type Manager struct {
	store *Store

	mu        sync.Mutex
	meta      Meta // cwd + current provider/model; title is per session
	active    *Writer
	activeID  string
	usage     api.Usage
	costUSD   float64
	costKnown bool
	hasUsage  bool
}

// NewManager builds a manager whose new sessions start with meta.
func NewManager(store *Store, meta Meta) *Manager {
	return &Manager{store: store, meta: meta}
}

// Store returns the underlying store (for List and direct reads).
func (m *Manager) Store() *Store { return m.store }

// List returns all saved sessions, newest-updated first.
func (m *Manager) List() ([]Summary, error) {
	return m.store.List()
}

// ActiveID returns the id of the session currently being written, or "" when
// no message has been sent since the last /new or switch.
func (m *Manager) ActiveID() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.activeID
}

// Usage returns the session's cumulative token usage and estimated cost since
// the session started (or since it was loaded from disk). A negative cost
// means at least one turn had unknown pricing.
func (m *Manager) Usage() (api.Usage, float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cost := m.costUSD
	if m.hasUsage && !m.costKnown {
		cost = -1
	}
	return m.usage, cost
}

// RecordUsage appends one completed turn's usage to the active session and
// folds it into the manager's running totals.
func (m *Manager) RecordUsage(turn api.Usage, costUSD float64, costKnown bool) error {
	if turn.IsZero() {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.active == nil {
		w, err := m.store.Start(m.meta)
		if err != nil {
			return err
		}
		m.active = w
		m.activeID = w.ID()
	}
	if err := m.active.RecordUsage(turn, costUSD, costKnown); err != nil {
		return err
	}
	if !m.hasUsage {
		m.hasUsage = true
		m.costKnown = costKnown
		m.costUSD = 0
	} else {
		m.costKnown = m.costKnown && costKnown
	}
	if costKnown {
		m.costUSD += costUSD
	}
	m.usage = m.usage.Add(turn)
	return nil
}

// UpdateProviderModel records the provider/model on the active session (and
// for future sessions). Called after /provider and /model.
func (m *Manager) UpdateProviderModel(provider, model string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.meta.Provider = provider
	m.meta.Model = model
	if m.active == nil {
		return nil
	}
	return m.active.UpdateMeta(Meta{Provider: provider, Model: model})
}

// MessageAppended implements agent.Observer. The first message creates the
// session file; the title comes from the first user text.
func (m *Manager) MessageAppended(msg api.Message, reason string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	w, err := m.ensureActive(msg)
	if err != nil {
		return err
	}
	return w.Append(msg, reason)
}

// MessagesReplaced implements agent.Observer for /load and clear rewrites of
// the live history.
func (m *Manager) MessagesReplaced(msgs []api.Message, reason string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(msgs) == 0 && m.active == nil {
		return nil
	}
	w, err := m.ensureActiveForMessages(msgs)
	if err != nil {
		return err
	}
	return w.Replace(msgs, reason)
}

// CompactionApplied implements agent.Observer for automatic compaction and
// /compact, persisting the compacted history plus its display metadata.
func (m *Manager) CompactionApplied(msgs []api.Message, compaction api.Compaction) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(msgs) == 0 && m.active == nil {
		return nil
	}
	w, err := m.ensureActiveForMessages(msgs)
	if err != nil {
		return err
	}
	return w.ReplaceCompaction(msgs, compaction, "compact")
}

// ensureActive returns the active writer, lazily creating a session whose
// title comes from msg when none exists. Caller holds m.mu.
func (m *Manager) ensureActive(msg api.Message) (*Writer, error) {
	if m.active != nil {
		return m.active, nil
	}
	meta := m.meta
	if title := titleFromMessages([]api.Message{msg}); title != "" {
		meta.Title = title
	}
	w, err := m.store.Start(meta)
	if err != nil {
		return nil, err
	}
	m.active = w
	m.activeID = w.ID()
	return w, nil
}

// ensureActiveForMessages is ensureActive for a history that replaced the
// conversation wholesale (e.g. /load with no prior messages). Caller holds m.mu.
func (m *Manager) ensureActiveForMessages(msgs []api.Message) (*Writer, error) {
	if m.active != nil {
		return m.active, nil
	}
	meta := m.meta
	if title := titleFromMessages(msgs); title != "" {
		meta.Title = title
	}
	w, err := m.store.Start(meta)
	if err != nil {
		return nil, err
	}
	m.active = w
	m.activeID = w.ID()
	return w, nil
}

// NewSession ends the current session (if any) and detaches the manager. The
// next appended message lazily starts a fresh file; the old one stays on disk
// and remains resumable from /sessions.
func (m *Manager) NewSession() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	err := m.closeLocked("new")
	m.usage = api.Usage{}
	m.costUSD = 0
	m.costKnown = false
	m.hasUsage = false
	return err
}

// Resume ends the current session (if any), loads id, reopens its file for
// append, and returns the snapshot to load into the agent. Selecting the
// already-active session is a no-op that returns its current snapshot.
func (m *Manager) Resume(id string) (Snapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.active != nil && m.activeID == id {
		return m.store.Load(id)
	}
	w, snap, err := m.store.Reopen(id)
	if err != nil {
		return Snapshot{}, err
	}
	if m.active != nil {
		// Every message is already on disk, so a failed end marker is not
		// worth aborting the switch over.
		_ = m.active.Close("switch")
	}
	m.active = w
	m.activeID = w.ID()
	m.usage = snap.Summary.Usage
	m.costUSD = snap.Summary.CostUSD
	m.costKnown = snap.Summary.CostKnown
	m.hasUsage = !snap.Summary.Usage.IsZero()
	return snap, nil
}

// Close ends the active session with reason (typically "quit") and detaches.
func (m *Manager) Close(reason string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.closeLocked(reason)
}

func (m *Manager) closeLocked(reason string) error {
	if m.active == nil {
		return nil
	}
	err := m.active.Close(reason)
	m.active = nil
	m.activeID = ""
	return err
}

// titleFromMessages derives a session title from the first user text block:
// first line, whitespace collapsed, clipped with an ellipsis.
func titleFromMessages(msgs []api.Message) string {
	for _, m := range msgs {
		if m.Role != api.RoleUser {
			continue
		}
		for _, b := range m.Content {
			if b.Type != api.BlockText {
				continue
			}
			t := strings.TrimSpace(b.Text)
			if t == "" {
				continue
			}
			if i := strings.IndexByte(t, '\n'); i >= 0 {
				t = t[:i]
			}
			t = strings.Join(strings.Fields(t), " ")
			if runes := []rune(t); len(runes) > 60 {
				return string(runes[:57]) + "…"
			}
			return t
		}
	}
	return ""
}

// FormatSummaryLine renders one picker row's metadata half. Exposed for
// tests and any non-TUI fallback listing.
func FormatSummaryLine(s Summary) string {
	parts := []string{fmt.Sprintf("%d msgs", s.MessageCount)}
	if s.Provider != "" || s.Model != "" {
		p := strings.Trim(s.Provider+"/"+s.Model, "/")
		parts = append(parts, p)
	}
	if s.Ended && s.EndReason != "" {
		parts = append(parts, "ended ("+s.EndReason+")")
	}
	return strings.Join(parts, " · ")
}

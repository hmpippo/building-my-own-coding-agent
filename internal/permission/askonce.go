package permission

import (
	"sort"
	"sync"
)

// AskOnce prompts the first time each tool name is used and remembers an
// approval for the rest of the session. Denials are deliberately not
// remembered: a single "no" should not permanently block a tool, so a later
// call (say, a corrected bash command) asks again.
type AskOnce struct {
	Confirm Confirmer

	mu       sync.Mutex
	approved map[string]bool
}

// NewAskOnce returns an AskOnce with an empty approval memory.
func NewAskOnce(c Confirmer) *AskOnce {
	return &AskOnce{Confirm: c, approved: map[string]bool{}}
}

func (*AskOnce) Name() string { return "ask-once" }

func (p *AskOnce) Check(req Request) bool {
	p.mu.Lock()
	if p.approved[req.Tool] {
		p.mu.Unlock()
		return true
	}
	p.mu.Unlock()

	// Prompt without holding the lock: the user may take a while, and a
	// concurrent call for another tool should not queue behind the modal.
	if p.Confirm == nil {
		return false
	}
	if !p.Confirm(req.Prompt, req.Detail) {
		return false
	}

	p.mu.Lock()
	if p.approved == nil {
		p.approved = map[string]bool{}
	}
	p.approved[req.Tool] = true
	p.mu.Unlock()
	return true
}

// Approved returns the tool names remembered as approved, sorted. Used by
// /permissions to show what the session has already trusted.
func (p *AskOnce) Approved() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]string, 0, len(p.approved))
	for name, ok := range p.approved {
		if ok {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

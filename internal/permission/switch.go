package permission

import "sync"

// Switch holds the session's current policy so it can be swapped at runtime
// (/permissions) while root and subagents share one handle. It is itself a
// Policy, so the agent loop does not need to know the policy is swappable.
type Switch struct {
	mu    sync.RWMutex
	inner Policy
}

func NewSwitch(p Policy) *Switch { return &Switch{inner: p} }

func (s *Switch) Set(p Policy) {
	s.mu.Lock()
	s.inner = p
	s.mu.Unlock()
}

// Current returns the active policy, for callers that need the concrete
// type (e.g. /permissions listing AskOnce's remembered approvals).
func (s *Switch) Current() Policy {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.inner
}

func (s *Switch) Name() string {
	p := s.Current()
	if p == nil {
		return "unset"
	}
	return p.Name()
}

func (s *Switch) Check(req Request) bool {
	p := s.Current()
	// Fail closed if the switch was never given a policy.
	if p == nil {
		return false
	}
	return p.Check(req)
}

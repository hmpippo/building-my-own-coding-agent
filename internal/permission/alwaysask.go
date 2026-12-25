package permission

// AlwaysAsk prompts before every tool call. This is the harness's default
// policy, matching the behavior before policies existed.
type AlwaysAsk struct {
	Confirm Confirmer
}

func (AlwaysAsk) Name() string { return "ask" }

func (p AlwaysAsk) Check(req Request) bool {
	// Fail closed when there is no one to ask: a promptless context should
	// deny rather than silently grant the tool call.
	if p.Confirm == nil {
		return false
	}
	return p.Confirm(req.Prompt, req.Detail)
}

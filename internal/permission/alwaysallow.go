package permission

// AlwaysAllow runs every tool call without asking. Useful for tests,
// examples, and agents that should not be gated.
type AlwaysAllow struct{}

func (AlwaysAllow) Name() string       { return "allow" }
func (AlwaysAllow) Check(Request) bool { return true }

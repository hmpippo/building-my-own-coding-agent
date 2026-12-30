// Package permission decides whether a tool call may run. A Policy sits
// between the agent loop and the tool registry, replacing the old
// Agent.Confirm func: policies that need a human hold a Confirmer, so the
// agent only asks one question ("may I run this?") and never knows whether
// the answer came from a rule or a prompt.
package permission

// Request is what a policy sees for one tool call. Input is the raw JSON
// arguments so policies can grow to inspect them (e.g. allow a bash `ls`
// but ask for `rm`) without changing the interface.
type Request struct {
	Tool   string
	Input  string
	Prompt string // short question shown to the user, e.g. "approve write to foo.go?"
	Detail string // optional long-form content, e.g. a diff
}

// Confirmer asks the user and returns their answer. main wires it to the
// TUI approval modal; tests pass a fake. It may be called concurrently, e.g.
// while a Switch swaps out a policy that is still in flight, so implementations
// must be safe for concurrent use.
type Confirmer func(prompt, detail string) bool

// Policy answers whether a tool call is allowed. Implementations must be
// safe for concurrent use if they keep state.
type Policy interface {
	Name() string           // short label for the status line and /permission
	Check(req Request) bool // true = execute, false = deny
}

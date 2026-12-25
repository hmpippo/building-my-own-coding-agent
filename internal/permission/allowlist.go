package permission

import (
	"fmt"
	"strings"
)

// AllowList auto-approves the named tools and prompts for everything else.
// An empty list behaves like AlwaysAsk.
type AllowList struct {
	Names   []string
	Confirm Confirmer
}

func (p AllowList) Name() string {
	return fmt.Sprintf("allowlist[%s]", strings.Join(p.Names, ","))
}

func (p AllowList) Check(req Request) bool {
	for _, n := range p.Names {
		if n == req.Tool {
			return true
		}
	}
	if p.Confirm == nil {
		return false
	}
	return p.Confirm(req.Prompt, req.Detail)
}

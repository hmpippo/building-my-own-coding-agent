package subagent

import (
	"context"

	"github.com/hmpippo/building-my-own-coding-agent/internal/agent"
	"github.com/hmpippo/building-my-own-coding-agent/internal/permission"
	"github.com/hmpippo/building-my-own-coding-agent/internal/provider"
	"github.com/hmpippo/building-my-own-coding-agent/internal/tool"
)

type CodeReview struct {
	Provider provider.Provider
	Tools    *tool.Registry
	// Policy is the session's shared permission handle (see Research).
	Policy permission.Policy
}

const codeReviewSystem = `You are a code review subagent. Your job is to analyze the provided code and provide constructive feedback.

Rules:
- Focus on code quality, readability, maintainability, and potential issues.
- Provide specific suggestions for improvement, including code snippets if necessary.
- Avoid generic comments; be precise and actionable.
- If the code has security vulnerabilities or performance concerns, highlight them clearly.
- Keep your feedback concise and structured.`

func (CodeReview) Name() string { return "code_review" }

func (CodeReview) Description() string {
	return "Perform a code review on a given file or set of files. " +
		"Use this subagent to analyze code quality, identify potential issues, and provide constructive feedback. " +
		"Always pass a concrete task description, specifying the files or code snippets to review."
}

func (cr CodeReview) Run(ctx context.Context, task string) (string, error) {
	defer Begin(cr.Name())()

	a := agent.New(cr.Provider, codeReviewSystem, cr.Tools)
	a.Name = cr.Name()
	a.LogPrefix = "  ↳ "
	a.Quiet = true // suppress the subagent's running commentary; we return the final text
	a.MaxTurns = 500
	a.Policy = cr.Policy
	return a.Send(ctx, task)
}

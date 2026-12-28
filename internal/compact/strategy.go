// Package compact holds the CompactionStrategy interface, helpers for safe
// truncation, and the strategies that ship with the harness.
//
// Strategies are called at the top of every agent loop turn; ones with a
// threshold return the input unchanged when the threshold isn't reached.
package compact

import (
	"context"
	"fmt"
	"strings"

	"github.com/hmpippo/building-my-own-coding-agent/internal/api"
)

type CompactionStrategy interface {
	Compact(ctx context.Context, messages []api.Message) ([]api.Message, error)
}

// UsageStrategy is optionally implemented by strategies that make a provider
// call to compact (Summarize) so the caller can record the call's token usage
// separately from the turn's later model calls.
type UsageStrategy interface {
	CompactWithUsage(ctx context.Context, messages []api.Message) ([]api.Message, api.Usage, error)
}

// CompactWithUsage runs strategy and reports any provider usage it spent.
// Strategies that do not implement UsageStrategy still work; their usage is
// zero because they never call a model.
func CompactWithUsage(ctx context.Context, strategy CompactionStrategy, messages []api.Message) ([]api.Message, api.Usage, error) {
	if u, ok := strategy.(UsageStrategy); ok {
		return u.CompactWithUsage(ctx, messages)
	}
	out, err := strategy.Compact(ctx, messages)
	return out, api.Usage{}, err
}

// StrategyName returns a short user-facing name for a strategy. Wrappers
// like LoggingStrategy expose their inner strategy's name.
func StrategyName(strategy CompactionStrategy) string {
	if strategy == nil {
		return "none"
	}
	if l, ok := strategy.(*LoggingStrategy); ok {
		return StrategyName(l.Inner)
	}
	name := fmt.Sprintf("%T", strategy)
	name = strings.TrimPrefix(name, "*")
	name = strings.TrimPrefix(name, "compact.")
	return name
}

// SafeSplitPoint walks backward from `desired` to find an index where the
// conversation is in a "clean" state — no tool_use without its tool_result
// on either side of the split. The split happens just before a user message
// that is plain text (not tool_results). Returns 0 if no safe boundary is
// found, meaning "do nothing."
func SafeSplitPoint(messages []api.Message, desired int) int {
	if desired <= 0 {
		return 0
	}
	if desired >= len(messages) {
		return len(messages)
	}
	for i := desired; i > 0; i-- {
		if messages[i].Role == api.RoleUser && !messages[i].HasToolResult() {
			return i
		}
	}
	return 0
}

package compact

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/hmpippo/building-my-own-coding-agent/internal/api"
)

// TokenCounter reports the estimated token cost of messages. It is the seam
// for replacing the local byte-count proxy with a provider count_tokens call;
// an adapter can close over the model, system prompt, and tools it needs.
type TokenCounter func(ctx context.Context, messages []api.Message) (int, error)

// TokenBudget drops oldest whole turns until the conversation fits MaxTokens.
// MaxTokens <= 0 disables compaction.
type TokenBudget struct {
	MaxTokens int
	Counter   TokenCounter // nil uses the JSON byte-count proxy
}

// countBytes marshals messages in their persisted JSON shape and counts the
// bytes. Treating bytes as tokens deliberately overestimates typical prose,
// which keeps early compaction safe while the real counter is still missing.
func countBytes(_ context.Context, messages []api.Message) (int, error) {
	data, err := json.Marshal(messages)
	if err != nil {
		return 0, err
	}
	return len(data), nil
}

func (s *TokenBudget) Compact(ctx context.Context, messages []api.Message) ([]api.Message, error) {
	if s.MaxTokens <= 0 || len(messages) == 0 {
		return messages, nil
	}
	counter := s.Counter
	if counter == nil {
		counter = countBytes
	}

	count, err := counter(ctx, messages)
	if err != nil {
		return messages, fmt.Errorf("token budget: %w", err)
	}
	if count <= s.MaxTokens {
		return messages, nil
	}

	// Only split before a plain user message: that keeps every tool_use paired
	// with its tool_result, and index 0 would drop nothing.
	var splits []int
	for i := 1; i < len(messages); i++ {
		if messages[i].Role == api.RoleUser && !messages[i].HasToolResult() {
			splits = append(splits, i)
		}
	}
	if len(splits) == 0 {
		return messages, nil
	}

	// Suffixes shrink as the split moves forward, so binary-search for the
	// earliest boundary that fits. This also keeps a future network-backed
	// counter to O(log n) calls instead of one call per boundary.
	lo, hi := 0, len(splits)-1
	fit := -1
	for lo <= hi {
		mid := lo + (hi-lo)/2
		count, err := counter(ctx, messages[splits[mid]:])
		if err != nil {
			return messages, fmt.Errorf("token budget: %w", err)
		}
		if count <= s.MaxTokens {
			fit = mid
			hi = mid - 1
		} else {
			lo = mid + 1
		}
	}

	// Even the newest safe turn is over budget. Dropping it too would empty
	// the conversation or orphan a tool result, so keep the smallest suffix.
	if fit == -1 {
		fit = len(splits) - 1
	}
	return messages[splits[fit]:], nil
}

// Package api defines the provider-agnostic message types used everywhere
// else in the harness. Providers translate to/from their SDK's native shape;
// tools, compaction strategies, and the agent loop all speak in these types.
package api

import (
	"fmt"
	"strings"
)

type Role string

const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
)

type BlockType string

const (
	BlockText       BlockType = "text"
	BlockToolUse    BlockType = "tool_use"
	BlockToolResult BlockType = "tool_result"
)

// Block is one piece of message content. Fields are interpreted based on Type.
//
// The json tags define the on-disk shape used by /save and /load (commands.go).
// They live here because this type owns the persisted conversation format; a
// new block kind means a new field and a new tag, in one place.
type Block struct {
	Type BlockType `json:"type"`

	Text string `json:"text,omitempty"` // BlockText

	ToolUseID string `json:"tool_use_id,omitempty"` // BlockToolUse, BlockToolResult
	ToolName  string `json:"tool_name,omitempty"`   // BlockToolUse
	ToolInput string `json:"tool_input,omitempty"`  // BlockToolUse — raw JSON, pass-through to provider

	ToolResult string `json:"tool_result,omitempty"` // BlockToolResult
	IsError    bool   `json:"is_error,omitempty"`    // BlockToolResult
}

type Message struct {
	Role    Role    `json:"role"`
	Content []Block `json:"content"`
}

// HasToolResult reports whether the message contains any tool_result blocks.
// Used by compaction to find safe split points (a clean conversation
// boundary is just before a user message that is NOT tool results).
func (m Message) HasToolResult() bool {
	for _, b := range m.Content {
		if b.Type == BlockToolResult {
			return true
		}
	}
	return false
}

type ToolDef struct {
	Name        string
	Description string
	InputSchema map[string]any
	Required    []string
}

type StopReason string

const (
	StopEndTurn StopReason = "end_turn"
	StopToolUse StopReason = "tool_use"
	StopOther   StopReason = "other"
)

type Response struct {
	Content    []Block
	StopReason StopReason
	Usage      Usage
}

// Usage reports the token accounting for one API call. Providers fill it in;
// the harness accumulates totals for the session.
type Usage struct {
	InputTokens         int `json:"input_tokens"`
	OutputTokens        int `json:"output_tokens"`
	CacheCreationTokens int `json:"cache_creation_tokens,omitempty"` // tokens written to the prompt cache this call
	CacheReadTokens     int `json:"cache_read_tokens,omitempty"`     // tokens served from the prompt cache this call
}

// IsZero reports whether no tokens were counted in any field.
func (u Usage) IsZero() bool {
	return u.InputTokens == 0 && u.OutputTokens == 0 &&
		u.CacheCreationTokens == 0 && u.CacheReadTokens == 0
}

// Sub returns the per-field difference u - other. Used to turn two cumulative
// provider totals into one turn's usage.
func (u Usage) Sub(other Usage) Usage {
	return Usage{
		InputTokens:         u.InputTokens - other.InputTokens,
		OutputTokens:        u.OutputTokens - other.OutputTokens,
		CacheCreationTokens: u.CacheCreationTokens - other.CacheCreationTokens,
		CacheReadTokens:     u.CacheReadTokens - other.CacheReadTokens,
	}
}

// Add returns the per-field sum. Provider accumulators use this to fold a
// per-call Usage into the running total.
func (u Usage) Add(other Usage) Usage {
	return Usage{
		InputTokens:         u.InputTokens + other.InputTokens,
		OutputTokens:        u.OutputTokens + other.OutputTokens,
		CacheCreationTokens: u.CacheCreationTokens + other.CacheCreationTokens,
		CacheReadTokens:     u.CacheReadTokens + other.CacheReadTokens,
	}
}

// Compaction describes one history rewrite for display and persistence.
// OldMessages is the number of leading messages compacted (summarized or
// dropped); Summary is the synthetic message inserted at the front when a
// summarizing strategy ran. Usage is the provider usage of the compaction
// call itself (zero for drop-only strategies).
type Compaction struct {
	Strategy    string   `json:"strategy,omitempty"`
	OldMessages int      `json:"old_messages,omitempty"`
	Summary     *Message `json:"summary,omitempty"`
	Usage       Usage    `json:"usage,omitempty"`
}

// RenderTranscript serializes messages to a human-readable transcript.
// Used by summarization prompts and compaction logs.
func RenderTranscript(msgs []Message) string {
	var sb strings.Builder
	for _, m := range msgs {
		sb.WriteString(string(m.Role))
		sb.WriteString(": ")
		for _, b := range m.Content {
			switch b.Type {
			case BlockText:
				sb.WriteString(b.Text)
			case BlockToolUse:
				fmt.Fprintf(&sb, "[called %s with %s]", b.ToolName, b.ToolInput)
			case BlockToolResult:
				fmt.Fprintf(&sb, "[tool result: %s]", b.ToolResult)
			}
			sb.WriteString("\n")
		}
	}
	return sb.String()
}

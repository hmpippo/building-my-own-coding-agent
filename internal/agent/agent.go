// Package agent encapsulates the agent loop. The root REPL holds one
// Agent; subagents (spawned by the delegate tool) are additional Agents
// with their own state, system prompt, and tool subset.
package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/hmpippo/building-my-own-coding-agent/internal/api"
	"github.com/hmpippo/building-my-own-coding-agent/internal/compact"
	"github.com/hmpippo/building-my-own-coding-agent/internal/debug"
	"github.com/hmpippo/building-my-own-coding-agent/internal/permission"
	"github.com/hmpippo/building-my-own-coding-agent/internal/provider"
	"github.com/hmpippo/building-my-own-coding-agent/internal/tool"
)

// Observer is notified whenever the live conversation changes, so session
// persistence can append each message at the moment it is finalized. Only
// the root agent is observed; subagent instances leave it nil. Errors are
// reported to the user but never abort a turn.
type Observer interface {
	MessageAppended(msg api.Message, reason string) error
	MessagesReplaced(msgs []api.Message, reason string) error
	CompactionApplied(msgs []api.Message, compaction api.Compaction) error
}

// Agent owns one conversation: a provider, a tool registry, a compaction
// strategy, and a slice of messages. The same struct serves the root REPL
// and any subagents.
type Agent struct {
	Name      string                     // shown in the spinner label; "" for root
	Provider  provider.Provider          //
	Tools     *tool.Registry             // curated registry for this agent
	Compactor compact.CompactionStrategy //
	System    string                     // system prompt
	MaxTurns  int                        // hard cap on tool-use iterations
	Verbose   bool                       // print compaction before/after
	LogPrefix string                     // prefix for tool-call log lines
	Quiet     bool                       // suppress assistant-text printing (set for subagents)
	Policy    permission.Policy          // nil = AlwaysAllow; swaps at runtime via permission.Switch
	// OnText, when non-nil, receives assistant text chunks as they are printed,
	// including the trailing newline after a streamed response. nil writes to
	// stdout. Quiet suppresses all of it.
	OnText func(string)
	// OnCompaction, when non-nil, is called after a compaction rewrote the
	// live history so the UI can draw the divider and summary in scrollback.
	OnCompaction func(api.Compaction)

	messages []api.Message
	observer Observer
	// clampWarned is set after the first request-time clamp notice so a
	// resumed session with old oversize messages prints it once, not per turn.
	clampWarned bool
}

func New(p provider.Provider, system string, tools *tool.Registry) *Agent {
	return &Agent{
		Provider:  p,
		Tools:     tools,
		System:    system,
		Compactor: compact.NoCompaction{},
		MaxTurns:  20,
		Policy:    permission.AlwaysAllow{},
	}
}

// Messages returns the agent's conversation slice. Callers (e.g. /compact)
// may read it, but should not mutate it directly — use SetMessages instead.
func (a *Agent) Messages() []api.Message { return a.messages }

// SetObserver attaches (or detaches, with nil) the persistence hook.
func (a *Agent) SetObserver(o Observer) { a.observer = o }

// Observer returns the currently attached observer (nil when none).
func (a *Agent) Observer() Observer { return a.observer }

func (a *Agent) notifyAppend(m api.Message, reason string) {
	if a.observer == nil {
		return
	}
	if err := a.observer.MessageAppended(m, reason); err != nil {
		fmt.Printf("%s[session] %v\n", a.LogPrefix, err)
	}
}

func (a *Agent) notifyReplace(m []api.Message, reason string) {
	if a.observer == nil {
		return
	}
	if err := a.observer.MessagesReplaced(m, reason); err != nil {
		fmt.Printf("%s[session] %v\n", a.LogPrefix, err)
	}
}

func (a *Agent) notifyCompaction(m []api.Message, c api.Compaction) {
	if a.observer == nil {
		return
	}
	if err := a.observer.CompactionApplied(m, c); err != nil {
		fmt.Printf("%s[session] %v\n", a.LogPrefix, err)
	}
}

// appendMessage is the only place Send/loop grow the conversation, so every
// persisted message goes through the observer.
func (a *Agent) appendMessage(m api.Message, reason string) {
	a.messages = append(a.messages, m)
	a.notifyAppend(m, reason)
}

// replaceMessages is the only place the conversation slice is swapped out.
func (a *Agent) replaceMessages(m []api.Message, reason string) {
	a.messages = m
	a.notifyReplace(m, reason)
}

// SetMessages replaces the conversation slice. Used by /load and session
// resume to write back a rewritten history.
func (a *Agent) SetMessages(m []api.Message) { a.replaceMessages(m, "set_messages") }

// ApplyCompaction swaps in a compacted history and records the display
// metadata (dropped prefix count, summary message, and any usage spent by the
// compaction call). Used by both automatic compaction and /compact.
func (a *Agent) ApplyCompaction(compacted []api.Message, strategy string, usage api.Usage) {
	before := a.messages
	if strategy == "" {
		strategy = compact.StrategyName(a.Compactor)
	}
	c := describeCompaction(before, compacted, strategy, usage)
	a.messages = compacted
	if a.OnCompaction != nil {
		a.OnCompaction(c)
	}
	a.notifyCompaction(compacted, c)
}

// describeCompaction infers which leading messages were replaced and which
// new message (if any) is the summary by comparing the common suffix. All
// bundled strategies either drop a prefix or replace it with one summary
// message while preserving the recent tail.
func describeCompaction(before, after []api.Message, strategy string, usage api.Usage) api.Compaction {
	common := 0
	for common < len(before) && common < len(after) {
		if !reflect.DeepEqual(before[len(before)-1-common], after[len(after)-1-common]) {
			break
		}
		common++
	}
	c := api.Compaction{
		Strategy:    strategy,
		OldMessages: len(before) - common,
		Usage:       usage,
	}
	if prefix := len(after) - common; prefix > 0 {
		summary := after[0]
		c.Summary = &summary
	}
	return c
}

// ClearMessages wipes the conversation history.
func (a *Agent) ClearMessages() { a.replaceMessages(a.messages[:0], "clear") }

// Send appends a user message and runs the tool-use loop until the model
// stops requesting tools (or MaxTurns is reached). Returns the final
// assistant text concatenation, which is printed live as it arrives for
// the root agent and silently accumulated for subagents.
func (a *Agent) Send(ctx context.Context, prompt string) (string, error) {
	// Refuse oversize prompts rather than silently truncating the user's own
	// text; the model never sees a partial message without the user knowing.
	if len(prompt) > api.MaxMessageBytes {
		return "", fmt.Errorf("prompt is %d bytes, over the %d byte limit; trim it or write it to a file and reference the path", len(prompt), api.MaxMessageBytes)
	}
	a.appendMessage(api.Message{
		Role:    api.RoleUser,
		Content: []api.Block{{Type: api.BlockText, Text: prompt}},
	}, "user")
	text, err := a.loop(ctx)
	if err != nil && ctx.Err() != nil {
		// The user interrupted the turn. If it ended on a user message (the
		// prompt itself, or a tool-result message after a cancelled provider
		// call), append a synthetic assistant reply so the next Send starts
		// with a valid alternating history.
		if n := len(a.messages); n > 0 && a.messages[n-1].Role == api.RoleUser {
			a.appendMessage(api.Message{
				Role:    api.RoleAssistant,
				Content: []api.Block{{Type: api.BlockText, Text: "[request interrupted by user]"}},
			}, "interrupted")
		}
	}
	return text, err
}

func (a *Agent) loop(ctx context.Context) (string, error) {
	var finalText strings.Builder

	for turn := 0; turn < a.MaxTurns; turn++ {
		before := a.messages
		if compacted, usage, err := compact.CompactWithUsage(ctx, a.Compactor, before); err != nil {
			fmt.Printf("%scompaction error: %v (continuing without)\n", a.LogPrefix, err)
			debug.Recordp("compact", debug.LevelError,
				fmt.Sprintf("%s: %v", a.compactorName(), err),
				api.RenderTranscript(before))
		} else {
			changed := !reflect.DeepEqual(before, compacted)
			if changed {
				summary := fmt.Sprintf("%s: %d → %d msgs", a.compactorName(), len(before), len(compacted))
				payload := "--- before (" + fmt.Sprint(len(before)) + " msgs) ---\n" +
					api.RenderTranscript(before) +
					"\n--- after (" + fmt.Sprint(len(compacted)) + " msgs) ---\n" +
					api.RenderTranscript(compacted)
				debug.Recordp("compact", debug.LevelInfo, summary, payload)
			}
			if a.Verbose && changed {
				fmt.Printf("--- compaction: %d → %d ---\n", len(before), len(compacted))
				fmt.Print(api.RenderTranscript(before))
				fmt.Println("---")
				fmt.Print(api.RenderTranscript(compacted))
				fmt.Println("---")
			}
			if changed {
				// Only changed histories are persisted; the bundled compactors
				// return the input slice unchanged when there's nothing to do.
				a.ApplyCompaction(compacted, compact.StrategyName(a.Compactor), usage)
			} else {
				a.messages = compacted
			}
		}

		defs := a.Tools.Definitions()
		var (
			resp     api.Response
			err      error
			streamed bool // this turn's text was already printed as deltas
		)
		// Request-time guard for messages that bypassed the capture-time cap
		// (a loaded session file). Projected onto a copy: stored history is not
		// rewritten here.
		reqMsgs, clamped := api.ClampMessages(a.messages)
		if clamped && !a.clampWarned {
			a.clampWarned = true
			fmt.Printf("%s[context] some stored messages exceeded %d bytes and were truncated for the model\n", a.LogPrefix, api.MaxMessageBytes)
		}
		if sp, ok := a.Provider.(provider.StreamingProvider); ok {
			resp, err = sp.Stream(ctx, reqMsgs, defs, func(delta string) {
				if delta == "" {
					return
				}
				streamed = true
				a.writeText(delta)
			})
		} else {
			resp, err = a.Provider.Send(ctx, reqMsgs, defs)
		}
		if streamed {
			a.writeText("\n") // close the line before logs, tools, or an error
		}
		if err != nil {
			return finalText.String(), err
		}

		a.appendMessage(api.Message{Role: api.RoleAssistant, Content: resp.Content}, "assistant")

		var toolResults []api.Block
		var hasToolCall bool

		for _, b := range resp.Content {
			switch b.Type {
			case api.BlockText:
				if b.Text == "" {
					continue
				}
				// A streaming provider already printed the text as deltas;
				// printing the block again would duplicate it.
				if !streamed {
					a.writeText(b.Text + "\n")
				}
				finalText.WriteString(b.Text)
				finalText.WriteString("\n")
			case api.BlockToolUse:
				hasToolCall = true
				result, isErr := a.executeTool(ctx, b.ToolName, b.ToolInput)
				toolResults = append(toolResults, api.Block{
					Type:      api.BlockToolResult,
					ToolUseID: b.ToolUseID,
					// Cap at capture time so history, session file, and what the
					// model saw agree. The full output is already in the debug
					// log (executeTool records it before returning).
					ToolResult: api.ClampText(result, api.MaxToolResultBytes),
					IsError:    isErr,
				})
			}
		}

		if resp.StopReason != api.StopToolUse || !hasToolCall {
			return strings.TrimSpace(finalText.String()), nil
		}

		a.appendMessage(api.Message{Role: api.RoleUser, Content: toolResults}, "tool_result")
	}
	return strings.TrimSpace(finalText.String()), fmt.Errorf("max turns (%d) reached", a.MaxTurns)
}

// writeText emits assistant-visible text through OnText if set, else stdout.
// Quiet silences it entirely (subagents return their answer another way).
func (a *Agent) writeText(s string) {
	if a.Quiet || s == "" {
		return
	}
	if a.OnText != nil {
		a.OnText(s)
		return
	}
	fmt.Print(s)
}

// executeTool prints the tool-call line, optionally asks for confirmation,
// and dispatches to the registry. Both the call and result lines go through
// the same formatter the replay path uses so live and resumed scrollback match.
func (a *Agent) executeTool(ctx context.Context, name, rawInput string) (result string, isErr bool) {
	fmt.Printf("%s%s\n", a.LogPrefix, api.FormatToolCall(name, rawInput))
	defer func() {
		fmt.Printf("%s%s\n", a.LogPrefix, api.FormatToolResult(result, isErr))
	}()
	src := "tool"
	if a.Name != "" {
		src = "tool/" + a.Name
	}
	reqID := debug.Recordp(src, debug.LevelInfo,
		fmt.Sprintf("→ %s %s", name, truncate(rawInput, 200)),
		rawInput)

	// Build the approval prompt. For write_file we additionally compute a
	// unified diff against the current file contents; the UI shows that
	// in a modal so the user can review the change before approving.
	prompt, detail := "approve?", ""
	if name == "write_file" {
		if d := buildWriteDiff(rawInput); d != "" {
			detail = d
			if path := extractWritePath(rawInput); path != "" {
				prompt = "approve write to " + path + "?"
			} else {
				prompt = "approve write?"
			}
		}
	}

	if a.Policy != nil {
		req := permission.Request{Tool: name, Input: rawInput, Prompt: prompt, Detail: detail}
		if !a.Policy.Check(req) {
			debug.Recordfc(reqID, src, debug.LevelWarn, "denied by %s: %s", a.Policy.Name(), name)
			return "user denied this tool call", true
		}
	}

	start := time.Now()
	result, isErr = a.Tools.Execute(ctx, name, rawInput)
	elapsed := time.Since(start).Round(time.Millisecond)
	level := debug.LevelInfo
	verdict := fmt.Sprintf("← %s (%v, %d bytes)", name, elapsed, len(result))
	if isErr {
		level = debug.LevelError
		verdict = fmt.Sprintf("← %s error (%v): %s", name, elapsed, truncate(result, 200))
	}
	debug.Recordpc(reqID, src, level, verdict, result)
	return result, isErr
}

// compactorName returns a short label for whichever compaction strategy is
// active. Used in debug-log entries so it's obvious what ran.
func (a *Agent) compactorName() string {
	if a.Compactor == nil {
		return "none"
	}
	return fmt.Sprintf("%T", a.Compactor)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// extractWritePath pulls the path out of a write_file tool input so the
// approval prompt can name the target file. Returns "" on any parse
// failure — the caller falls back to a generic prompt.
func extractWritePath(rawInput string) string {
	var in struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal([]byte(rawInput), &in); err != nil {
		return ""
	}
	return in.Path
}

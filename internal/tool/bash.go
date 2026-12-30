package tool

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"sync"

	"github.com/hmpippo/building-my-own-coding-agent/internal/api"
)

// maxBashCaptureBytes bounds how much raw output bash keeps in memory.
// The agent loop caps what reaches the model at api.MaxToolResultBytes; this
// much larger cap exists so a command like `yes` is stopped instead of
// filling RAM or streaming forever.
const maxBashCaptureBytes = 1 << 20

type BashTool struct{}

func init() { Default.Register(&BashTool{}) }

func (BashTool) Definition() api.ToolDef {
	return api.ToolDef{
		Name:        "bash",
		Description: "Run a shell command. Returns combined stdout and stderr.",
		InputSchema: map[string]any{
			"command": map[string]any{
				"type":        "string",
				"description": "The shell command to execute.",
			},
		},
		Required: []string{"command"},
	}
}

func (BashTool) Execute(ctx context.Context, rawInput string) (string, bool) {
	var in struct {
		Command string `json:"command"`
	}
	if err := json.Unmarshal([]byte(rawInput), &in); err != nil {
		return fmt.Sprintf("invalid tool input: %v", err), true
	}
	// Cancel the child ourselves once the capture cap is hit, so a runaway
	// producer dies instead of being drained into a discarding writer forever.
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	capture := &limitedBuffer{limit: maxBashCaptureBytes, onOverflow: cancel}
	cmd := exec.CommandContext(runCtx, "sh", "-c", in.Command)
	configureProcessGroup(cmd)
	cmd.Stdout = capture
	cmd.Stderr = capture
	err := cmd.Run()
	out := capture.String()
	if capture.truncated() {
		out += fmt.Sprintf("\n[output truncated at %s; command stopped]", humanBytes(maxBashCaptureBytes))
		if ctx.Err() == nil && runCtx.Err() != nil {
			// We cancelled the command because of the cap; its signal-kill
			// exit is expected, not a tool failure.
			return out, false
		}
	}
	if err != nil {
		return fmt.Sprintf("%s\n[exit error: %v]", out, err), true
	}
	return out, false
}

// limitedBuffer keeps the first limit bytes written and discards the rest,
// counting everything. Safe for concurrent writes because os/exec copies
// stdout and stderr from separate goroutines.
type limitedBuffer struct {
	mu         sync.Mutex
	buf        bytes.Buffer
	limit      int
	total      int
	onOverflow func()
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	overflowed := b.total <= b.limit && b.total+len(p) > b.limit
	b.total += len(p)
	if rem := b.limit - b.buf.Len(); rem > 0 {
		c := p
		if len(c) > rem {
			c = c[:rem]
		}
		b.buf.Write(c)
	}
	b.mu.Unlock()
	if overflowed && b.onOverflow != nil {
		b.onOverflow()
	}
	return len(p), nil
}

func (b *limitedBuffer) truncated() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.total > b.limit
}

func (b *limitedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

package api

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestClampTextUnderLimitUnchanged(t *testing.T) {
	s := "hello world"
	if got := ClampText(s, len(s)); got != s {
		t.Errorf("ClampText changed a string at the limit: %q", got)
	}
	if got := ClampText(s, 0); got != s {
		t.Errorf("ClampText with max<=0 changed the string: %q", got)
	}
}

func TestClampTextKeepsHeadAndTail(t *testing.T) {
	s := "HEAD-" + strings.Repeat("x", 1000) + "-TAIL"
	got := ClampText(s, 200)
	if !strings.HasPrefix(got, "HEAD-") {
		t.Errorf("missing head: %.40q", got)
	}
	if !strings.HasSuffix(got, "-TAIL") {
		t.Errorf("missing tail: %.40q", got)
	}
	if !strings.Contains(got, "truncated: kept first") {
		t.Errorf("missing truncation marker: %q", got)
	}
	if len(got) > 200 {
		t.Errorf("clamped output too long: %d bytes", len(got))
	}
	if again := ClampText(got, 200); again != got {
		t.Errorf("ClampText is not idempotent at the cap")
	}
}

func TestClampTextDoesNotSplitRunes(t *testing.T) {
	s := strings.Repeat("é", 500) // 2 bytes each
	got := ClampText(s, 101)      // odd cut inside a rune without adjustment
	if !utf8.ValidString(got) {
		t.Errorf("clamped text is not valid UTF-8")
	}
}

func TestClampMessageBoundsEachToolResult(t *testing.T) {
	m := Message{Role: RoleUser, Content: []Block{
		{Type: BlockToolResult, ToolUseID: "a", ToolResult: strings.Repeat("a", MaxToolResultBytes*2)},
		{Type: BlockToolResult, ToolUseID: "b", ToolResult: "small"},
	}}
	out, changed := ClampMessage(m)
	if !changed {
		t.Fatal("expected change")
	}
	if len(out.Content[0].ToolResult) > MaxToolResultBytes {
		t.Errorf("tool result not clamped: %d bytes", len(out.Content[0].ToolResult))
	}
	if out.Content[1].ToolResult != "small" {
		t.Errorf("small result altered: %q", out.Content[1].ToolResult)
	}
}

func TestClampMessageSplitsWholeMessageBudget(t *testing.T) {
	// Four max-size tool results sum to 128 KiB, over the 64 KiB message cap.
	var blocks []Block
	for i := 0; i < 4; i++ {
		blocks = append(blocks, Block{
			Type:       BlockToolResult,
			ToolResult: strings.Repeat("r", MaxToolResultBytes),
		})
	}
	out, changed := ClampMessage(Message{Role: RoleUser, Content: blocks})
	if !changed {
		t.Fatal("expected change")
	}
	budget := MaxMessageBytes / 4
	if budget < maxMessageToolResultFloor {
		budget = maxMessageToolResultFloor
	}
	for i, b := range out.Content {
		// Marker adds a fixed number of bytes; allow slack for it.
		if len(b.ToolResult) > budget {
			t.Errorf("block %d is %d bytes, over shared budget %d", i, len(b.ToolResult), budget)
		}
	}
}

func TestClampMessageDoesNotMutateInput(t *testing.T) {
	big := strings.Repeat("z", MaxToolResultBytes+100)
	m := Message{Role: RoleUser, Content: []Block{{Type: BlockToolResult, ToolResult: big}}}
	_, changed := ClampMessage(m)
	if !changed {
		t.Fatal("expected change")
	}
	if m.Content[0].ToolResult != big {
		t.Error("ClampMessage mutated its input")
	}
}

func TestClampMessageIsDeterministic(t *testing.T) {
	big := strings.Repeat("abc", MaxToolResultBytes) + "tail"
	m := Message{Role: RoleUser, Content: []Block{{Type: BlockToolResult, ToolResult: big}}}
	a, _ := ClampMessage(m)
	b, _ := ClampMessage(m)
	if a.Content[0].ToolResult != b.Content[0].ToolResult {
		t.Error("ClampMessage is not deterministic across calls")
	}
}

func TestClampMessagesReportsChanged(t *testing.T) {
	msgs := []Message{
		{Role: RoleUser, Content: []Block{{Type: BlockText, Text: "hi"}}},
		{Role: RoleAssistant, Content: []Block{{Type: BlockText, Text: "hello"}}},
	}
	out, changed := ClampMessages(msgs)
	if changed {
		t.Error("small history reported as changed")
	}
	if len(out) != len(msgs) || out[0].Content[0].Text != "hi" {
		t.Errorf("output mismatch: %+v", out)
	}
}

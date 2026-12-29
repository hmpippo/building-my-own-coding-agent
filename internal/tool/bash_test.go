package tool

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func bashInput(t *testing.T, command string) string {
	t.Helper()
	b, err := json.Marshal(map[string]string{"command": command})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestBashReturnsOutput(t *testing.T) {
	out, isErr := BashTool{}.Execute(context.Background(), bashInput(t, "echo hello"))
	if isErr {
		t.Fatalf("unexpected error: %s", out)
	}
	if strings.TrimSpace(out) != "hello" {
		t.Errorf("out = %q, want hello", out)
	}
}

func TestBashReportsExitError(t *testing.T) {
	out, isErr := BashTool{}.Execute(context.Background(), bashInput(t, "echo oops; exit 3"))
	if !isErr {
		t.Fatalf("expected error result, got %q", out)
	}
	if !strings.Contains(out, "oops") || !strings.Contains(out, "[exit error:") {
		t.Errorf("missing output or exit error: %q", out)
	}
}

func TestBashCapsRunawayOutput(t *testing.T) {
	// `yes` never exits on its own; the cap must stop it and return quickly.
	out, isErr := BashTool{}.Execute(context.Background(), bashInput(t, "yes"))
	if isErr {
		t.Errorf("cap-kill should not count as a tool error: %.100q", out)
	}
	if len(out) > maxBashCaptureBytes+200 {
		t.Errorf("captured %d bytes, over cap %d", len(out), maxBashCaptureBytes)
	}
	if !strings.Contains(out, "output truncated at") {
		t.Errorf("missing truncation marker: %.200q", out)
	}
}

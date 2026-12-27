package agent

import (
	"context"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/hmpippo/building-my-own-coding-agent/internal/api"
	"github.com/hmpippo/building-my-own-coding-agent/internal/permission"
	"github.com/hmpippo/building-my-own-coding-agent/internal/tool"
)

func TestExecuteToolPrintsCallAndResultSummary(t *testing.T) {
	reg := tool.NewRegistry()
	reg.Register(echoTool{})
	a := newTestAgent(nil)
	a.Tools = reg
	a.Policy = permission.AlwaysAllow{}

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	orig := os.Stdout
	os.Stdout = w
	a.executeTool(context.Background(), "echo", `{"x":1}`)
	os.Stdout = orig
	w.Close()
	out, _ := io.ReadAll(r)
	r.Close()

	got := string(out)
	for _, want := range []string{
		api.FormatToolCall("echo", `{"x":1}`),
		api.FormatToolResult(`{"x":1}`, false),
	} {
		if !strings.Contains(got, want) {
			t.Errorf("live tool output missing %q:\n%s", want, got)
		}
	}
}

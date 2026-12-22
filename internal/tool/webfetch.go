package tool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/hmpippo/building-my-own-coding-agent/internal/api"
)

type WebFetchTool struct {
	timeout time.Duration
}

func init() { Default.Register(&WebFetchTool{timeout: 30 * time.Second}) }

func (WebFetchTool) Definition() api.ToolDef {
	return api.ToolDef{
		Name:        "web_fetch",
		Description: "Fetch the contents of a web page at the given URL.",
		InputSchema: map[string]any{
			"url": map[string]any{
				"type":        "string",
				"description": "URL of the web page to fetch.",
			},
		},
		Required: []string{"url"},
	}
}

func (t WebFetchTool) Execute(ctx context.Context, rawInput string) (string, bool) {
	var in struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal([]byte(rawInput), &in); err != nil {
		return fmt.Sprintf("invalid tool input: %v", err), true
	}

	// Derive the timeout from the caller's context so a user interrupt
	// (parent cancel) aborts the request just as promptly as the deadline.
	ctx, cancel := context.WithTimeout(ctx, t.timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, in.URL, nil)
	if err != nil {
		return fmt.Sprintf("failed to build request: %v", err), true
	}
	resp, err := (&http.Client{}).Do(req)
	if err != nil {
		return fetchErr(ctx, t.timeout, "failed to fetch URL", err), true
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Sprintf("failed to fetch URL: status code %d", resp.StatusCode), true
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return fetchErr(ctx, t.timeout, "failed to read response body", err), true
	}
	return string(body), false
}

// fetchErr reports cancellation and timeout distinctly from ordinary
// transport errors so the model can tell why the fetch didn't finish.
func fetchErr(ctx context.Context, timeout time.Duration, prefix string, err error) string {
	switch {
	case errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled):
		return "web_fetch cancelled"
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded):
		return fmt.Sprintf("web_fetch timed out after %v", timeout)
	default:
		return fmt.Sprintf("%s: %v", prefix, err)
	}
}

// A tiny MCP server exposing one tool: current_time, with an optional
// IANA timezone argument. Speaks stdio — the harness launches it as a
// subprocess (see mcp.json) and talks newline-delimited JSON over its
// stdin/stdout. Never log to stdout; it carries the protocol.
//
// Run standalone (it will just wait for a client on stdin):
//
//	go run ./examples/time-mcp
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"time"
	_ "time/tzdata" // embed zoneinfo so LoadLocation works without system tzdata

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type input struct {
	Timezone string `json:"timezone,omitempty" jsonschema:"IANA timezone name, e.g. Asia/Tokyo or Europe/Berlin. Omit for the server's local time."`
}

func currentTime(_ context.Context, _ *mcp.CallToolRequest, in input) (*mcp.CallToolResult, any, error) {
	loc := time.Local
	if in.Timezone != "" {
		var err error
		loc, err = time.LoadLocation(in.Timezone)
		if err != nil {
			// Returned as an error so the SDK marks the result IsError; the
			// model reads the message and can retry with a valid zone.
			return nil, nil, fmt.Errorf("unknown timezone %q: %w", in.Timezone, err)
		}
	}
	now := time.Now().In(loc)
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{
			Text: fmt.Sprintf("%s (%s)", now.Format(time.RFC3339), loc.String()),
		}},
	}, nil, nil
}

func main() {
	srv := mcp.NewServer(&mcp.Implementation{Name: "time", Version: "0.1.0"}, nil)
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "current_time",
		Description: "Returns the current time, optionally in a given IANA timezone.",
	}, currentTime)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := srv.Run(ctx, &mcp.StdioTransport{}); err != nil {
		fmt.Fprintf(os.Stderr, "time-mcp: %v\n", err)
		os.Exit(1)
	}
}

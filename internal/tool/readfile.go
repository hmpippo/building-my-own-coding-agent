package tool

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/hmpippo/building-my-own-coding-agent/internal/api"
)

const (
	defaultReadLimitLines = 200
	maxReadLimitLines     = 2000
	defaultMaxLineBytes   = 2000
	defaultMaxResultBytes = 32 << 10
)

type ReadFileTool struct {
	maxLineBytes int // bytes per line before clipping; <= 0 uses default
	maxBytes     int // total output bytes per page; <= 0 uses default
}

func init() { Default.Register(&ReadFileTool{}) }

func (ReadFileTool) Definition() api.ToolDef {
	return api.ToolDef{
		Name: "read_file",
		Description: "Read a file with 1-based line numbers. Supports pagination: " +
			"pass offset and limit to read another slice. Defaults to 200 lines; " +
			"when more lines remain, the output ends with the next offset to use.",
		InputSchema: map[string]any{
			"path": map[string]any{
				"type":        "string",
				"description": "Path to the file to read.",
			},
			"offset": map[string]any{
				"type":        "integer",
				"description": "1-based line number to start reading from (default 1).",
			},
			"limit": map[string]any{
				"type":        "integer",
				"description": fmt.Sprintf("Maximum number of lines to return (default %d, max %d).", defaultReadLimitLines, maxReadLimitLines),
			},
		},
		Required: []string{"path"},
	}
}

func (t ReadFileTool) Execute(_ context.Context, rawInput string) (string, bool) {
	var in struct {
		Path   string `json:"path"`
		Offset *int   `json:"offset"`
		Limit  *int   `json:"limit"`
	}
	if err := json.Unmarshal([]byte(rawInput), &in); err != nil {
		return fmt.Sprintf("invalid tool input: %v", err), true
	}

	start := 1
	if in.Offset != nil {
		start = *in.Offset
	}
	if start < 1 {
		return fmt.Sprintf("invalid offset %d: must be >= 1", start), true
	}
	limit := defaultReadLimitLines
	if in.Limit != nil {
		limit = *in.Limit
	}
	if limit < 1 {
		return fmt.Sprintf("invalid limit %d: must be >= 1", limit), true
	}
	if limit > maxReadLimitLines {
		limit = maxReadLimitLines
	}

	maxLine := t.maxLineBytes
	if maxLine <= 0 {
		maxLine = defaultMaxLineBytes
	}
	maxTotal := t.maxBytes
	if maxTotal <= 0 {
		maxTotal = defaultMaxResultBytes
	}

	f, err := os.Open(in.Path)
	if err != nil {
		return err.Error(), true
	}
	defer f.Close()

	// Stream line by line instead of reading the whole file: memory stays
	// bounded by the page limits even for huge files. We keep scanning after
	// the page is full so the footer can report the true total line count.
	r := bufio.NewReader(f)
	var out strings.Builder
	lineNo, lastIncluded, showedLines := 0, 0, 0
	pageFull := false

	for {
		raw, readErr := r.ReadString('\n')
		if readErr != nil && readErr != io.EOF {
			return fmt.Sprintf("failed to read %s: %v", in.Path, readErr), true
		}
		if len(raw) > 0 {
			lineNo++
			if lineNo >= start && showedLines < limit && !pageFull {
				line := strings.TrimSuffix(raw, "\n")
				line = strings.TrimSuffix(line, "\r")
				formatted := fmt.Sprintf("%6d\t%s\n", lineNo, clipLine(line, maxLine))
				if showedLines == 0 || out.Len()+len(formatted) <= maxTotal {
					out.WriteString(formatted)
					showedLines++
					lastIncluded = lineNo
				} else {
					pageFull = true
				}
			}
		}
		if readErr == io.EOF {
			break
		}
	}

	if lineNo == 0 && start == 1 {
		return "", false
	}
	if start > lineNo {
		return fmt.Sprintf("offset %d is beyond end of file (%d lines)", start, lineNo), true
	}

	text := strings.TrimSuffix(out.String(), "\n")
	if lastIncluded < lineNo {
		text += fmt.Sprintf("\n\n[showing lines %d-%d of %d; call read_file with offset=%d to continue]",
			start, lastIncluded, lineNo, lastIncluded+1)
	}
	return text, false
}

func clipLine(line string, max int) string {
	if len(line) <= max {
		return line
	}
	cut := max
	for cut > 0 && (line[cut]&0xC0) == 0x80 {
		cut--
	}
	return line[:cut] + " … [line truncated]"
}

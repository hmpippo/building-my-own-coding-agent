package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTempFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.txt")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func readFileInput(t *testing.T, in map[string]any) string {
	t.Helper()
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestReadFileDefaultNumbersAllLines(t *testing.T) {
	path := writeTempFile(t, "alpha\nbeta\ngamma\n")
	tool := ReadFileTool{}
	out, isErr := tool.Execute(context.Background(), readFileInput(t, map[string]any{"path": path}))
	if isErr {
		t.Fatalf("unexpected error result: %s", out)
	}
	want := fmt.Sprintf("%6d\talpha\n%6d\tbeta\n%6d\tgamma", 1, 2, 3)
	if out != want {
		t.Errorf("result =\n%q\nwant\n%q", out, want)
	}
}

func TestReadFileOffsetLimitAndFooter(t *testing.T) {
	var sb strings.Builder
	for i := 1; i <= 10; i++ {
		fmt.Fprintf(&sb, "line %d\n", i)
	}
	path := writeTempFile(t, sb.String())

	tool := ReadFileTool{}
	out, isErr := tool.Execute(context.Background(), readFileInput(t, map[string]any{
		"path": path, "offset": 3, "limit": 4,
	}))
	if isErr {
		t.Fatalf("unexpected error result: %s", out)
	}
	want := fmt.Sprintf("%6d\tline 3\n%6d\tline 4\n%6d\tline 5\n%6d\tline 6", 3, 4, 5, 6) +
		"\n\n[showing lines 3-6 of 10; call read_file with offset=7 to continue]"
	if out != want {
		t.Errorf("result =\n%q\nwant\n%q", out, want)
	}
}

func TestReadFileLastPageHasNoFooter(t *testing.T) {
	var sb strings.Builder
	for i := 1; i <= 10; i++ {
		fmt.Fprintf(&sb, "line %d\n", i)
	}
	path := writeTempFile(t, sb.String())

	tool := ReadFileTool{}
	out, isErr := tool.Execute(context.Background(), readFileInput(t, map[string]any{
		"path": path, "offset": 9, "limit": 5,
	}))
	if isErr {
		t.Fatalf("unexpected error result: %s", out)
	}
	if strings.Contains(out, "[showing lines") {
		t.Errorf("last page should not have continuation footer: %q", out)
	}
	if !strings.Contains(out, "line 9") || !strings.Contains(out, "line 10") {
		t.Errorf("result missing tail lines: %q", out)
	}
}

func TestReadFileDefaultLimitPaginates(t *testing.T) {
	var sb strings.Builder
	for i := 1; i <= 250; i++ {
		fmt.Fprintf(&sb, "row %d\n", i)
	}
	path := writeTempFile(t, sb.String())

	tool := ReadFileTool{}
	out, isErr := tool.Execute(context.Background(), readFileInput(t, map[string]any{"path": path}))
	if isErr {
		t.Fatalf("unexpected error result: %s", out)
	}
	if !strings.Contains(out, "[showing lines 1-200 of 250; call read_file with offset=201 to continue]") {
		t.Errorf("result missing default-limit footer:\n%s", out)
	}
}

func TestReadFileLimitIsClampedToMax(t *testing.T) {
	var sb strings.Builder
	for i := 1; i <= maxReadLimitLines+100; i++ {
		fmt.Fprintf(&sb, "row %d\n", i)
	}
	path := writeTempFile(t, sb.String())

	tool := ReadFileTool{}
	out, isErr := tool.Execute(context.Background(), readFileInput(t, map[string]any{
		"path": path, "limit": 99999,
	}))
	if isErr {
		t.Fatalf("unexpected error result: %s", out)
	}
	if !strings.Contains(out, fmt.Sprintf("[showing lines 1-%d of %d; call read_file with offset=%d to continue]",
		maxReadLimitLines, maxReadLimitLines+100, maxReadLimitLines+1)) {
		t.Errorf("result missing clamped-limit footer:\n%s", out)
	}
}

func TestReadFileInvalidParamsAndMissingFile(t *testing.T) {
	path := writeTempFile(t, "only\nthree\nlines\n")
	tool := ReadFileTool{}
	cases := []struct {
		name string
		in   map[string]any
		want string
	}{
		{"zero offset", map[string]any{"path": path, "offset": 0}, "invalid offset"},
		{"negative offset", map[string]any{"path": path, "offset": -1}, "invalid offset"},
		{"zero limit", map[string]any{"path": path, "limit": 0}, "invalid limit"},
		{"negative limit", map[string]any{"path": path, "limit": -5}, "invalid limit"},
		{"offset past EOF", map[string]any{"path": path, "offset": 10}, "beyond end of file (3 lines)"},
		{"missing file", map[string]any{"path": filepath.Join(t.TempDir(), "nope.txt")}, "no such file"},
	}
	for _, tc := range cases {
		out, isErr := tool.Execute(context.Background(), readFileInput(t, tc.in))
		if !isErr {
			t.Errorf("%s: expected error result, got %q", tc.name, out)
			continue
		}
		if !strings.Contains(out, tc.want) {
			t.Errorf("%s: result = %q, want %q", tc.name, out, tc.want)
		}
	}
}

func TestReadFileEmptyFile(t *testing.T) {
	path := writeTempFile(t, "")
	tool := ReadFileTool{}
	out, isErr := tool.Execute(context.Background(), readFileInput(t, map[string]any{"path": path}))
	if isErr {
		t.Fatalf("unexpected error result: %q", out)
	}
	if out != "" {
		t.Errorf("result = %q, want empty", out)
	}

	out, isErr = tool.Execute(context.Background(), readFileInput(t, map[string]any{"path": path, "offset": 2}))
	if !isErr || !strings.Contains(out, "beyond end of file") {
		t.Errorf("offset on empty file: got (%q, %v), want beyond-EOF error", out, isErr)
	}
}

func TestReadFileNoTrailingNewlineAndCRLF(t *testing.T) {
	path := writeTempFile(t, "one\r\ntwo")
	tool := ReadFileTool{}
	out, isErr := tool.Execute(context.Background(), readFileInput(t, map[string]any{"path": path}))
	if isErr {
		t.Fatalf("unexpected error result: %s", out)
	}
	want := fmt.Sprintf("%6d\tone\n%6d\ttwo", 1, 2)
	if out != want {
		t.Errorf("result = %q, want %q", out, want)
	}
}

func TestReadFileClipsLongLine(t *testing.T) {
	path := writeTempFile(t, strings.Repeat("x", 500)+"\n")
	tool := ReadFileTool{maxLineBytes: 20}
	out, isErr := tool.Execute(context.Background(), readFileInput(t, map[string]any{"path": path}))
	if isErr {
		t.Fatalf("unexpected error result: %s", out)
	}
	if !strings.Contains(out, "… [line truncated]") {
		t.Errorf("result missing line-truncation marker: %q", out)
	}
	if strings.Count(out, "x") != 20 {
		t.Errorf("result kept %d content chars, want 20: %q", strings.Count(out, "x"), out)
	}
}

func TestReadFileByteCapStopsPage(t *testing.T) {
	var sb strings.Builder
	for i := 1; i <= 10; i++ {
		fmt.Fprintf(&sb, "line %d\n", i)
	}
	path := writeTempFile(t, sb.String())

	tool := ReadFileTool{maxBytes: 60}
	out, isErr := tool.Execute(context.Background(), readFileInput(t, map[string]any{"path": path}))
	if isErr {
		t.Fatalf("unexpected error result: %s", out)
	}
	if !strings.Contains(out, "[showing lines 1-4 of 10; call read_file with offset=5 to continue]") {
		t.Errorf("result missing byte-cap footer:\n%s", out)
	}
	// Even when the first line alone exceeds the cap, it must be returned
	// (clipped by maxLineBytes) so the model makes progress.
	tool = ReadFileTool{maxBytes: 10}
	out, isErr = tool.Execute(context.Background(), readFileInput(t, map[string]any{"path": path}))
	if isErr {
		t.Fatalf("unexpected error result: %s", out)
	}
	if !strings.Contains(out, "line 1") || !strings.Contains(out, "offset=2") {
		t.Errorf("first oversized line should still be returned:\n%s", out)
	}
}

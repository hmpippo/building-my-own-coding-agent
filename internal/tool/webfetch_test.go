package tool

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func webFetchInput(t *testing.T, url string) string {
	t.Helper()
	b, err := json.Marshal(map[string]string{"url": url})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestWebFetchSuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("hello world"))
	}))
	defer srv.Close()

	tool := WebFetchTool{timeout: time.Second}
	out, isErr := tool.Execute(context.Background(), webFetchInput(t, srv.URL))
	if isErr {
		t.Fatalf("unexpected error result: %s", out)
	}
	if out != "hello world" {
		t.Errorf("result = %q, want %q", out, "hello world")
	}
}

func TestWebFetchNon200(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	tool := WebFetchTool{timeout: time.Second}
	out, isErr := tool.Execute(context.Background(), webFetchInput(t, srv.URL))
	if !isErr {
		t.Fatalf("expected error result, got %q", out)
	}
	if !strings.Contains(out, "status code 500") {
		t.Errorf("result = %q, want status code mention", out)
	}
}

func TestWebFetchInvalidInput(t *testing.T) {
	tool := WebFetchTool{timeout: time.Second}
	out, isErr := tool.Execute(context.Background(), "{not json")
	if !isErr {
		t.Fatalf("expected error result, got %q", out)
	}
	if !strings.Contains(out, "invalid tool input") {
		t.Errorf("result = %q, want invalid input mention", out)
	}
}

// The tool's own timeout must fire even when the caller's context has no
// deadline, and it must cover the whole request including the body.
func TestWebFetchTimeout(t *testing.T) {
	handlerDone := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(handlerDone)
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}))
	defer srv.Close()

	tool := WebFetchTool{timeout: 50 * time.Millisecond}
	start := time.Now()
	out, isErr := tool.Execute(context.Background(), webFetchInput(t, srv.URL))
	elapsed := time.Since(start)

	if !isErr {
		t.Fatalf("expected error result, got %q", out)
	}
	if !strings.Contains(out, "timed out") {
		t.Errorf("result = %q, want timeout mention", out)
	}
	if elapsed > time.Second {
		t.Errorf("Execute took %v, should time out promptly", elapsed)
	}
	select {
	case <-handlerDone:
	case <-time.After(time.Second):
		t.Error("server request was not cancelled when the tool timed out")
	}
}

// Cancelling the caller's context (the user hitting Esc mid-turn) must abort
// the in-flight fetch immediately, not wait for the 30s timeout.
func TestWebFetchCancelledByParent(t *testing.T) {
	handlerDone := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(handlerDone)
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()

	tool := WebFetchTool{timeout: 30 * time.Second}
	start := time.Now()
	out, isErr := tool.Execute(ctx, webFetchInput(t, srv.URL))
	elapsed := time.Since(start)

	if !isErr {
		t.Fatalf("expected error result, got %q", out)
	}
	if !strings.Contains(out, "cancelled") {
		t.Errorf("result = %q, want cancel mention", out)
	}
	if elapsed > time.Second {
		t.Errorf("Execute took %v, should return promptly on cancel", elapsed)
	}
	select {
	case <-handlerDone:
	case <-time.After(time.Second):
		t.Error("server request was not cancelled when the parent context was cancelled")
	}
}

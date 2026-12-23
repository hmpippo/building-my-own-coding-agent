package tool

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const testArticleHTML = `<!doctype html>
<html>
<head><title>Test Article</title></head>
<body>
<nav>NAVIGATION_SHOULD_NOT_APPEAR</nav>
<article>
<h1>Understanding Compaction</h1>
<p>Compaction keeps the conversation within the model's context window by removing or shrinking material that is no longer needed. A good strategy balances information retention against token cost, and it must never separate a tool call from its result.</p>
<p>Readability-style extraction scores blocks of text using punctuation density, link density, and class hints. Paragraphs with lots of prose tend to win, while navigation menus and footers lose because of all the short link-heavy entries they contain.</p>
<p>Converting the winning content to Markdown preserves headings, lists, and links without the noise of raw HTML tags. For more details see the <a href="/more">documentation</a>.</p>
<ul><li>first item</li><li>second item</li></ul>
</article>
<aside>ASIDE_SHOULD_NOT_APPEAR</aside>
<footer>FOOTER_SHOULD_NOT_APPEAR</footer>
<script>var SCRIPT_SHOULD_NOT_APPEAR = true;</script>
</body>
</html>`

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

func TestWebFetchExtractsArticleMarkdown(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(testArticleHTML))
	}))
	defer srv.Close()

	tool := WebFetchTool{timeout: time.Second}
	out, isErr := tool.Execute(context.Background(), webFetchInput(t, srv.URL))
	if isErr {
		t.Fatalf("unexpected error result: %s", out)
	}
	for _, want := range []string{
		"Title: Test Article",
		"URL: " + srv.URL,
		"Understanding Compaction",
		"Readability-style extraction",
		srv.URL + "/more",
		"first item",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("result missing %q:\n%s", want, out)
		}
	}
	for _, unwanted := range []string{
		"NAVIGATION_SHOULD_NOT_APPEAR",
		"ASIDE_SHOULD_NOT_APPEAR",
		"FOOTER_SHOULD_NOT_APPEAR",
		"SCRIPT_SHOULD_NOT_APPEAR",
		"<script>",
		"<nav>",
	} {
		if strings.Contains(out, unwanted) {
			t.Errorf("result still contains boilerplate %q:\n%s", unwanted, out)
		}
	}
}

func TestWebFetchDecodesNonUTF8(t *testing.T) {
	page := `<html><head><title>Café Menu</title></head><body><article>` +
		`<h1>Café Menu</h1>` +
		`<p>This résumé describes a café with excellent coffee and pastries. ` +
		`Every morning the café serves fresh bread, and the résumé of the owner ` +
		`is printed on the wall for everyone to read.</p>` +
		`<p>The café opens early, and visitors say the résumé is the best part of the visit. ` +
		`Please enjoy the café and share this résumé with friends and family.</p>` +
		`</article></body></html>`
	latin1 := bytes.ReplaceAll([]byte(page), []byte("é"), []byte{0xe9})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=iso-8859-1")
		_, _ = w.Write(latin1)
	}))
	defer srv.Close()

	tool := WebFetchTool{timeout: time.Second}
	out, isErr := tool.Execute(context.Background(), webFetchInput(t, srv.URL))
	if isErr {
		t.Fatalf("unexpected error result: %s", out)
	}
	if !strings.Contains(out, "café") || !strings.Contains(out, "résumé") {
		t.Errorf("result not decoded to UTF-8:\n%s", out)
	}
}

func TestWebFetchJSONPassthrough(t *testing.T) {
	const body = `{"ok": true}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	tool := WebFetchTool{timeout: time.Second}
	out, isErr := tool.Execute(context.Background(), webFetchInput(t, srv.URL))
	if isErr {
		t.Fatalf("unexpected error result: %s", out)
	}
	if out != body {
		t.Errorf("result = %q, want %q", out, body)
	}
}

func TestWebFetchUnsupportedContentType(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/pdf")
		_, _ = w.Write([]byte("%PDF-1.4 binary"))
	}))
	defer srv.Close()

	tool := WebFetchTool{timeout: time.Second}
	out, isErr := tool.Execute(context.Background(), webFetchInput(t, srv.URL))
	if !isErr {
		t.Fatalf("expected error result, got %q", out)
	}
	if !strings.Contains(out, "unsupported content type: application/pdf") {
		t.Errorf("result = %q, want unsupported content type mention", out)
	}
}

func TestWebFetchInvalidScheme(t *testing.T) {
	tool := WebFetchTool{timeout: time.Second}
	for _, raw := range []string{"file:///etc/passwd", "ftp://example.com/", "not a url"} {
		out, isErr := tool.Execute(context.Background(), webFetchInput(t, raw))
		if !isErr {
			t.Errorf("%q: expected error result, got %q", raw, out)
			continue
		}
		if !strings.Contains(out, "invalid URL") {
			t.Errorf("%q: result = %q, want invalid URL mention", raw, out)
		}
	}
}

func TestWebFetchTruncatesOutput(t *testing.T) {
	body := strings.Repeat("line of text for truncation test\n", 100)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	tool := WebFetchTool{timeout: time.Second, maxOutput: 200}
	out, isErr := tool.Execute(context.Background(), webFetchInput(t, srv.URL))
	if isErr {
		t.Fatalf("unexpected error result: %s", out)
	}
	if !strings.HasPrefix(out, "line of text") {
		t.Errorf("result did not keep head of content: %q", out)
	}
	if !strings.Contains(out, "[truncated: showing first") || !strings.Contains(out, "from "+srv.URL) {
		t.Errorf("result missing truncation marker with source URL:\n%s", out)
	}
	if len(out) >= len(body) {
		t.Errorf("result length %d not smaller than original %d", len(out), len(body))
	}
}

func TestWebFetchCapsDownload(t *testing.T) {
	body := strings.Repeat("x", 2000)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	tool := WebFetchTool{timeout: time.Second, maxDownload: 64}
	out, isErr := tool.Execute(context.Background(), webFetchInput(t, srv.URL))
	if isErr {
		t.Fatalf("unexpected error result: %s", out)
	}
	if !strings.Contains(out, "download capped at 64 B from "+srv.URL) {
		t.Errorf("result missing download cap marker:\n%s", out)
	}
}

func TestWebFetchNoReadableContent(t *testing.T) {
	const page = `<html><head><title>App</title></head><body>` +
		`<div id="root"></div><script>renderApp()</script></body></html>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(page))
	}))
	defer srv.Close()

	tool := WebFetchTool{timeout: time.Second}
	out, isErr := tool.Execute(context.Background(), webFetchInput(t, srv.URL))
	if isErr {
		t.Fatalf("unexpected error result: %s", out)
	}
	if !strings.Contains(out, "no readable text") {
		t.Errorf("result = %q, want no readable text note", out)
	}
}

func TestWebFetchReportsFinalURLAfterRedirect(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/old" {
			http.Redirect(w, r, "/new", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(testArticleHTML))
	}))
	defer srv.Close()

	tool := WebFetchTool{timeout: time.Second}
	out, isErr := tool.Execute(context.Background(), webFetchInput(t, srv.URL+"/old"))
	if isErr {
		t.Fatalf("unexpected error result: %s", out)
	}
	if !strings.Contains(out, "URL: "+srv.URL+"/new") {
		t.Errorf("result does not report final URL:\n%s", out)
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

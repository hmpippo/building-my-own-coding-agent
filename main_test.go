package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/hmpippo/building-my-own-coding-agent/internal/agent"
	"github.com/hmpippo/building-my-own-coding-agent/internal/api"
	"github.com/hmpippo/building-my-own-coding-agent/internal/credentials"
	"github.com/hmpippo/building-my-own-coding-agent/internal/memory"
	"github.com/hmpippo/building-my-own-coding-agent/internal/provider"
	"github.com/hmpippo/building-my-own-coding-agent/internal/ui"
)

// ctxErrProvider returns the context's error instead of a response, so tests
// can simulate the user cancelling the shutdown summary.
type ctxErrProvider struct{}

func (ctxErrProvider) Send(ctx context.Context, _ []api.Message, _ []api.ToolDef) (api.Response, error) {
	return api.Response{}, ctx.Err()
}
func (ctxErrProvider) Model() string   { return "ctx-error" }
func (ctxErrProvider) SetModel(string) {}

func newTestMemory(t *testing.T) (*memory.SessionFiles, string) {
	t.Helper()
	root := t.TempDir()
	mem, err := memory.NewSessionFiles(root)
	if err != nil {
		t.Fatalf("NewSessionFiles: %v", err)
	}
	return mem, root
}

// readOnlySession returns the contents of the single session file written by
// Close, failing when Close produced no file at all.
func readOnlySession(t *testing.T, root string) string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(root, "sessions", "*.md"))
	if err != nil {
		t.Fatalf("glob sessions: %v", err)
	}
	if len(files) != 1 {
		t.Fatalf("session files = %v, want exactly 1", files)
	}
	data, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatalf("read session: %v", err)
	}
	return string(data)
}

func TestSummarizeAndStore(t *testing.T) {
	history := []api.Message{
		{Role: api.RoleUser, Content: []api.Block{{Type: api.BlockText, Text: "fix the quit hook"}}},
		{Role: api.RoleAssistant, Content: []api.Block{{Type: api.BlockText, Text: "on it"}}},
	}

	t.Run("success writes the summary", func(t *testing.T) {
		mem, root := newTestMemory(t)
		p := provider.NewMockProvider(api.Response{
			StopReason: api.StopEndTurn,
			Content:    []api.Block{{Type: api.BlockText, Text: "Fixed the quit hook.\n\nTAGS: harness, memory"}},
		})
		stored, err := summarizeAndStore(context.Background(), mem, p, history)
		if err != nil || !stored {
			t.Fatalf("stored=%v err=%v, want true/nil", stored, err)
		}
		if err := mem.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		body := readOnlySession(t, root)
		if !strings.Contains(body, "Fixed the quit hook.") {
			t.Errorf("session missing summary:\n%s", body)
		}
		if !strings.Contains(body, "tags: harness, memory") {
			t.Errorf("session missing tags:\n%s", body)
		}
	})

	t.Run("no messages writes nothing", func(t *testing.T) {
		mem, root := newTestMemory(t)
		stored, err := summarizeAndStore(context.Background(), mem, ctxErrProvider{}, nil)
		if err != nil || stored {
			t.Fatalf("stored=%v err=%v, want false/nil", stored, err)
		}
		_ = mem.Close()
		files, _ := filepath.Glob(filepath.Join(root, "sessions", "*.md"))
		if len(files) != 0 {
			t.Fatalf("session files = %v, want none", files)
		}
	})

	t.Run("failure writes nothing", func(t *testing.T) {
		mem, root := newTestMemory(t)
		p := &provider.MockProvider{Err: errors.New("boom")}
		stored, err := summarizeAndStore(context.Background(), mem, p, history)
		if err == nil {
			t.Fatal("want the provider error back")
		}
		if stored {
			t.Fatal("a failed summary must not report anything stored")
		}
		if err := mem.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		files, _ := filepath.Glob(filepath.Join(root, "sessions", "*.md"))
		if len(files) != 0 {
			t.Fatalf("session files = %v, want none", files)
		}
	})

	t.Run("remember entries survive a failed summary", func(t *testing.T) {
		// The summary is best-effort; an explicit remember call is not.
		mem, root := newTestMemory(t)
		if err := mem.Save(context.Background(), memory.Entry{
			Kind:    memory.KindFact,
			Content: "prefers tabs",
		}); err != nil {
			t.Fatalf("Save fact: %v", err)
		}
		p := &provider.MockProvider{Err: errors.New("boom")}
		if stored, _ := summarizeAndStore(context.Background(), mem, p, history); stored {
			t.Fatal("failed summary must not report stored")
		}
		if err := mem.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		body := readOnlySession(t, root)
		if !strings.Contains(body, "prefers tabs") {
			t.Errorf("explicit remember entry was lost:\n%s", body)
		}
	})

	t.Run("cancel writes nothing", func(t *testing.T) {
		mem, root := newTestMemory(t)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		stored, err := summarizeAndStore(ctx, mem, ctxErrProvider{}, history)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if stored {
			t.Fatal("a skipped summary should not write a placeholder")
		}
		_ = mem.Close()
		files, _ := filepath.Glob(filepath.Join(root, "sessions", "*.md"))
		if len(files) != 0 {
			t.Fatalf("session files = %v, want none", files)
		}
	})
}

func TestParseStartupFlags(t *testing.T) {
	getenv := func(vars map[string]string) func(string) string {
		return func(name string) string { return vars[name] }
	}

	cases := []struct {
		name    string
		args    []string
		env     map[string]string
		want    startupConfig
		wantErr bool
	}{
		{
			name: "defaults",
			want: startupConfig{provider: "anthropic", tokenBudget: defaultTokenBudget},
		},
		{
			name: "env vars",
			env:  map[string]string{"LLM_PROVIDER": "openai", "LLM_MODEL": "gpt-5", "HARNESS_DEBUG": "yes", "HARNESS_TOKEN_BUDGET": "250000"},
			want: startupConfig{provider: "openai", model: "gpt-5", debug: true, tokenBudget: 250_000},
		},
		{
			name: "flags beat env",
			args: []string{"--provider", "openrouter", "--model", "openrouter/free", "--debug"},
			env:  map[string]string{"LLM_PROVIDER": "openai", "LLM_MODEL": "gpt-5"},
			want: startupConfig{provider: "openrouter", model: "openrouter/free", debug: true, providerExplicit: true, tokenBudget: defaultTokenBudget},
		},
		{
			name: "single dash is accepted",
			args: []string{"-provider", "mlx"},
			want: startupConfig{provider: "mlx", providerExplicit: true, tokenBudget: defaultTokenBudget},
		},
		{
			name: "vision env and flags",
			args: []string{"--vision-provider", "openai", "--vision-model", "gpt-4o"},
			env:  map[string]string{"HARNESS_VISION_PROVIDER": "mlx", "HARNESS_VISION_MODEL": "vl"},
			want: startupConfig{provider: "anthropic", visionProvider: "openai", visionModel: "gpt-4o", tokenBudget: defaultTokenBudget},
		},
		{
			name: "vision env only",
			env:  map[string]string{"HARNESS_VISION_PROVIDER": "mlx", "HARNESS_VISION_MODEL": "vl"},
			want: startupConfig{provider: "anthropic", visionProvider: "mlx", visionModel: "vl", tokenBudget: defaultTokenBudget},
		},
		{
			name:    "non-positive token budget is rejected",
			env:     map[string]string{"HARNESS_TOKEN_BUDGET": "0"},
			wantErr: true,
		},
		{
			name:    "non-numeric token budget is rejected",
			env:     map[string]string{"HARNESS_TOKEN_BUDGET": "lots"},
			wantErr: true,
		},
		{
			name:    "positional args are rejected",
			args:    []string{"prompt text"},
			wantErr: true,
		},
		{
			name:    "unknown flags are rejected",
			args:    []string{"--nope"},
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseStartupFlags(tc.args, getenv(tc.env))
			if tc.wantErr {
				if err == nil {
					t.Fatal("want error, got nil")
				}
				return
			}
			if err != nil {
				t.Fatalf("parseStartupFlags: %v", err)
			}
			if got != tc.want {
				t.Errorf("config = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestLastAssistantText(t *testing.T) {
	msgs := []api.Message{
		{Role: api.RoleUser, Content: []api.Block{{Type: api.BlockText, Text: "hi"}}},
		// A tool-only assistant turn must not be copyable: it has no prose.
		{Role: api.RoleAssistant, Content: []api.Block{
			{Type: api.BlockToolUse, ToolUseID: "t1", ToolName: "bash", ToolInput: `{"cmd":"ls"}`},
		}},
		{Role: api.RoleUser, Content: []api.Block{
			{Type: api.BlockToolResult, ToolUseID: "t1", ToolResult: "ok"},
		}},
		{Role: api.RoleAssistant, Content: []api.Block{
			{Type: api.BlockText, Text: "first line"},
			{Type: api.BlockText, Text: "second line"},
		}},
		{Role: api.RoleAssistant, Content: []api.Block{{Type: api.BlockText, Text: "newest"}}},
	}

	cases := []struct {
		n       int
		want    string
		wantErr bool
	}{
		{n: 1, want: "newest"},
		{n: 2, want: "first line\nsecond line"},
		{n: 3, wantErr: true},
	}
	for _, tc := range cases {
		got, err := lastAssistantText(msgs, tc.n)
		if tc.wantErr {
			if err == nil {
				t.Errorf("n=%d: want error, got %q", tc.n, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("n=%d: %v", tc.n, err)
			continue
		}
		if got != tc.want {
			t.Errorf("n=%d: got %q, want %q", tc.n, got, tc.want)
		}
	}
}

func TestParseSummaryAndTags(t *testing.T) {
	cases := []struct {
		name        string
		text        string
		wantSummary string
		wantTags    []string
	}{
		{
			name:        "summary and tags",
			text:        "We fixed the quit summary.\n\nTAGS: harness, memory, Providers",
			wantSummary: "We fixed the quit summary.",
			wantTags:    []string{"harness", "memory", "providers"},
		},
		{
			name:        "no tags line",
			text:        "  just a summary  ",
			wantSummary: "just a summary",
		},
		{
			name:        "tags line with blank entries",
			text:        "a summary\nTAGS: one, ,two,",
			wantSummary: "a summary",
			wantTags:    []string{"one", "two"},
		},
		{
			name:        "empty text",
			text:        "",
			wantSummary: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotSummary, gotTags := parseSummaryAndTags(tc.text)
			if gotSummary != tc.wantSummary {
				t.Errorf("summary = %q, want %q", gotSummary, tc.wantSummary)
			}
			if !reflect.DeepEqual(gotTags, tc.wantTags) {
				t.Errorf("tags = %#v, want %#v", gotTags, tc.wantTags)
			}
		})
	}
}

// TestSummarizeSessionUsesActiveProvider is the regression guard for the
// quit summary being pinned to the startup provider: the transcript and the
// parsed tags must round-trip through whatever Provider is passed in.
func TestSummarizeSessionUsesActiveProvider(t *testing.T) {
	p := provider.NewMockProvider(api.Response{
		StopReason: api.StopEndTurn,
		Content: []api.Block{{
			Type: api.BlockText,
			Text: "Fixed the shutdown summary.\n\nTAGS: harness, memory, providers",
		}},
	})
	history := []api.Message{
		{Role: api.RoleUser, Content: []api.Block{{Type: api.BlockText, Text: "fix the quit hook"}}},
		{Role: api.RoleAssistant, Content: []api.Block{{Type: api.BlockText, Text: "on it"}}},
	}

	summary, tags, err := summarizeSession(context.Background(), p, history)
	if err != nil {
		t.Fatalf("summarizeSession: %v", err)
	}
	if summary != "Fixed the shutdown summary." {
		t.Errorf("summary = %q", summary)
	}
	if want := []string{"harness", "memory", "providers"}; !reflect.DeepEqual(tags, want) {
		t.Errorf("tags = %#v, want %#v", tags, want)
	}

	sent := p.LastSent()
	if len(sent) != 1 {
		t.Fatalf("sent %d messages, want 1", len(sent))
	}
	prompt := sent[0].Content[0].Text
	if !strings.Contains(prompt, "fix the quit hook") || !strings.Contains(prompt, "on it") {
		t.Errorf("prompt missing transcript:\n%s", prompt)
	}
}

func TestSummarizeSessionTruncatesLongTranscript(t *testing.T) {
	p := provider.NewMockProvider(api.Response{
		StopReason: api.StopEndTurn,
		Content:    []api.Block{{Type: api.BlockText, Text: "ok\nTAGS: long"}},
	})
	history := []api.Message{{
		Role:    api.RoleUser,
		Content: []api.Block{{Type: api.BlockText, Text: strings.Repeat("x", 60_000)}},
	}}

	if _, _, err := summarizeSession(context.Background(), p, history); err != nil {
		t.Fatalf("summarizeSession: %v", err)
	}
	prompt := p.LastSent()[0].Content[0].Text
	if !strings.Contains(prompt, "[...truncated...]") {
		t.Errorf("expected truncation marker in prompt")
	}
	if len(prompt) > 51_000 {
		t.Errorf("prompt not bounded: %d bytes", len(prompt))
	}
}

// TestStdoutForwarderBarrier checks that partial writes are forwarded as one
// stream, that a barrier split across pipe reads is stripped rather than
// shown, and that barrier only returns after earlier text has been sent.
func TestStdoutForwarderBarrier(t *testing.T) {
	var mu sync.Mutex
	var got strings.Builder
	f := &stdoutForwarder{send: func(msg ui.AppendMsg) {
		mu.Lock()
		got.WriteString(string(msg))
		mu.Unlock()
	}}
	text := func() string {
		mu.Lock()
		defer mu.Unlock()
		return got.String()
	}

	r, w := io.Pipe()
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		buf := make([]byte, 8) // small enough to split stdoutBarrier
		var carry []byte
		for {
			n, err := r.Read(buf)
			if n > 0 {
				f.consume(buf[:n], &carry)
			}
			if err != nil {
				break
			}
		}
		if len(carry) > 0 {
			f.write(carry)
		}
		f.flush()
	}()

	if _, err := io.WriteString(w, "hel"); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(w, "lo"); err != nil {
		t.Fatal(err)
	}
	f.barrier(w)
	if got := text(); got != "hello" {
		t.Errorf("after barrier got %q, want %q", got, "hello")
	}
	if _, err := io.WriteString(w, " world"); err != nil {
		t.Fatal(err)
	}
	w.Close()
	<-readerDone
	if got := text(); got != "hello world" {
		t.Errorf("after close got %q, want %q", got, "hello world")
	}
}

func TestSummarizeSessionProviderError(t *testing.T) {
	p := &provider.MockProvider{Err: errors.New("no credentials")}
	history := []api.Message{
		{Role: api.RoleUser, Content: []api.Block{{Type: api.BlockText, Text: "hi"}}},
	}

	summary, tags, err := summarizeSession(context.Background(), p, history)
	if err == nil || !strings.Contains(err.Error(), "no credentials") {
		t.Fatalf("err = %v, want credentials failure", err)
	}
	if summary != "" || tags != nil {
		t.Errorf("summary/tags = %q/%#v, want empty on error", summary, tags)
	}
}

func TestSummarizeSessionEmptyResponse(t *testing.T) {
	// No canned responses: the mock falls through to an empty end_turn.
	p := provider.NewMockProvider()
	history := []api.Message{
		{Role: api.RoleUser, Content: []api.Block{{Type: api.BlockText, Text: "hi"}}},
	}

	if _, _, err := summarizeSession(context.Background(), p, history); err == nil {
		t.Fatal("expected an error for an empty response")
	}
}

// withRootProvider temporarily points the package-level rootAgent at p so
// the picker hooks can be exercised without booting the TUI.
func withRootProvider(t *testing.T, p provider.Provider) {
	t.Helper()
	old := rootAgent
	rootAgent = agent.New(p, "", nil)
	t.Cleanup(func() { rootAgent = old })
}

// withCredentials points the package-level credential store at a temp file
// and restores the previous store when the test ends.
func withCredentials(t *testing.T) *credentials.Store {
	t.Helper()
	old := activeCredentials
	store := credentials.NewStore(filepath.Join(t.TempDir(), "credentials.json"))
	activeCredentials = store
	t.Cleanup(func() { activeCredentials = old })
	return store
}

func TestProviderPickerItemsMarksCurrentAndKeyNotes(t *testing.T) {
	store := withCredentials(t)
	withRootProvider(t, provider.NewOpenAICompatibleProvider("openai", "http://127.0.0.1:1", "", "gpt-5", "", 64))

	items := providerPickerItems()
	var openai, mlx *ui.PickerItem
	for i := range items {
		switch items[i].Value {
		case "openai":
			openai = &items[i]
		case "mlx":
			mlx = &items[i]
		}
	}
	if openai == nil || mlx == nil {
		t.Fatalf("provider items missing openai/mlx: %+v", items)
	}
	if !openai.Current {
		t.Fatalf("active provider not marked current: %+v", openai)
	}
	if openai.Note != "no API key — /connect" {
		t.Fatalf("openai note = %q, want missing-key hint", openai.Note)
	}
	if mlx.Note != "" {
		t.Fatalf("mlx should have no key note, got %q", mlx.Note)
	}

	if err := store.Set("openai", "sk-test"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	items = providerPickerItems()
	for _, it := range items {
		if it.Value == "openai" && it.Note != "" {
			t.Fatalf("configured openai still has note %q", it.Note)
		}
	}
}

func TestPickerModelItemsFallsBackWhenKeyMissing(t *testing.T) {
	withCredentials(t)
	// An env key must not satisfy the requirement: the credentials file is
	// the single source of truth.
	t.Setenv("OPENAI_API_KEY", "sk-env")
	withRootProvider(t, provider.NewOpenAICompatibleProvider("openai", "http://127.0.0.1:1", "", "gpt-5", "", 64))

	items, note, err := pickerModelItems()
	if err != nil {
		t.Fatalf("pickerModelItems: %v", err)
	}
	if !strings.Contains(note, "no API key") || !strings.Contains(note, "/connect") {
		t.Fatalf("fallback note = %q, want missing-key hint", note)
	}
	if len(items) != len(knownModels["openai"]) {
		t.Fatalf("fallback items = %d, want %d built-in models", len(items), len(knownModels["openai"]))
	}
	marked := 0
	for _, it := range items {
		if it.Current {
			marked++
			if it.Value != "gpt-5" {
				t.Fatalf("current marked on %q, want gpt-5", it.Value)
			}
		}
	}
	if marked != 1 {
		t.Fatalf("current markers = %d, want 1", marked)
	}
}

func TestPickerModelItemsUsesLiveListForKeylessProvider(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/models" {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[{"id":"b-model"},{"id":"a-model","loaded":true}]}`)
	}))
	defer srv.Close()

	withRootProvider(t, provider.NewOpenAICompatibleProvider("openrouter", srv.URL, "", "b-model", "", 64))
	items, note, err := pickerModelItems()
	if err != nil {
		t.Fatalf("pickerModelItems: %v", err)
	}
	if note != "" {
		t.Fatalf("live list note = %q, want empty", note)
	}
	if len(items) != 2 || items[0].Value != "a-model" || items[1].Value != "b-model" {
		t.Fatalf("live items = %+v", items)
	}
	if items[0].Note != "loaded" {
		t.Fatalf("loaded note = %q, want loaded", items[0].Note)
	}
	if !items[1].Current {
		t.Fatalf("current model not marked: %+v", items[1])
	}
}

func TestProviderKeyWarning(t *testing.T) {
	store := withCredentials(t)
	t.Setenv("OPENAI_API_KEY", "sk-env")
	withRootProvider(t, provider.NewOpenAICompatibleProvider("openai", "http://127.0.0.1:1", "", "gpt-5", "", 64))
	if got := providerKeyWarning(); got != "⚠ no API key — /connect" {
		t.Fatalf("missing-key warning = %q", got)
	}

	if err := store.Set("openai", "sk-test"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if got := providerKeyWarning(); got != "" {
		t.Fatalf("warning with saved key = %q, want empty", got)
	}

	withRootProvider(t, provider.NewOpenAICompatibleProvider("mlx", "http://127.0.0.1:1", "", "m", "", 64))
	if got := providerKeyWarning(); got != "" {
		t.Fatalf("mlx warning = %q, want empty", got)
	}
}

func TestResolveAPIKeyReadsStoreOnly(t *testing.T) {
	store := withCredentials(t)
	t.Setenv("ANTHROPIC_API_KEY", "env-key")
	if err := store.Set("anthropic", "stored-key"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	got, err := resolveAPIKey("anthropic")
	if err != nil || got != "stored-key" {
		t.Fatalf("resolveAPIKey = %q, %v; want stored-key from credentials", got, err)
	}
	if got, err := resolveAPIKey("mlx"); err != nil || got != "" {
		t.Fatalf("keyless resolveAPIKey = %q, %v", got, err)
	}
}

func TestConnectPickerItemsExcludeKeylessAndShowState(t *testing.T) {
	store := withCredentials(t)
	if err := store.Set("openai", "sk-test"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	withRootProvider(t, provider.NewOpenAICompatibleProvider("openai", "http://127.0.0.1:1", "sk-test", "gpt-5", "", 64))

	notes := map[string]string{}
	for _, it := range connectPickerItems() {
		notes[it.Value] = it.Note
	}
	if _, ok := notes["mlx"]; ok {
		t.Fatalf("/connect must exclude keyless mlx: %+v", notes)
	}
	for _, name := range []string{"anthropic", "openai", "openrouter"} {
		if _, ok := notes[name]; !ok {
			t.Errorf("/connect missing %s: %+v", name, notes)
		}
	}
	if notes["openai"] != "configured" {
		t.Errorf("openai note = %q, want configured", notes["openai"])
	}
	if notes["anthropic"] != "not configured" {
		t.Errorf("anthropic note = %q, want not configured", notes["anthropic"])
	}
}

func TestConnectSaveKeyPersistsAndReloadsActiveProvider(t *testing.T) {
	store := withCredentials(t)
	withRootProvider(t, provider.NewOpenAICompatibleProvider("openai", "http://127.0.0.1:1", "", "gpt-5", "", 64))
	oldProvider := rootAgent.Provider

	if err := connectSaveKey("openai", "  sk-new  "); err != nil {
		t.Fatalf("connectSaveKey: %v", err)
	}
	if got, err := store.Get("openai"); err != nil || got != "sk-new" {
		t.Fatalf("stored key = %q, %v; want trimmed sk-new", got, err)
	}
	if rootAgent.Provider == oldProvider {
		t.Fatal("saving a key for the active provider should rebuild it immediately")
	}
	if got := rootAgent.Provider.Model(); got != "gpt-5" {
		t.Errorf("model after reload = %q, want preserved gpt-5", got)
	}
}

func TestConnectSaveKeyInactiveProviderAndKeylessRejected(t *testing.T) {
	store := withCredentials(t)
	mock := provider.NewMockProvider()
	withRootProvider(t, mock)
	oldProvider := rootAgent.Provider

	if err := connectSaveKey("openrouter", "sk-or"); err != nil {
		t.Fatalf("connectSaveKey openrouter: %v", err)
	}
	if rootAgent.Provider != oldProvider {
		t.Error("saving a key for an inactive provider must not switch providers")
	}
	if got, err := store.Get("openrouter"); err != nil || got != "sk-or" {
		t.Fatalf("stored openrouter key = %q, %v", got, err)
	}
	if err := connectSaveKey("mlx", "nope"); err == nil {
		t.Error("saving a key for keyless mlx should error")
	}
}

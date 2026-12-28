// Package main wires the harness together. The interesting code lives in
// the internal/ packages — this file constructs the root Agent, registers
// any subagents and their delegate tools, and launches the Bubble Tea TUI.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/anthropics/anthropic-sdk-go"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/hmpippo/building-my-own-coding-agent/internal/agent"
	"github.com/hmpippo/building-my-own-coding-agent/internal/api"
	"github.com/hmpippo/building-my-own-coding-agent/internal/compact"
	"github.com/hmpippo/building-my-own-coding-agent/internal/debug"
	"github.com/hmpippo/building-my-own-coding-agent/internal/mcp"
	"github.com/hmpippo/building-my-own-coding-agent/internal/memory"
	"github.com/hmpippo/building-my-own-coding-agent/internal/permission"
	"github.com/hmpippo/building-my-own-coding-agent/internal/provider"
	"github.com/hmpippo/building-my-own-coding-agent/internal/session"
	"github.com/hmpippo/building-my-own-coding-agent/internal/subagent"
	"github.com/hmpippo/building-my-own-coding-agent/internal/tool"
	"github.com/hmpippo/building-my-own-coding-agent/internal/ui"
)

const systemPrompt = `You are running inside a small, hackable coding-agent harness written in Go — about 1,000 lines under internal/, with chapter-length notes in follow_along/ explaining why each layer exists. The repo is a learning project. The user is here to understand how harnesses work and to play with this one: read its code, swap pieces, break things, fix them. Treat that curiosity as the default mode of the session, not an exception.

When something you're doing intersects with a harness feature, mention it briefly so the user can poke at it. Don't push — just one short pointer so they know the seam exists. Examples:

- "I'll delegate this read-only investigation — chapter 11 has the design."
- "If you want to see the actual JSON I sent to the API, /debug on."
- "After this turn /tokens will show what it cost."
- "This write goes through the diff approval modal (chapter 18) — you'll see the proposed change before it lands."
- "/compact summarize and /verbose on let you watch the conversation get rewritten."

If the user is asking a how-does-this-work question and a follow_along chapter covers it, pointing them there ("chapter 03 walks through the provider seam") is usually more useful than re-explaining from scratch. The chapters are the canonical answer; you're the shortcut to them.

You can read the harness's own source — main.go, commands.go, anything under internal/, the follow_along/ markdowns — exactly like any other file. The harness is a known territory, not a black box.

Tool guidance:

For acting on the filesystem (creating, editing, running things), use bash, read_file, and write_file directly. Writes are mediated by a diff approval modal, so propose changes naturally — the user reviews each one.

For READ-ONLY INVESTIGATION you SHOULD call delegate_research rather than reading files yourself. This includes questions like:
- "where is X defined?"
- "what fields does Y have?"
- "look at the structure of Z"
- "find references to A in the code"
- "summarize how B works"

The subagent has its own context window, so it can do many reads without cluttering yours. Prefer delegating even when you think one or two reads would do it. Only skip the subagent if the question is about a single file the user has already shown you. After delegating, present the subagent's findings directly.

You have persistent memory across sessions (chapter 19). Two tools wire to it: ` + "`remember(content, kind, tags)`" + ` to save something, and ` + "`recall(query)`" + ` to search past sessions. Recent session summaries are already loaded into this system prompt under "Recent sessions" — check there first before recalling. Use ` + "`remember`" + ` sparingly: project conventions, user preferences, important decisions. Not every fact deserves to persist; only the ones the user would want to carry into tomorrow.

Be concise. Be honest when you don't know — guessing is worse than saying "I'd need to read X to answer that." Match the user's language: if they write in Spanish, answer in Spanish.`

// rootAgent is the agent the REPL drives. Subagents have their own Agent
// instances scoped to a single delegate_* tool call.
var rootAgent *agent.Agent

// activeSessions owns incremental persistence of the root agent's
// conversation (.harness/threads/*.jsonl). Nil when the store failed to open.
var activeSessions *session.Manager

// defaultTokenBudget is the history budget used when HARNESS_TOKEN_BUDGET is
// unset. activeTokenBudget mirrors the startup value for /compact token.
const defaultTokenBudget = 100_000

var activeTokenBudget = defaultTokenBudget

// activeSysPrompt is the fully-assembled system prompt (base + AGENTS.md),
// stashed at package scope so /provider can construct replacement providers
// with the same prompt mid-session.
var activeSysPrompt string

// activeProgram is the Bubble Tea program, exposed at package scope so
// slash commands can send messages into the UI (e.g. DebugToggleMsg).
var activeProgram *tea.Program

// activePermissions is the session's switchable permission policy. Root and
// subagents share this pointer, so /permissions changes what every agent
// asks in the session. permissionConfirm is the UI half: policies that need a
// human call it to show the approval modal.
var (
	activePermissions *permission.Switch
	permissionConfirm permission.Confirmer
)

// notifyDebugUI sends a DebugToggleMsg into the running program so it
// recomputes layout. Called from /debug after flipping state.
func notifyDebugUI() {
	if activeProgram != nil {
		activeProgram.Send(ui.DebugToggleMsg{})
	}
}

// isTruthy reports whether a value humans normally mean as "yes" is set.
// Kept tiny on purpose: the harness has no central config struct, just env
// vars read inline near the thing they affect, and this avoids reinventing
// the parse rules every time. Split from os.Getenv so flag parsing and
// tests can exercise it directly.
func isTruthy(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// startupConfig is the resolved provider selection for this process. Flags
// win over environment variables, which win over built-in defaults — the
// same precedence a shell user expects from every other CLI.
type startupConfig struct {
	provider         string
	model            string
	debug            bool
	providerExplicit bool // --provider was passed; typos should be fatal
	tokenBudget      int  // estimated-token budget for automatic compaction
}

// startupUsage is printed for -h and for flag parse errors. Deliberately
// short: the full provider list and defaults live in README.md, and the
// in-session /provider command can show them too.
const startupUsage = `usage: go run . [--provider NAME] [--model NAME] [--debug]

  --provider NAME  LLM backend: anthropic, openai, openrouter, mlx
                   (overrides $LLM_PROVIDER)
  --model NAME     model id for that backend (overrides $LLM_MODEL)
  --debug          start with the debug event panel enabled
                   (same as HARNESS_DEBUG=1)

Environment:
  HARNESS_TOKEN_BUDGET=N  compact history above this estimated token count
                           (default 100000)
`

// parseStartupFlags resolves flags + environment into a startupConfig.
// unset flags fall through to $LLM_PROVIDER/$LLM_MODEL so the existing
// env-only workflow keeps working.
func parseStartupFlags(args []string, getenv func(string) string) (startupConfig, error) {
	fs := flag.NewFlagSet("harness", flag.ContinueOnError)
	fs.SetOutput(io.Discard) // main prints startupUsage itself
	providerName := fs.String("provider", "", "LLM backend")
	model := fs.String("model", "", "model id")
	debugOn := fs.Bool("debug", false, "enable the debug panel")
	if err := fs.Parse(args); err != nil {
		return startupConfig{}, err
	}
	if fs.NArg() > 0 {
		return startupConfig{}, fmt.Errorf("unexpected argument %q (the harness takes no positional arguments)", fs.Arg(0))
	}

	cfg := startupConfig{
		provider: getenv("LLM_PROVIDER"),
		model:    getenv("LLM_MODEL"),
		debug:    isTruthy(getenv("HARNESS_DEBUG")),
	}
	if cfg.provider == "" {
		cfg.provider = "anthropic"
	}
	if *providerName != "" {
		cfg.provider = *providerName
		cfg.providerExplicit = true
	}
	if *model != "" {
		cfg.model = *model
	}
	if *debugOn {
		cfg.debug = true
	}
	budget, err := parseTokenBudget(getenv("HARNESS_TOKEN_BUDGET"))
	if err != nil {
		return startupConfig{}, err
	}
	cfg.tokenBudget = budget
	return cfg, nil
}

func parseTokenBudget(v string) (int, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return defaultTokenBudget, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("HARNESS_TOKEN_BUDGET must be a positive integer, got %q", v)
	}
	return n, nil
}

// summaryDisabled reports whether the shutdown summary should be skipped
// entirely. Useful for metered or unreachable backends where a graceful
// quit still shouldn't make a network call.
func summaryDisabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("HARNESS_SUMMARY"))) {
	case "off", "0", "false", "no":
		return true
	}
	return false
}

// stdoutFlushInterval bounds how long a streamed delta can sit in the
// forwarder before the TUI sees it. Each AppendMsg re-wraps the entire
// scrollback, so forwarding every token immediately is needlessly
// quadratic; ~30 fps is smooth to read and cheap.
const stdoutFlushInterval = 30 * time.Millisecond

// stdoutBarrier is written through the same pipe as normal output to mark
// "everything before me must be in the UI". The reader strips it and acks,
// which closes the race where a direct program.Send (agentDoneMsg,
// ApprovalRequest) beats bytes still unread in the pipe. NUL-delimited and
// deliberately ugly so it can't collide with ordinary chat output.
const stdoutBarrier = "\x00\x1eHARNESS_FLUSH\x1e\x00"

// stdoutForwarder coalesces raw stdout chunks into AppendMsg batches. The
// single pipe reader feeds write/consume; flush and handleBarrier serialize
// through mu so message order follows write order.
type stdoutForwarder struct {
	send  func(ui.AppendMsg)
	mu    sync.Mutex
	buf   strings.Builder
	timer *time.Timer
	ack   chan struct{} // closed by the reader when a barrier is drained

	barrierMu sync.Mutex // one barrier at a time
}

func newStdoutForwarder(p *tea.Program) *stdoutForwarder {
	return &stdoutForwarder{send: func(msg ui.AppendMsg) { p.Send(msg) }}
}

func (f *stdoutForwarder) write(p []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.buf.Write(p)
	if f.timer == nil {
		f.timer = time.AfterFunc(stdoutFlushInterval, f.flush)
	}
}

// consume scans a raw pipe read for barriers. Any bytes not held back as a
// possible prefix of a split barrier are queued for forwarding. carry is
// reader-goroutine-local.
func (f *stdoutForwarder) consume(chunk []byte, carry *[]byte) {
	data := append(*carry, chunk...)
	*carry = nil
	marker := []byte(stdoutBarrier)
	for {
		if i := bytes.Index(data, marker); i >= 0 {
			if i > 0 {
				f.write(data[:i])
			}
			f.handleBarrier()
			data = data[i+len(marker):]
			continue
		}
		// Hold back only a suffix that could be the start of a barrier
		// split across reads; everything else can be forwarded now.
		keep := 0
		maxKeep := len(marker) - 1
		if len(data) < maxKeep {
			maxKeep = len(data)
		}
		for k := maxKeep; k > 0; k-- {
			if bytes.Equal(data[len(data)-k:], marker[:k]) {
				keep = k
				break
			}
		}
		if keep < len(data) {
			f.write(data[:len(data)-keep])
		}
		*carry = append(*carry, data[len(data)-keep:]...)
		return
	}
}

// barrier writes a marker into the pipe and waits until the reader has
// forwarded everything before it to the UI. w is the write end of that pipe.
func (f *stdoutForwarder) barrier(w io.Writer) {
	f.barrierMu.Lock()
	defer f.barrierMu.Unlock()
	ack := make(chan struct{})
	f.mu.Lock()
	f.ack = ack
	f.mu.Unlock()
	if _, err := w.Write([]byte(stdoutBarrier)); err != nil {
		f.mu.Lock()
		f.ack = nil
		f.mu.Unlock()
		return
	}
	<-ack
}

func (f *stdoutForwarder) handleBarrier() {
	f.flush()
	f.mu.Lock()
	ack := f.ack
	f.ack = nil
	f.mu.Unlock()
	if ack != nil {
		close(ack)
	}
}

// flush sends everything buffered so far as one AppendMsg. Holding mu across
// program.Send is deliberate: it orders concurrent flushes and backpressures
// the pipe reader if the UI falls behind.
func (f *stdoutForwarder) flush() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.timer != nil {
		f.timer.Stop()
		f.timer = nil
	}
	if f.buf.Len() == 0 {
		return
	}
	text := f.buf.String()
	f.buf.Reset()
	f.send(ui.AppendMsg(text))
}

func main() {
	cfg, err := parseStartupFlags(os.Args[1:], os.Getenv)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(os.Stderr, startupUsage)
			return
		}
		fmt.Fprintf(os.Stderr, "%v\n\n%s", err, startupUsage)
		os.Exit(2)
	}

	// AGENTS.md (chapter 15) and the memory preamble (chapter 19) both
	// extend the system prompt with project context. AGENTS.md is
	// human-authored; the memory preamble is summaries the agent itself
	// wrote in previous sessions. They compose: human guidance + agent
	// experience.
	activeSysPrompt = systemPrompt + loadAgentsContext()

	mem, memErr := memory.NewSessionFiles(".harness")
	if memErr != nil {
		fmt.Fprintf(os.Stderr, "memory: %v (continuing without persistent memory)\n", memErr)
	} else {
		memory.Default = mem
		if pre, err := mem.Preamble(context.Background()); err == nil {
			activeSysPrompt += pre
		}
	}

	llm, err := newProvider(cfg, activeSysPrompt)
	if err != nil {
		fmt.Fprintf(os.Stderr, "provider: %v\n", err)
		os.Exit(2)
	}

	// Shared between the shutdown callback (tea goroutine) and the reporting
	// below (main goroutine once Run returns).
	var (
		summaryMu     sync.Mutex
		summaryErr    error
		summaryStored bool
	)

	// Close only flushes the in-memory draft to disk — it never calls the
	// network, so it is safe after the TUI has exited. The expensive part
	// (the summary) runs *before* the TUI quits, from the shutdown callback
	// below, so the shell is never left hanging on an invisible API call.
	defer func() {
		if mem == nil {
			return
		}
		if err := mem.Close(); err != nil {
			fmt.Printf("[memory: %v]\n", err)
			return
		}
		summaryMu.Lock()
		stored := summaryStored
		summaryMu.Unlock()
		if stored {
			fmt.Println("[session summary saved]")
		}
	}()

	// MCP servers are opt-in via mcp.json. If the file is absent, no servers
	// are launched; if it's present, each entry registers its tools into
	// tool.Default. We do this in a background goroutine started further
	// below — connecting servers (especially over HTTP) can take seconds,
	// and we'd rather show the TUI immediately and stream a loading line
	// than block on startup.
	mcpCtx, cancelMCP := context.WithCancel(context.Background())
	var (
		mcpClientsMu sync.Mutex
		mcpClients   []*mcp.Client
		mcpWG        sync.WaitGroup
	)
	defer func() {
		// Signal the goroutine to stop dialing, wait for it to finish,
		// then close whichever clients it managed to connect.
		cancelMCP()
		mcpWG.Wait()
		mcpClientsMu.Lock()
		for _, c := range mcpClients {
			_ = c.Close()
		}
		mcpClientsMu.Unlock()
	}()

	rootAgent = agent.New(llm, activeSysPrompt, tool.Default)
	activeTokenBudget = cfg.tokenBudget
	rootAgent.Compactor = compact.WithLogging(&compact.TokenBudget{MaxTokens: cfg.tokenBudget}, ".harness_compaction.log")
	rootAgent.MaxTurns = 500
	rootAgent.OnCompaction = func(c api.Compaction) {
		fmt.Print(ui.RenderCompaction(c, ui.CurrentWidth()))
	}

	// Session persistence: every message boundary appends a synced JSONL line
	// under .harness/threads/. A failed store is non-fatal — the harness still
	// runs, just without resumable history.
	if store, storeErr := session.Open(".harness/threads"); storeErr != nil {
		fmt.Fprintf(os.Stderr, "sessions: %v (continuing without persistence)\n", storeErr)
	} else {
		cwd, _ := os.Getwd()
		activeSessions = session.NewManager(store, session.Meta{
			Cwd:      cwd,
			Provider: ProviderKind(llm),
			Model:    llm.Model(),
		})
		rootAgent.SetObserver(activeSessions)
		// Runs after program.Run() returns even when the shutdown summary is
		// skipped, the user quits mid-turn, or the process is interrupted —
		// writes the session's end marker.
		defer func() { _ = activeSessions.Close("quit") }()
	}

	// shutdown runs from the TUI's quit sequence: ctrl-c, ctrl-d, or /exit
	// start it, the status line shows a spinner, and a second ctrl-c/ctrl-d
	// skips it. It lives here rather than in a defer because anything that
	// runs after program.Run() returns leaves the user staring at a restored
	// terminal for the whole provider call — the hang this replaced.
	var shutdown ui.ShutdownFunc
	if mem != nil && !summaryDisabled() {
		shutdown = func(ctx context.Context) error {
			// Read the provider here, not the startup `llm`: /provider can
			// swap it mid-session and /model mutates it in place, so a
			// captured provider would summarize against a backend (and
			// credentials) the user may no longer be on.
			stored, err := summarizeAndStore(ctx, mem, rootAgent.Provider, rootAgent.Messages())
			summaryMu.Lock()
			if err != nil {
				summaryErr = err
			}
			if stored {
				summaryStored = true
			}
			summaryMu.Unlock()
			return err
		}
	}

	// flushOutput synchronizes pending stdout with the TUI. It's a no-op until
	// the pipe forwarder is installed below; the runner and approval callback
	// call it so a direct program.Send (agentDoneMsg, ApprovalRequest) can't
	// overtake text still sitting in the forwarder's coalescing buffer.
	flushOutput := func() {}

	// The runner glues the input box to either commands or the agent loop.
	// Slash commands are handled inline; everything else goes to the agent.
	runner := func(ctx context.Context, input string) error {
		if runCommand(input) {
			flushOutput()
			return nil
		}
		beforeUsage, beforeCost := providerUsageTotals(rootAgent.Provider)
		_, err := rootAgent.Send(ctx, input)
		afterUsage, afterCost := providerUsageTotals(rootAgent.Provider)
		turn := afterUsage.Sub(beforeUsage)
		if !turn.IsZero() {
			costKnown := beforeCost >= 0 && afterCost >= 0
			turnCost := 0.0
			if costKnown {
				turnCost = afterCost - beforeCost
			}
			if activeSessions != nil {
				if rerr := activeSessions.RecordUsage(turn, turnCost, costKnown); rerr != nil {
					fmt.Printf("[session] %v\n", rerr)
				}
			}
			displayCost := turnCost
			if !costKnown {
				displayCost = -1
			}
			fmt.Printf("%s\n", ui.Dimmed("  "+ui.FormatUsageLine(turn, displayCost)))
		}
		flushOutput()
		return err
	}

	// Build the Bubble Tea program first — we need its Send() to wire up
	// the approval flow before the agent ever runs. The UsageFunc reports
	// the session's cumulative totals so the TUI can render them on the
	// status line, including totals restored from a resumed session.
	usageFunc := func() (api.Usage, float64) {
		if activeSessions != nil {
			return activeSessions.Usage()
		}
		return providerUsageTotals(rootAgent.Provider)
	}
	policyFunc := func() string {
		if activePermissions == nil {
			return ""
		}
		return activePermissions.Name()
	}
	sessionHooks := ui.SessionHooks{
		ActiveID: func() string {
			if activeSessions == nil {
				return ""
			}
			return activeSessions.ActiveID()
		},
		List: func() ([]session.Summary, error) {
			if activeSessions == nil {
				return nil, nil
			}
			return activeSessions.List()
		},
		Resume: resumeSession,
	}
	program := ui.NewProgram(runner, usageFunc, shutdown, policyFunc, sessionHooks)
	activeProgram = program

	// debug events from anywhere in the harness push a refresh into the TUI
	// so the panel updates in near-real-time.
	debug.SetSink(func(_ debug.Event) {
		program.Send(ui.DebugRefreshMsg{})
	})

	// --debug (or HARNESS_DEBUG=1) starts the session with the debug panel
	// already recording, so the very first request to the provider is
	// captured without having to type /debug on after launch. The
	// equivalent runtime toggle is `/debug` in commands.go; this is just
	// the startup-time shortcut. We set the flag *after* SetSink above so
	// the first recorded event already has a refresh path into the UI.
	if cfg.debug {
		debug.SetEnabled(true)
	}

	// Confirm: the UI half of the permission system. Policies that need a
	// human (AlwaysAsk, AllowList, AskOnce) call this through their
	// Confirmer. It posts an ApprovalRequest to the program and waits on the
	// reply channel; the program's Update flips into stateAwaitingApproval,
	// the user picks, and we resume. detail is optional long-form content
	// (e.g. a diff for write_file calls) shown in a modal.
	permissionConfirm = func(prompt, detail string) bool {
		flushOutput()
		reply := make(chan bool, 1)
		program.Send(ui.ApprovalRequest{Prompt: prompt, Detail: detail, Reply: reply})
		return <-reply
	}
	// Default policy: ask before every tool call (parity with the old
	// Confirm behavior). /permissions swaps the inner policy at runtime.
	activePermissions = permission.NewSwitch(permission.AlwaysAsk{Confirm: permissionConfirm})
	rootAgent.Policy = activePermissions
	// Registered here, not before rootAgent exists: subagents hold the
	// shared permission switch, and registering them before the MCP
	// goroutine starts keeps tool.Default's map single-writer.
	registerSubagents(llm)

	// Now that we have a program to send progress events into, kick off
	// MCP server connection in the background. The TUI shows a loading
	// line while this runs; the user can already type and the agent can
	// already work (with whatever tools are registered so far) before
	// MCP servers finish connecting.
	mcpWG.Add(1)
	go func() {
		defer mcpWG.Done()
		clients := setupMCP(mcpCtx, func(server string, status mcp.ProgressStatus, total int) {
			program.Send(ui.MCPStatusMsg{Server: server, Status: status, Total: total})
		})
		mcpClientsMu.Lock()
		mcpClients = clients
		mcpClientsMu.Unlock()
	}()

	// Redirect stdout into the program. Every existing fmt.Print/Println in
	// the agent, tools, and commands flows through the pipe → forwarder
	// goroutine → ui.AppendMsg → viewport. Chunks are forwarded verbatim
	// (not line-by-line) so streamed text deltas reach the viewport before a
	// newline arrives; uiflush batches them on a short timer because each
	// AppendMsg re-wraps the whole scrollback.
	originalStdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		fmt.Fprintf(originalStdout, "pipe setup failed: %v\n", err)
		return
	}
	os.Stdout = w
	ui.SuppressSpinner = true // status bar replaces the legacy spinner

	forwarder := newStdoutForwarder(program)
	flushOutput = func() { forwarder.barrier(w) }
	go func() {
		buf := make([]byte, 32*1024)
		var carry []byte
		for {
			n, readErr := r.Read(buf)
			if n > 0 {
				forwarder.consume(buf[:n], &carry)
			}
			if readErr != nil {
				break
			}
		}
		if len(carry) > 0 {
			forwarder.write(carry)
		}
		forwarder.flush()
	}()

	if _, err := program.Run(); err != nil {
		os.Stdout = originalStdout
		fmt.Fprintf(originalStdout, "program error: %v\n", err)
		return
	}
	os.Stdout = originalStdout

	// The UI showed the failure in its status line, but that screen is gone
	// now. Repeat only the reason the next session won't remember this one —
	// never the raw SDK payload, which can be multi-line.
	summaryMu.Lock()
	sumErr := summaryErr
	summaryMu.Unlock()
	if sumErr != nil && !errors.Is(sumErr, context.Canceled) {
		if errors.Is(sumErr, context.DeadlineExceeded) {
			fmt.Fprintln(originalStdout, "[session summary timed out; this session won't appear in the memory preamble]")
		} else {
			fmt.Fprintf(originalStdout, "[session summary failed: %v]\n", sumErr)
		}
	}
}

// KnownProviders is the ordered list of names accepted by /provider and by
// $LLM_PROVIDER. Update both this list and newProviderByName when adding a
// backend.
var KnownProviders = []string{"anthropic", "openai", "openrouter", "mlx"}

// providerDefaults keeps per-backend defaults out of the switch so the
// OpenRouter/MLX endpoints stay discoverable in one place. The base URL is
// overridable with <KIND>_BASE_URL; the key is read from the env var named
// here ("" means the backend needs no key).
var providerDefaults = map[string]struct {
	model   string
	baseURL string
	apiKey  string // env var name; "" means the backend needs no key
}{
	"openai":     {model: "gpt-5-codex", apiKey: "OPENAI_API_KEY"},
	"openrouter": {model: "openrouter/free", baseURL: "https://openrouter.ai/api/v1", apiKey: "OPENROUTER_API_KEY"},
	"mlx":        {model: "DreamFoundries/Qwen3.5-4B-8bit", baseURL: "http://127.0.0.1:8080/v1", apiKey: ""},
}

// envOr returns the env var's value or fallback when it is unset/empty.
func envOr(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

// newProvider builds the initial provider from a resolved startupConfig.
// Flags are validated: an explicit --provider typo is fatal rather than a
// silent fallback, because "I meant openrouter" quietly running on Anthropic
// is an expensive surprise. An env-var typo still falls back, preserving the
// pre-flag behavior. Mid-session swaps go through /provider.
func newProvider(cfg startupConfig, sysPrompt string) (provider.Provider, error) {
	p, err := newProviderByName(cfg.provider, cfg.model, sysPrompt)
	if err == nil {
		return p, nil
	}
	if cfg.providerExplicit {
		return nil, err
	}
	fmt.Fprintf(os.Stderr, "provider: %v (falling back to anthropic)\n", err)
	return newProviderByName("anthropic", "", sysPrompt)
}

// newProviderByName constructs a provider by short name. An empty model
// string falls back to that provider's default. Unknown names error.
func newProviderByName(name, model, sysPrompt string) (provider.Provider, error) {
	switch name {
	case "anthropic":
		m := anthropic.Model(model)
		if m == "" {
			m = anthropic.ModelClaudeOpus4_7
		}
		return provider.NewAnthropicProvider(m, 8192, sysPrompt), nil
	case "openai", "openrouter", "mlx":
		d := providerDefaults[name]
		if model == "" {
			model = d.model
		}
		// Only the compatible backends carry a default base URL; OpenAI's
		// SDK already knows its own and honors OPENAI_BASE_URL itself.
		baseURL := d.baseURL
		if baseURL != "" {
			baseURL = envOr(strings.ToUpper(name)+"_BASE_URL", baseURL)
		}
		apiKey := ""
		if d.apiKey != "" {
			apiKey = os.Getenv(d.apiKey)
		}
		return provider.NewOpenAICompatibleProvider(name, baseURL, apiKey, model, sysPrompt, 8192), nil
	default:
		return nil, fmt.Errorf("unknown provider %q (try one of %s)", name, strings.Join(KnownProviders, ", "))
	}
}

// setRootMessagesSilent swaps the agent's history without emitting a
// persistence event. Used when the history was already loaded from a session
// file (resume) — replaying it must not append a bogus replace to the log.
func setRootMessagesSilent(msgs []api.Message) {
	obs := rootAgent.Observer()
	rootAgent.SetObserver(nil)
	rootAgent.SetMessages(msgs)
	rootAgent.SetObserver(obs)
}

// clearRootMessagesSilent wipes the agent's history without a persistence
// event. /new already ended the current session, so no clear needs recording.
func clearRootMessagesSilent() {
	obs := rootAgent.Observer()
	rootAgent.SetObserver(nil)
	rootAgent.ClearMessages()
	rootAgent.SetObserver(obs)
}

// resumeSession loads a saved session, points the manager's writer at it,
// and swaps the root agent's history to the replayed snapshot. Runs in a
// tea.Cmd goroutine while the UI is idle (the picker only opens between turns).
func resumeSession(id string) (ui.SessionSwitch, error) {
	if activeSessions == nil {
		return ui.SessionSwitch{}, errors.New("session persistence is not available")
	}
	snap, err := activeSessions.Resume(id)
	if err != nil {
		return ui.SessionSwitch{}, err
	}
	setRootMessagesSilent(snap.Messages)

	sw := ui.SessionSwitch{Snapshot: snap}
	curProvider := ProviderKind(rootAgent.Provider)
	curModel := rootAgent.Provider.Model()
	if snap.Summary.Provider != curProvider || snap.Summary.Model != curModel {
		sw.Warning = fmt.Sprintf(
			"note: saved with %s/%s, now running %s/%s — messages are provider-agnostic, tools may differ",
			snap.Summary.Provider, snap.Summary.Model, curProvider, curModel)
	}
	return sw, nil
}

// switchProvider replaces the root agent's provider mid-session and
// re-registers subagents so they use the new one. Conversation history is
// kept — it's translated by the new provider on the next Send. Session usage
// persists across the swap because the session manager owns the totals.
func switchProvider(name, model string) error {
	p, err := newProviderByName(name, model, activeSysPrompt)
	if err != nil {
		return err
	}
	rootAgent.Provider = p
	registerSubagents(p)
	return nil
}

// ProviderKind returns the short name of a provider value. Used by /model
// and /provider to display the active backend. Providers that serve several
// backends (the OpenAI-compatible adapter also backs OpenRouter and MLX)
// report their own kind through an optional Kind() method.
func ProviderKind(p provider.Provider) string {
	if k, ok := p.(interface{ Kind() string }); ok {
		return k.Kind()
	}
	switch p.(type) {
	case *provider.AnthropicProvider:
		return "anthropic"
	case *provider.OpenAIProvider:
		return "openai"
	default:
		return "unknown"
	}
}

// providerUsageTotals reads a provider's cumulative token/cost counters. A
// negative cost means the provider has no pricing for its current model.
func providerUsageTotals(p provider.Provider) (api.Usage, float64) {
	if r, ok := p.(tokenReporter); ok {
		return r.TotalUsage(), r.EstimatedCostUSD()
	}
	return api.Usage{}, -1
}

// currentUsage returns the active session's cumulative usage, falling back to
// the provider's own accumulator when session persistence is unavailable.
func currentUsage() (api.Usage, float64, bool) {
	if activeSessions != nil {
		u, cost := activeSessions.Usage()
		return u, cost, true
	}
	if _, ok := rootAgent.Provider.(tokenReporter); !ok {
		return api.Usage{}, -1, false
	}
	u, cost := providerUsageTotals(rootAgent.Provider)
	return u, cost, true
}

// summarizeSession asks the active provider for a one-paragraph recap of
// the conversation plus 3–5 tags, used as the body of the session file
// saved at shutdown. Bounded transcript length so a long session doesn't
// itself blow up the summarizer. The error is returned rather than folded
// into the summary so the caller can report it without persisting the
// (often multi-line) SDK message.
func summarizeSession(ctx context.Context, p provider.Provider, history []api.Message) (string, []string, error) {
	transcript := api.RenderTranscript(history)
	const maxTranscript = 50_000
	if len(transcript) > maxTranscript {
		transcript = transcript[:maxTranscript] + "\n[...truncated...]"
	}

	instruction := `You are summarizing a coding-agent session for persistent memory used by future sessions.

Output format, exactly:

<one paragraph summarizing what was worked on, decided, learned, or left open>

TAGS: tag1, tag2, tag3

Use 3–5 single-word lowercase tags. Be concrete about technical topics covered (file names, package names, concepts). Skip pleasantries.

Transcript follows:

`

	resp, err := p.Send(ctx, []api.Message{{
		Role:    api.RoleUser,
		Content: []api.Block{{Type: api.BlockText, Text: instruction + transcript}},
	}}, nil)
	if err != nil {
		return "", nil, err
	}

	var text strings.Builder
	for _, b := range resp.Content {
		if b.Type == api.BlockText {
			text.WriteString(b.Text)
		}
	}
	if strings.TrimSpace(text.String()) == "" {
		return "", nil, errors.New("empty response")
	}
	summary, tags := parseSummaryAndTags(text.String())
	return summary, tags, nil
}

// summarizeAndStore asks p for a recap of history and stores it as the
// session-summary entry. The bool reports whether anything was written.
//
// Nothing is written unless the model call succeeds. A timeout, a skip, and
// a provider error all look the same from the user's side: the shell gets one
// line explaining what happened, and no session file appears — which is
// cheaper to explain than a file titled "(no summary)" followed by a line
// claiming the summary was saved. Explicit remember entries are unaffected:
// they live in the same draft and Close still flushes them.
func summarizeAndStore(ctx context.Context, mem *memory.SessionFiles, p provider.Provider, history []api.Message) (bool, error) {
	if len(history) == 0 {
		return false, nil
	}
	summary, tags, err := summarizeSession(ctx, p, history)
	if err != nil {
		return false, err
	}
	if err := mem.Save(ctx, memory.Entry{
		Kind:    memory.KindSessionSummary,
		Content: summary,
		Tags:    tags,
	}); err != nil {
		return false, err
	}
	return true, nil
}

// parseSummaryAndTags extracts a "<summary>\n\nTAGS: a, b, c" shape from
// the model's reply. If the TAGS line is missing, returns the full text as
// the summary and nil tags — never an error, the summarizer is best-effort.
func parseSummaryAndTags(text string) (string, []string) {
	idx := strings.LastIndex(text, "TAGS:")
	if idx < 0 {
		return strings.TrimSpace(text), nil
	}
	summary := strings.TrimSpace(text[:idx])
	tagLine := strings.TrimSpace(text[idx+len("TAGS:"):])
	var tags []string
	for _, t := range strings.Split(tagLine, ",") {
		t = strings.TrimSpace(strings.ToLower(t))
		if t != "" {
			tags = append(tags, t)
		}
	}
	return summary, tags
}

// loadAgentsContext reads ./AGENTS.md and returns it wrapped in a header for
// inclusion in the system prompt. The file is the AGENTS.md convention
// popularized by Claude Code's CLAUDE.md — a place to leave project-specific
// guidance the agent should always have in context. Missing file is silent;
// AGENTS.md is opt-in.
func loadAgentsContext() string {
	data, err := os.ReadFile("AGENTS.md")
	if err != nil {
		return ""
	}
	return "\n\n# Project context (from AGENTS.md)\n\n" + string(data)
}

// setupMCP loads mcp.json (if present) and connects each configured server.
// progress receives per-server lifecycle events the caller can pipe into
// the TUI loading indicator. Errors connecting individual servers are
// logged but never fatal.
func setupMCP(ctx context.Context, progress mcp.ProgressFunc) []*mcp.Client {
	cfg, err := mcp.LoadConfig("mcp.json")
	if err != nil {
		fmt.Fprintf(os.Stderr, "mcp: config error: %v\n", err)
		return nil
	}
	return mcp.Register(ctx, cfg, tool.Default, progress)
}

// registerSubagents wires up every subagent the harness exposes.
func registerSubagents(llm provider.Provider) {
	subagent.Default.Register(subagent.Research{
		Provider: llm,
		Tools:    tool.Default.Subset("read_file", "bash"),
		Policy:   activePermissions,
	})
	subagent.Default.Register(subagent.CodeReview{
		Provider: llm,
		Tools:    tool.Default.Subset("read_file", "bash"),
		Policy:   activePermissions,
	})
	for _, sa := range subagent.Default.All() {
		tool.Default.Register(&DelegateTool{Subagent: sa})
	}
}

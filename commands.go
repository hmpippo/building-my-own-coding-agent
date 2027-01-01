package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hmpippo/building-my-own-coding-agent/internal/api"
	"github.com/hmpippo/building-my-own-coding-agent/internal/compact"
	"github.com/hmpippo/building-my-own-coding-agent/internal/debug"
	"github.com/hmpippo/building-my-own-coding-agent/internal/mcp"
	"github.com/hmpippo/building-my-own-coding-agent/internal/memory"
	"github.com/hmpippo/building-my-own-coding-agent/internal/permission"
	"github.com/hmpippo/building-my-own-coding-agent/internal/provider"
	"github.com/hmpippo/building-my-own-coding-agent/internal/session"
	"github.com/hmpippo/building-my-own-coding-agent/internal/skill"
	"github.com/hmpippo/building-my-own-coding-agent/internal/subagent"
	"github.com/hmpippo/building-my-own-coding-agent/internal/ui"
)

type command struct {
	description string
	usage       string // optional; falls back to "/name"
	run         func(args string, out io.Writer)
}

var commands = map[string]command{}

func init() {
	commands["help"] = command{description: "show available commands", run: cmdHelp}
	commands["provider"] = command{description: "show or change the LLM provider", usage: "/provider [anthropic|openai|openrouter|mlx]", run: cmdProvider}
	commands["connect"] = command{description: "save an API key for a provider", usage: "/connect [provider]", run: cmdConnect}
	commands["model"] = command{description: "show or change the model", usage: "/model [name]", run: cmdModel}
	commands["permission"] = command{
		description: "show or change the tool permission policy",
		usage:       "/permission [ask|allow|once|allowlist tool,tool]",
		run:         cmdPermission,
	}
	commands["new"] = command{description: "start a new session (current one is saved)", run: cmdNew}
	commands["sessions"] = command{description: "browse saved sessions and resume one", run: cmdSessions}
	commands["tools"] = command{description: "list available tools", run: cmdTools}
	commands["context"] = command{description: "show the AGENTS.md, memory preamble, and skills catalog added to the system prompt", run: cmdContext}
	commands["skills"] = command{description: "list installed skills and the directories they were loaded from", run: cmdSkills}
	commands["subagents"] = command{description: "list subagents (registered and currently running)", run: cmdSubagents}
	commands["compact"] = command{
		description: "run compaction now (optionally with a specific strategy)",
		usage:       "/compact [sliding|token|summarize|none]",
		run:         cmdCompact,
	}
	commands["verbose"] = command{
		description: "toggle printing of compaction before/after",
		usage:       "/verbose [on|off]",
		run:         cmdVerbose,
	}
	commands["tokens"] = command{description: "show cumulative token usage and estimated cost", run: cmdTokens}
	commands["debug"] = command{
		description: "control the debug event panel (toggle / inspect entries)",
		usage:       "/debug [on|off|clear|ls|show [id]]",
		run:         cmdDebug,
	}
	commands["exit"] = command{description: "exit the harness", run: cmdExit}
	commands["q"] = command{description: "quit the harness", run: cmdExit}
	commands["copy"] = command{
		description: "copy an assistant reply to the system clipboard",
		usage:       "/copy [n]",
		run:         cmdCopy,
	}
	commands["mouse"] = command{
		description: "toggle terminal mouse reporting (on by default; off = drag-select to copy)",
		usage:       "/mouse [on|off]",
		run:         cmdMouse,
	}
	commands["save"] = command{
		description: "save the current conversation",
		usage:       "/save [path]",
		run:         cmdSaveConversationHistory,
	}
	commands["load"] = command{
		description: "load a conversation from a file",
		usage:       "/load [path]",
		run:         cmdLoadConversationHistory,
	}
}

// tokenReporter is what cmdTokens type-asserts to. We didn't widen the
// Provider interface because not every backend has a "tokens" concept; any
// provider that does just satisfies this implicit contract.
type tokenReporter interface {
	TotalUsage() api.Usage
	EstimatedCostUSD() float64
}

func cmdTokens(_ string, out io.Writer) {
	u, cost, ok := currentUsage()
	if !ok {
		fmt.Fprintln(out, ui.Dimmed("this provider doesn't report token usage"))
		return
	}
	fmt.Fprintln(out, ui.Dimmed("session usage:"))
	fmt.Fprintf(out, "  input             %s\n", ui.Cyan(formatThousands(u.InputTokens)))
	fmt.Fprintf(out, "  output            %s\n", ui.Cyan(formatThousands(u.OutputTokens)))
	if u.CacheCreationTokens > 0 || u.CacheReadTokens > 0 {
		fmt.Fprintf(out, "  cache read (in)   %s\n", ui.Cyan(formatThousands(u.CacheReadTokens)))
		fmt.Fprintf(out, "  cache write (out) %s\n", ui.Cyan(formatThousands(u.CacheCreationTokens)))
	}
	if cost >= 0 {
		fmt.Fprintf(out, "  est. cost         %s\n", ui.Cyan(fmt.Sprintf("$%.4f", cost)))
	} else {
		fmt.Fprintf(out, "  est. cost         %s\n", ui.Dimmed("(unknown model — no rate)"))
	}
}

// formatThousands inserts thousands separators into a non-negative int.
func formatThousands(n int) string {
	if n < 0 {
		return "-" + formatThousands(-n)
	}
	if n < 1000 {
		return fmt.Sprintf("%d", n)
	}
	return formatThousands(n/1000) + "," + fmt.Sprintf("%03d", n%1000)
}

// inlineMaxLines/inlineMaxBytes decide whether captured command output goes
// to the scrollback (short acks, errors) or opens in the result modal.
const (
	inlineMaxLines = 2
	inlineMaxBytes = 400
)

// runCommand handles a line that starts with "/". Returns true if handled,
// false if the line should fall through to the model as a normal message.
//
// Command output is captured into a buffer first: short replies print to the
// scrollback, while larger output (listings, payload dumps, previews) opens
// in the result modal so the conversation isn't buried under command noise.
func runCommand(line string) bool {
	if !strings.HasPrefix(line, "/") {
		return false
	}
	parts := strings.SplitN(strings.TrimPrefix(line, "/"), " ", 2)
	name := parts[0]
	args := ""
	if len(parts) > 1 {
		args = strings.TrimSpace(parts[1])
	}
	c, ok := commands[name]
	if !ok {
		fmt.Printf("unknown command: /%s (try /help)\n", name)
		return true
	}
	var buf bytes.Buffer
	c.run(args, &buf)
	text := buf.String()
	if text == "" {
		return true
	}
	if activeProgram != nil && commandOutputShouldOpenModal(text) {
		activeProgram.Send(ui.CommandOutputMsg{
			Title: strings.TrimSpace(line),
			Body:  text,
		})
		return true
	}
	fmt.Fprint(os.Stdout, text)
	return true
}

func commandOutputShouldOpenModal(text string) bool {
	if len(text) > inlineMaxBytes {
		return true
	}
	trimmed := strings.TrimRight(text, "\n")
	return strings.Count(trimmed, "\n")+1 > inlineMaxLines
}

// slashCommandCatalog returns the completion list for the TUI's slash-command
// popup. Sorted by name so the unfiltered list is stable, and built from the
// same commands map that dispatches them so the popup can't drift from what
// actually runs.
func slashCommandCatalog() []ui.SlashCommand {
	names := make([]string, 0, len(commands))
	for n := range commands {
		names = append(names, n)
	}
	sort.Strings(names)
	out := make([]ui.SlashCommand, 0, len(names))
	for _, n := range names {
		c := commands[n]
		out = append(out, ui.SlashCommand{
			Name:        n,
			Usage:       c.usage,
			Description: c.description,
		})
	}
	return out
}

func cmdHelp(_ string, out io.Writer) {
	names := make([]string, 0, len(commands))
	for n := range commands {
		names = append(names, n)
	}
	sort.Strings(names)
	fmt.Fprintln(out, ui.Dimmed("available commands:"))
	for _, n := range names {
		c := commands[n]
		display := "/" + n
		if c.usage != "" {
			display = c.usage
		}
		fmt.Fprintf(out, "  %-22s %s\n", display, ui.Dimmed(c.description))
	}
}

// knownModels are suggestions shown by /model when no model is passed.
// Keyed by provider short name (see ProviderKind in main.go). Any model id
// can be set — validation happens at the next Send call.
var knownModels = map[string][]string{
	"anthropic": {
		"claude-opus-4-7",
		"claude-opus-4-6",
		"claude-sonnet-4-6",
		"claude-haiku-4-5",
	},
	"openai": {
		"gpt-5-codex",
		"gpt-5",
		"gpt-5-mini",
		"gpt-4o",
		"gpt-4o-mini",
		"o3-mini",
	},
	"openrouter": {
		"openrouter/free",
		"openrouter/auto",
		"anthropic/claude-sonnet-4.5",
		"openai/gpt-5-codex",
		"qwen/qwen3-coder",
	},
	"mlx": {
		"DreamFoundries/Qwen3.5-4B-8bit",
	},
}

func cmdModel(args string, out io.Writer) {
	if args == "" && activeProgram != nil {
		activeProgram.Send(ui.ModelPickerOpenMsg{})
		return
	}
	kind := ProviderKind(rootAgent.Provider)
	if args == "" {
		fmt.Fprintf(out, "current: %s  %s\n", ui.Cyan(rootAgent.Provider.Model()), ui.Dimmed("("+kind+")"))
		listed := false
		if lister, ok := rootAgent.Provider.(provider.ModelLister); ok {
			models, err := lister.ListModels(context.Background())
			if err != nil {
				fmt.Fprintf(out, "%s %v\n", ui.Dimmed("model list unavailable:"), err)
			} else if len(models) == 0 {
				fmt.Fprintln(out, ui.Dimmed("available: (server returned no models)"))
				listed = true
			} else {
				fmt.Fprintln(out, ui.Dimmed("available:"))
				for _, m := range models {
					suffix := ""
					if m.Loaded {
						suffix = "  " + ui.Dimmed("(loaded)")
					}
					fmt.Fprintf(out, "  %s%s\n", m.ID, suffix)
				}
				listed = true
			}
		}
		if !listed {
			if models, ok := knownModels[kind]; ok {
				fmt.Fprintln(out, ui.Dimmed("suggestions:"))
				for _, m := range models {
					fmt.Fprintf(out, "  %s\n", m)
				}
			}
		}
		fmt.Fprintln(out, ui.Dimmed("(or pass any model id — validated on next call)"))
		return
	}
	rootAgent.Provider.SetModel(args)
	if activeSessions != nil {
		_ = activeSessions.UpdateProviderModel(ProviderKind(rootAgent.Provider), rootAgent.Provider.Model())
	}
	fmt.Fprintf(out, "model: %s\n", ui.Cyan(args))
}

func cmdProvider(args string, out io.Writer) {
	if args == "" && activeProgram != nil {
		activeProgram.Send(ui.ProviderPickerOpenMsg{})
		return
	}
	if args == "" {
		fmt.Fprintf(out, "current: %s  %s\n",
			ui.Cyan(ProviderKind(rootAgent.Provider)),
			ui.Dimmed("(model: "+rootAgent.Provider.Model()+")"))
		fmt.Fprintln(out, ui.Dimmed("choices:"))
		for _, p := range KnownProviders {
			fmt.Fprintf(out, "  %s\n", p)
		}
		fmt.Fprintln(out, ui.Dimmed("usage: /provider <name> [model]"))
		return
	}
	// Optional second token = model id to set on the new provider.
	parts := strings.Fields(args)
	name := parts[0]
	model := ""
	if len(parts) > 1 {
		model = parts[1]
	}
	if err := switchProvider(name, model); err != nil {
		fmt.Fprintf(out, "provider: %v\n", err)
		return
	}
	if activeSessions != nil {
		_ = activeSessions.UpdateProviderModel(ProviderKind(rootAgent.Provider), rootAgent.Provider.Model())
	}
	fmt.Fprintf(out, "provider: %s  %s\n",
		ui.Cyan(ProviderKind(rootAgent.Provider)),
		ui.Dimmed("(model: "+rootAgent.Provider.Model()+")"))
	if providerNeedsKey(name) {
		if key, err := resolveAPIKey(name); err != nil {
			fmt.Fprintln(out, ui.Dimmed("warning: credentials file unreadable; /connect will show the error"))
		} else if key == "" {
			fmt.Fprintln(out, ui.Dimmed("warning: no API key — run /connect; the next call will fail"))
		}
	}
}

// keyProviders returns the KnownProviders that require an API key, in the
// shared display order. /connect adds keys for these and only these.
func keyProviders() []string {
	out := make([]string, 0, len(KnownProviders))
	for _, p := range KnownProviders {
		if providerNeedsKey(p) {
			out = append(out, p)
		}
	}
	return out
}

// cmdConnect opens the interactive picker + masked key prompt in the TUI.
// /connect <provider> skips straight to the prompt. Without a program
// (headless/tests) it falls back to listing which providers have keys saved.
func cmdConnect(args string, out io.Writer) {
	name := strings.TrimSpace(args)
	if name != "" {
		known := false
		for _, p := range KnownProviders {
			if p == name {
				known = true
				break
			}
		}
		if !known {
			fmt.Fprintf(out, "connect: unknown provider %q (choices: %s)\n", name, strings.Join(keyProviders(), ", "))
			return
		}
		if !providerNeedsKey(name) {
			fmt.Fprintf(out, "connect: %s needs no API key\n", name)
			return
		}
	}
	if activeProgram != nil {
		activeProgram.Send(ui.ConnectOpenMsg{Provider: name})
		return
	}
	fmt.Fprintln(out, ui.Dimmed("open the TUI to enter an API key with /connect"))
	for _, p := range keyProviders() {
		state := "not configured"
		if key, err := resolveAPIKey(p); err != nil {
			state = "credentials unreadable"
		} else if key != "" {
			state = "configured"
		}
		fmt.Fprintf(out, "  %s  %s\n", ui.Cyan(p), ui.Dimmed(state))
	}
}

func cmdPermission(args string, out io.Writer) {
	if activePermissions == nil {
		fmt.Fprintln(out, ui.Dimmed("permission: no policy configured"))
		return
	}
	fields := strings.Fields(args)
	if len(fields) == 0 {
		showPermission(out)
		return
	}
	switch strings.ToLower(fields[0]) {
	case "ask":
		activePermissions.Set(permission.AlwaysAsk{Confirm: permissionConfirm})
	case "allow":
		activePermissions.Set(permission.AlwaysAllow{})
	case "once":
		// A fresh AskOnce every time: switching policies discards any
		// approvals remembered earlier in the session.
		activePermissions.Set(permission.NewAskOnce(permissionConfirm))
	case "allowlist":
		raw := strings.ReplaceAll(strings.Join(fields[1:], " "), ",", " ")
		names := make([]string, 0)
		seen := map[string]bool{}
		for _, n := range strings.Fields(raw) {
			if seen[n] {
				continue
			}
			if _, ok := rootAgent.Tools.Get(n); !ok {
				fmt.Fprintf(out, "permission: unknown tool %q (try /tools)\n", n)
				return
			}
			seen[n] = true
			names = append(names, n)
		}
		if len(names) == 0 {
			fmt.Fprintln(out, ui.Dimmed("usage: /permission allowlist <tool,tool,...>"))
			return
		}
		sort.Strings(names)
		activePermissions.Set(permission.AllowList{Names: names, Confirm: permissionConfirm})
	default:
		fmt.Fprintf(out, "permission: unknown policy %q\n", fields[0])
		permissionUsage(out)
		return
	}
	fmt.Fprintf(out, "permission: %s\n", ui.Cyan(activePermissions.Name()))
}

func showPermission(out io.Writer) {
	fmt.Fprintf(out, "permission: %s\n", ui.Cyan(activePermissions.Name()))
	switch cur := activePermissions.Current().(type) {
	case *permission.AskOnce:
		if approved := cur.Approved(); len(approved) > 0 {
			fmt.Fprintf(out, "  approved this session: %s\n", strings.Join(approved, ", "))
		}
	case permission.AlwaysAllow:
		fmt.Fprintln(out, ui.Dimmed("  tool calls run without asking"))
	}
	permissionUsage(out)
}

func permissionUsage(out io.Writer) {
	fmt.Fprintln(out, ui.Dimmed("usage: /permission [ask|allow|once|allowlist tool,tool]"))
}

// cmdNew ends the current session and rotates to a fresh one. Everything is
// already on disk, so this only appends the end marker and detaches the
// writer; the next user message lazily creates a new session file.
func cmdNew(_ string, out io.Writer) {
	if activeSessions != nil {
		if err := activeSessions.NewSession(); err != nil {
			fmt.Fprintf(out, "new session: %v\n", err)
		}
	}
	clearRootMessagesSilent()
	if activeProgram != nil {
		// The program resets its scrollback on NewSessionMsg; printing here
		// would race with that reset and leave the notice in the old output.
		activeProgram.Send(ui.NewSessionMsg{})
		return
	}
	fmt.Fprintln(out, ui.Dimmed("started a new session (previous conversation saved)"))
}

// cmdSessions opens the session picker modal in the TUI. Without a program
// (tests / headless), fall back to a plain listing.
func cmdSessions(_ string, out io.Writer) {
	if activeProgram != nil {
		activeProgram.Send(ui.SessionsOpenMsg{})
		return
	}
	if activeSessions == nil {
		fmt.Fprintln(out, ui.Dimmed("session persistence is not available"))
		return
	}
	list, err := activeSessions.List()
	if err != nil {
		fmt.Fprintf(out, "sessions: %v\n", err)
		return
	}
	if len(list) == 0 {
		fmt.Fprintln(out, ui.Dimmed("no saved sessions yet"))
		return
	}
	activeID := activeSessions.ActiveID()
	for _, s := range list {
		marker := " "
		if s.ID == activeID {
			marker = "●"
		}
		fmt.Fprintf(out, "%s %s  %s  %s\n", marker, ui.Cyan(s.ID), s.Title, ui.Dimmed(session.FormatSummaryLine(s)))
	}
}

// cmdContext prints the project-level prompt additions: AGENTS.md, the
// memory preamble, and the skills catalog. AGENTS.md is re-read from disk so
// the output reflects the file as it is now; the memory preamble and skills
// catalog are the startup snapshots the model actually saw. NoMemory returns
// an empty preamble, so the output stays quiet when memory isn't wired up.
func cmdContext(_ string, out io.Writer) {
	ctx := loadAgentsContext()
	pre, _ := memory.Default.Preamble(context.Background())
	cat := skill.Default.Index()
	if ctx == "" && pre == "" && cat == "" {
		fmt.Fprintln(out, ui.Dimmed("no AGENTS.md, memory, or skills in the working directory — nothing added to the system prompt"))
		return
	}
	if ctx != "" {
		fmt.Fprint(out, ctx)
	}
	if pre != "" {
		fmt.Fprint(out, pre)
	}
	if cat != "" {
		fmt.Fprint(out, cat)
	}
}

func cmdSkills(_ string, out io.Writer) {
	all := skill.Default.All()
	if len(all) == 0 {
		fmt.Fprintln(out, ui.Dimmed("no skills installed"))
	} else {
		fmt.Fprintf(out, "%s\n", ui.Dimmed(fmt.Sprintf("%d skills available:", len(all))))
		for _, s := range all {
			fmt.Fprintf(out, "  %s  %s\n", ui.Cyan(s.Name), ui.Dimmed(s.Description))
			fmt.Fprintf(out, "    %s\n", ui.Dimmed(s.Source))
		}
	}
	roots := skill.Default.Roots()
	if len(roots) > 0 {
		fmt.Fprintln(out, ui.Dimmed("searched:"))
		for _, r := range roots {
			fmt.Fprintln(out, "  "+r)
		}
	}
}

func cmdTools(_ string, out io.Writer) {
	fmt.Fprintln(out, ui.Dimmed("tools available:"))
	for _, def := range rootAgent.Tools.Definitions() {
		origin := ""
		// Type-assert the registered Tool to detect MCP-backed ones. Local
		// Go tools won't satisfy *mcp.MCPTool, so the marker only appears
		// next to tools that live behind a remote server.
		if t, ok := rootAgent.Tools.Get(def.Name); ok {
			if _, isMCP := t.(*mcp.MCPTool); isMCP {
				origin = " " + ui.Dimmed("(mcp)")
			}
		}
		fmt.Fprintf(out, "  %s%s  %s\n", ui.Cyan(def.Name), origin, ui.Dimmed(def.Description))
	}
}

// cmdSubagents lists registered subagent types and, separately, any that
// are currently running. The active list is empty when nothing is in flight.
func cmdSubagents(_ string, out io.Writer) {
	all := subagent.Default.All()
	if len(all) == 0 {
		fmt.Fprintln(out, ui.Dimmed("no subagents registered"))
	} else {
		fmt.Fprintln(out, ui.Dimmed("registered subagents:"))
		for _, s := range all {
			fmt.Fprintf(out, "  %s  %s\n", ui.Cyan(s.Name()), ui.Dimmed(s.Description()))
		}
	}

	active := subagent.Active()
	if len(active) == 0 {
		fmt.Fprintln(out, ui.Dimmed("currently running: (none)"))
		return
	}
	fmt.Fprintln(out, ui.Dimmed("currently running:"))
	for name, n := range active {
		if n == 1 {
			fmt.Fprintf(out, "  %s\n", ui.Cyan(name))
		} else {
			fmt.Fprintf(out, "  %s ×%d\n", ui.Cyan(name), n)
		}
	}
}

func cmdCompact(args string, out io.Writer) {
	var strategy compact.CompactionStrategy = rootAgent.Compactor
	switch strings.ToLower(args) {
	case "":
		// use the configured compactor
	case "sliding":
		strategy = &compact.SlidingWindow{KeepLast: 6}
	case "token":
		strategy = &compact.TokenBudget{MaxTokens: activeTokenBudget}
	case "summarize":
		strategy = &compact.Summarize{Provider: rootAgent.Provider, Threshold: 0, KeepRecent: 4}
	case "none":
		strategy = compact.NoCompaction{}
	default:
		fmt.Fprintf(out, "unknown strategy: %s (try sliding, token, summarize, or none)\n", args)
		return
	}

	before := rootAgent.Messages()
	compacted, usage, err := compact.CompactWithUsage(context.Background(), strategy, before)
	if err != nil {
		fmt.Fprintf(out, "compaction error: %v\n", err)
		return
	}
	changed := !reflect.DeepEqual(before, compacted)
	if changed {
		rootAgent.ApplyCompaction(compacted, compact.StrategyName(strategy), usage)
	}
	fmt.Fprintln(out, ui.Dimmed(fmt.Sprintf("compacted: %d → %d messages", len(before), len(compacted))))
	if rootAgent.Verbose && changed {
		ui.PrintCompaction(out, before, compacted)
	}
}

func cmdVerbose(args string, out io.Writer) {
	switch strings.ToLower(args) {
	case "":
		rootAgent.Verbose = !rootAgent.Verbose
	case "on", "true", "yes":
		rootAgent.Verbose = true
	case "off", "false", "no":
		rootAgent.Verbose = false
	default:
		fmt.Fprintf(out, "unknown value: %s (try on/off)\n", args)
		return
	}
	state := "off"
	if rootAgent.Verbose {
		state = "on"
	}
	fmt.Fprintf(out, "verbose: %s\n", state)
}

func cmdDebug(args string, out io.Writer) {
	parts := strings.Fields(args)
	verb := ""
	rest := ""
	if len(parts) > 0 {
		verb = strings.ToLower(parts[0])
	}
	if len(parts) > 1 {
		rest = parts[1]
	}

	switch verb {
	case "":
		debug.SetEnabled(!debug.Enabled())
	case "on", "true", "yes":
		debug.SetEnabled(true)
	case "off", "false", "no":
		debug.SetEnabled(false)
	case "clear":
		debug.Clear()
		fmt.Fprintln(out, ui.Dimmed("debug log cleared"))
		notifyDebugUI()
		return
	case "ls", "list":
		cmdDebugList(out)
		return
	case "show", "dump":
		cmdDebugShow(rest, out)
		return
	default:
		fmt.Fprintf(out, "unknown value: %s (try on/off/clear/ls/show)\n", verb)
		return
	}
	state := "off"
	if debug.Enabled() {
		state = "on"
	}
	fmt.Fprintf(out, "debug: %s\n", state)
	notifyDebugUI()
}

// cmdDebugList prints every event currently in the ring, one per line, with
// a marker for events that have an inspectable payload.
func cmdDebugList(out io.Writer) {
	events := debug.Snapshot()
	if len(events) == 0 {
		fmt.Fprintln(out, ui.Dimmed("debug log is empty"))
		return
	}
	for _, e := range events {
		marker := " "
		if e.Payload != "" {
			marker = "•"
		}
		fmt.Fprintf(out, "  %s #%-4d %s %-10s %s\n",
			marker,
			e.ID,
			ui.Dimmed(e.Time.Format("15:04:05.000")),
			e.Source,
			e.Message)
	}
	fmt.Fprintln(out, ui.Dimmed(fmt.Sprintf("%d events (• = has payload). use /debug show <id> for full content.", len(events))))
}

// cmdDebugShow dumps a single event's full payload to scrollback. With no
// argument it shows the most recent event that has a payload.
func cmdDebugShow(idStr string, out io.Writer) {
	var (
		e  debug.Event
		ok bool
	)
	if idStr == "" {
		e, ok = debug.Latest()
		if !ok {
			fmt.Fprintln(out, ui.Dimmed("debug log is empty"))
			return
		}
	} else {
		id, err := strconv.ParseUint(idStr, 10, 64)
		if err != nil {
			fmt.Fprintf(out, "not a valid id: %s\n", idStr)
			return
		}
		e, ok = debug.FindByID(id)
		if !ok {
			fmt.Fprintf(out, "no event with id #%d (it may have aged out of the ring)\n", id)
			return
		}
	}
	header := fmt.Sprintf("#%d  %s  %s  %s",
		e.ID, e.Time.Format("15:04:05.000"), e.Source, e.Message)
	fmt.Fprintln(out, ui.Cyan(header))
	if e.Payload == "" {
		fmt.Fprintln(out, ui.Dimmed("(no payload)"))
		return
	}
	// Reuse the modal's JSON-aware highlighter so /debug show reads as nicely
	// inline as it does in a popup. No wrap (width=0) — the scrollback or
	// result viewport does its own wrapping.
	fmt.Fprintln(out, ui.HighlightPayload(e.Payload, 0))
}

// cmdExit asks the TUI to shut down gracefully. It sends a message instead
// of calling os.Exit (which would skip Bubble Tea's cleanup and leave the
// terminal in raw mode) and instead of Program.Quit directly, so the shutdown
// summary gets a chance to run with a visible spinner — the same path ctrl-d
// takes. A second ctrl-c/ctrl-d while it runs skips the summary.
func cmdExit(_ string, _ io.Writer) {
	if activeProgram != nil {
		// FromCommand tells the TUI that "running" here means the command
		// dispatcher, not an agent turn, so the summary is safe to run.
		activeProgram.Send(ui.QuitRequestMsg{FromCommand: true})
	}
}

// cmdCopy copies assistant text straight from the message history. Reading
// the raw blocks instead of the rendered scrollback keeps ANSI escapes, turn
// dividers, and tool logs out of the clipboard.
func cmdCopy(args string, out io.Writer) {
	n := 1
	if args != "" {
		v, err := strconv.Atoi(args)
		if err != nil || v < 1 {
			fmt.Fprintln(out, ui.Dimmed("usage: /copy [n]  (n counts assistant replies, newest first)"))
			return
		}
		n = v
	}
	text, err := lastAssistantText(rootAgent.Messages(), n)
	if err != nil {
		fmt.Fprintf(out, "copy: %v\n", err)
		return
	}
	if err := ui.CopyToClipboard(text); err != nil {
		fmt.Fprintf(out, "copy: %v\n", err)
		return
	}
	fmt.Fprintf(out, "copied %s to the clipboard\n", ui.Cyan(fmt.Sprintf("%d chars", len([]rune(text)))))
}

// lastAssistantText returns the nth-newest assistant message's text blocks,
// joined. Replies that contain only tool calls are skipped so /copy lands on
// prose rather than an empty string.
func lastAssistantText(msgs []api.Message, n int) (string, error) {
	seen := 0
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role != api.RoleAssistant {
			continue
		}
		var b strings.Builder
		for _, block := range msgs[i].Content {
			if block.Type != api.BlockText {
				continue
			}
			if b.Len() > 0 {
				b.WriteString("\n")
			}
			b.WriteString(block.Text)
		}
		text := strings.TrimSpace(b.String())
		if text == "" {
			continue
		}
		seen++
		if seen == n {
			return text, nil
		}
	}
	return "", fmt.Errorf("no assistant reply #%d to copy", n)
}

// mouseEnabled tracks the terminal's mouse-reporting state so a bare /mouse
// toggles instead of always turning reporting on. It starts on to match
// WithMouseCellMotion in NewProgram.
var mouseEnabled = true

// cmdMouse toggles terminal mouse reporting. On (the default) enables
// click-to-select in the debug panel; holding Option (macOS) or Shift still
// selects text in most terminals. Off lets the terminal drag-select natively.
func cmdMouse(args string, out io.Writer) {
	switch strings.ToLower(strings.TrimSpace(args)) {
	case "":
		mouseEnabled = !mouseEnabled
	case "on", "true", "yes":
		mouseEnabled = true
	case "off", "false", "no":
		mouseEnabled = false
	default:
		fmt.Fprintln(out, ui.Dimmed("usage: /mouse [on|off]"))
		return
	}
	if activeProgram != nil {
		activeProgram.Send(ui.MouseModeMsg{Enabled: mouseEnabled})
	}
	if mouseEnabled {
		fmt.Fprintln(out, ui.Dimmed("mouse: on — click debug events; hold Option/Shift to select text"))
	} else {
		fmt.Fprintln(out, ui.Dimmed("mouse: off — drag to select and copy as usual"))
	}
}

// ── conversation persistence ─────────────────────────────────────────────
//
// /save and /load round-trip the message slice through JSON. We persist the
// raw blocks rather than a rendered transcript so tool_use/tool_result pairs
// survive a reload: the provider rejects a tool_use whose result went missing.
//
// One file in the working directory, overwritten on every /save — the cheap
// version of session management. Named sessions would live under
// .harness/sessions/ (internal/memory has the shape for that).

const (
	conversationVersion = 1
	conversationDefault = ".harness_session.json"
)

// conversationDoc is the envelope around the messages. The metadata is
// diagnostic: /load warns when the file came from another provider, since
// block shapes are provider-agnostic but the available tools are not.
type conversationDoc struct {
	Version  int           `json:"version"`
	SavedAt  time.Time     `json:"saved_at"`
	Provider string        `json:"provider"`
	Model    string        `json:"model"`
	Messages []api.Message `json:"messages"`
}

// resolveConversationPath turns the command's optional argument into a path.
// Relative arguments are relative to the cwd, like every other tool here.
func resolveConversationPath(arg string) string {
	if arg == "" {
		return conversationDefault
	}
	return filepath.Clean(arg)
}

func saveConversation(path string, doc conversationDoc) error {
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	// No parent-dir creation: a typo'd path should fail loudly instead of
	// scattering empty directories. The default path is the cwd, which exists.
	return os.WriteFile(path, append(data, '\n'), 0o644)
}

func loadConversation(path string) (conversationDoc, error) {
	var doc conversationDoc
	data, err := os.ReadFile(path)
	if err != nil {
		return doc, err
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return doc, fmt.Errorf("parse %s: %w", path, err)
	}
	if doc.Version > conversationVersion {
		return doc, fmt.Errorf("%s needs a newer harness (file version %d, supported %d)",
			path, doc.Version, conversationVersion)
	}
	if len(doc.Messages) == 0 {
		return doc, fmt.Errorf("%s contains no messages", path)
	}
	return doc, nil
}

func cmdSaveConversationHistory(args string, out io.Writer) {
	msgs := rootAgent.Messages()
	if len(msgs) == 0 {
		fmt.Fprintln(out, ui.Dimmed("nothing to save"))
		return
	}
	path := resolveConversationPath(strings.TrimSpace(args))
	doc := conversationDoc{
		Version:  conversationVersion,
		SavedAt:  time.Now(),
		Provider: ProviderKind(rootAgent.Provider),
		Model:    rootAgent.Provider.Model(),
		Messages: msgs,
	}
	if err := saveConversation(path, doc); err != nil {
		fmt.Fprintf(out, "save: %v\n", err)
		return
	}
	fmt.Fprintf(out, "saved %s to %s\n", ui.Cyan(fmt.Sprintf("%d messages", len(msgs))), path)
}

func cmdLoadConversationHistory(args string, out io.Writer) {
	path := resolveConversationPath(strings.TrimSpace(args))
	doc, err := loadConversation(path)
	if err != nil {
		fmt.Fprintf(out, "load: %v\n", err)
		return
	}
	// Unconditional replace: /load means "make this the conversation".
	rootAgent.SetMessages(doc.Messages)
	fmt.Fprintf(out, "loaded %s from %s\n", ui.Cyan(fmt.Sprintf("%d messages", len(doc.Messages))), path)
	if doc.Provider != ProviderKind(rootAgent.Provider) {
		fmt.Fprintln(out, ui.Dimmed(fmt.Sprintf(
			"note: saved with %s/%s, now running %s/%s — messages are provider-agnostic, tools may differ",
			doc.Provider, doc.Model, ProviderKind(rootAgent.Provider), rootAgent.Provider.Model())))
	}
	// SetMessages only changes what goes to the model. The scrollback is
	// accumulated output, so print a tail to make the load visibly real.
	printConversationPreview(out, doc.Messages, 4, 160)
}

// printConversationPreview shows the last maxMessages messages so the user
// can recognise what context just came back. Lines are clipped: a tool result
// can be an entire file, and the point here is recognition, not replay.
func printConversationPreview(out io.Writer, msgs []api.Message, maxMessages, maxCols int) {
	if len(msgs) == 0 || maxMessages <= 0 {
		return
	}
	tail := msgs
	if len(tail) > maxMessages {
		tail = tail[len(tail)-maxMessages:]
	}
	fmt.Fprintln(out, ui.Dimmed("… recent context:"))
	rendered := strings.TrimRight(api.RenderTranscript(tail), "\n")
	for _, line := range strings.Split(rendered, "\n") {
		if runes := []rune(line); maxCols > 0 && len(runes) > maxCols {
			line = string(runes[:maxCols]) + "…"
		}
		fmt.Fprintln(out, ui.Dimmed("  "+line))
	}
}

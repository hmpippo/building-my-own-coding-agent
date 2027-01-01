# Build Your Own Coding Agent

[![ci](https://github.com/hmpippo/building-my-own-coding-agent/actions/workflows/ci.yml/badge.svg)](https://github.com/hmpippo/building-my-own-coding-agent/actions/workflows/ci.yml)

A hands-on introduction to **harness engineering** — the discipline of building the scaffolding around an LLM that turns it into a useful agent. You'll build a working AI coding agent in Go, then experiment with the parts that matter: providers, tools, compaction strategies, and permissions.

## What is harness engineering?

The model is the engine. The harness is everything else: the loop that calls it, the tools it can use, how its conversation is shaped over time, what it's allowed to do, how the user talks to it.

Get the harness right and a mid-tier model feels great. Get it wrong and a frontier model feels broken. Most of the interesting decisions in tools like Claude Code, OpenCode, and Aider live in their harnesses, not their models.

Harness engineering happens at three layers — **building** the loop and abstractions, **extending** them with new tools or integrations, and **configuring** the behavior via files like `AGENTS.md` and `mcp.json`. Most practitioners spend the bulk of their time in the top layer; this book focuses on building because that's where the mental model is formed. Once you've built one harness, you read every config file with new eyes.

This project is a stripped-down, readable version of those tools, designed to be poked at.

## What you'll build

A terminal-based coding agent (~600 lines of Go) that:

- Talks to Claude (or any LLM you plug in)
- Calls tools — `bash`, `read_file`, `write_file` — to act on your filesystem
- Asks for approval before each tool call
- Compacts long conversations using pluggable strategies
- Supports slash commands (`/help`, `/model`, `/compact`, `/verbose`, …)
- Has a TUI input with history, line editing, and a styled prompt

## Prerequisites

- Go 1.21+ (the project uses generics and the `max` builtin)
- An Anthropic API key — [console.anthropic.com](https://console.anthropic.com) → Settings → API Keys

## Install

Prebuilt binaries (`alexcode`) for macOS and Linux (amd64/arm64) are on the [Releases](https://github.com/hmpippo/building-my-own-coding-agent/releases) page:

```sh
curl -fsSL https://raw.githubusercontent.com/hmpippo/building-my-own-coding-agent/main/install.sh | sh
```

The script picks the right archive for your OS/architecture, verifies its checksum, and installs `alexcode` to `/usr/local/bin` (or `~/.local/bin` if that isn't writable). Re-run the same command to upgrade. Pin a version with `VERSION=v0.1.0`, or choose a directory with `ALEXCODE_INSTALL_DIR=~/bin`.

Go users can also build from source: `go install github.com/hmpippo/building-my-own-coding-agent@latest` (the binary is named after the module by `go install`) or clone and `go run .` as below.

## Quick start

```sh
git clone git@github.com:hmpippo/building-my-own-coding-agent.git
cd building-my-own-coding-agent
go run .
```

On first run, type `/connect` and pick a provider from the list, then paste your API key. The key is saved to `~/.config/harness/credentials.json` (mode `0600`, honoring `$XDG_CONFIG_HOME`), so you only do this once. API keys are read **only** from that file — environment variables are ignored. Run `/connect` again to replace a saved key; saving a key for the active provider takes effect immediately (no restart).

Then switch providers mid-session with the slash command — no restart needed:

```
/provider              # open the provider picker (chains into the model picker)
/provider openai       # swap to OpenAI (defaults to gpt-5-codex)
/provider openai gpt-4o-mini
/provider anthropic
/model                 # open the model picker (type to filter)
/model gpt-5           # change just the model on the current provider
```

No-arg `/provider` and `/model` open a picker modal (↑/↓ select, enter choose, esc cancel; the model picker filters as you type). With no API key saved for the active provider, the model list falls back to the built-in suggestions and the status line shows a `⚠ no API key — /connect` warning; entering a key via `/connect` makes it work immediately. Providers that don't need a key (`mlx`) are left out of `/connect`.

Both providers implement the same [`Provider`](internal/provider/provider.go) interface; the rest of the harness is unchanged when you swap. You can also pick the backend at startup with flags, which is handy in scripts and aliases:

```sh
go run . --provider openai
go run . --provider openrouter --model anthropic/claude-sonnet-4.5
go run . --debug                  # same as HARNESS_DEBUG=1
```

Flags override environment variables, which override the built-in default (`anthropic`). `--provider` typos are fatal; `LLM_PROVIDER` typos still fall back to Anthropic with a warning. Automatic compaction keeps conversation history under `HARNESS_TOKEN_BUDGET` estimated tokens (default `100000`). Run `go run . -h` for the short version.

### OpenRouter and local MLX

The OpenAI adapter also serves any OpenAI-compatible endpoint; two more names are wired up already.

OpenRouter (needs a tool-calling model — `openrouter/free` routes across free models and supports tools):

```sh
LLM_PROVIDER=openrouter go run .            # defaults to openrouter/free; /connect openrouter first
LLM_PROVIDER=openrouter LLM_MODEL=anthropic/claude-sonnet-4.5 go run .
```

Local MLX via `mlx_lm.server` / `mlx_vlm.server` (the server exposes the OpenAI API on port 8080; no key needed):

```sh
mlx_vlm.server --model mlx-community/Qwen2.5-VL-3B-Instruct-4bit --port 8080
# in another shell
LLM_PROVIDER=mlx go run .
```

`/model` with no arguments lists the models the server advertises from `/v1/models` (including which one is loaded), and `/model <id>` switches between them — `mlx_vlm.server` swaps the local model on the next request. `OPENROUTER_BASE_URL` and `MLX_BASE_URL` override the defaults (`https://openrouter.ai/api/v1` and `http://127.0.0.1:8080/v1`). The model must support tool calling or the agent loop has nothing to act with; small local models are fine for a look around, less so for long tool chains — `/compact sliding` keeps the context in check.

### Images

Images are referenced by path and turned into text by the `inspect_image` tool:

- **@ mention** — pick an image in the `@` picker; the marker is annotated with the plain path and an `inspect_image` call hint. The tool also strips a leading `@` if the model passes the mention verbatim.
- **Drag and drop** — terminals paste dropped files as a path (quoted, escaped, or `file://`). A paste consisting entirely of existing image paths is rewritten into the same `@path` marker.
- **Typed paths** — write an image path in prose; the model calls `inspect_image` on it.

`inspect_image` sends only the image and a fixed extraction prompt to a vision-capable model, asking for an overview, verbatim OCR/text, layout/code details, and uncertainty. The text lands as a normal tool result, so history, sessions, transcripts, and compaction stay text-only and work with text-only main models. Extractions are cached by file content under `.harness/image-cache/`; repeat calls and re-reads after compaction are instant. Pass `question` to ask about a specific detail not covered by the first extraction (cached separately).

By default the vision backend follows the active provider. Pin a separate one with flags or env:

```sh
# use a local vision model for images while coding on any provider
go run . --vision-provider mlx --vision-model mlx-community/Qwen2.5-VL-3B-Instruct-4bit
# or
HARNESS_VISION_PROVIDER=openai HARNESS_VISION_MODEL=gpt-4o go run .
```

Images larger than 1568px on the long edge or 4 MiB are downscaled and re-encoded as JPEG before sending. PNG, JPEG, GIF, and WebP are accepted.

Type `/help` to see commands. Try:

- `list the files here`
- `write a hello.txt with a haiku in it`
- `read main.go and tell me how the agent loop works`

Everyday keys: `↑`/`↓` (or `ctrl-p`/`ctrl-n`) walk through previous prompts and `pgup`/`pgdn` scroll the conversation. `ctrl-d`, `ctrl-c`, and `/exit` all quit and summarize the session with a visible spinner; press the key again while the spinner is up to skip the summary. (`ctrl-c` still cancels an in-flight turn immediately, and denies an approval prompt.) The summarizer is capped at 60s. On success the shell prints `[session summary saved]`; on timeout or error nothing is written and you get one explanatory line (a manual skip prints nothing). Set `HARNESS_SUMMARY=off` to skip the summary entirely. Terminal mouse reporting is on by default for click-to-select in the debug panel; hold Option/Shift to drag-select, or use `/mouse off` to restore native drag-select and copy. `/copy [n]` puts the newest (or `n`th-newest) assistant reply on the clipboard with the platform's `pbcopy`/`xclip`/`wl-copy`.

## Architecture in 60 seconds

The harness is built around three orthogonal extension points. Each lives in its own `internal/` package, with a small interface and an in-tree default implementation. Swapping is one line.

```
┌─────────────────────────────────────────────────────┐
│  main.go        wiring · REPL loop · agent loop     │
│  commands.go    /help · /model · /compact · …       │
└─────────────────────────────────────────────────────┘
        │
        ├── internal/api/             shared types (Message, Block, ToolDef, …)
        │
        ├── internal/provider/        Provider interface + Anthropic/OpenAI impls
        │     Send messages → get response. Swap to add a backend.
        │
        ├── internal/tool/            Tool interface + Registry + one file per tool
        │     Self-registers via init() — drop a file in, it appears.
        │
        ├── internal/compact/         CompactionStrategy interface + strategies
        │     SlidingWindow, Summarize, NoCompaction, WithLogging decorator.
        │
        └── internal/ui/              Banner, spinner, Bubble Tea input, styles
              TUI affordances. Readable but less interesting.
```

## Project layout

```
.
├── main.go              wiring + REPL + agent loop + executeTool wrapper
├── commands.go          slash command registry
└── internal/
    ├── api/             Message, Block, ToolDef, Response, RenderTranscript
    ├── provider/        Provider interface + AnthropicProvider / OpenAIProvider
    ├── tool/            Tool interface + Registry + bash / readfile / writefile
    ├── compact/         CompactionStrategy + SlidingWindow / Summarize / Logging
    └── ui/              banner, spinner, input (Bubble Tea), styling helpers
```

`internal/` is enforced by the Go compiler — packages in there can only be imported by code in this same module, which is the right signal for "these aren't meant to be reused as a library."

## The three extension points

### 1. Providers

Want to use OpenAI, Bedrock, or a local model? Implement `Provider`:

```go
type Provider interface {
    Send(ctx context.Context, messages []Message, tools []ToolDef) (Response, error)
    Model() string
    SetModel(name string)
}
```

Then change one line in `main.go`:

```go
llm = provider.NewOpenAIProvider(...)  // instead of provider.NewAnthropicProvider
```

The adapter is the only place that knows the SDK's wire format. The rest of the harness deals in generic `Message` / `Block` / `ToolDef` types. See `internal/provider/anthropic.go` for the reference. OpenAI-compatible endpoints (OpenRouter, a local MLX/Ollama/vLLM server) reuse `NewOpenAICompatibleProvider` with a base URL — see the `openrouter` and `mlx` cases in `main.go`.

### 2. Tools

Want to add `git_diff`, `web_search`, `kubectl`? Create **one file** under `internal/tool/`:

```go
// internal/tool/gitdiff.go
package tool

import (
    "os/exec"

    "github.com/betta-tech/byo-coding-agent/internal/api"
)

type GitDiffTool struct{}

func init() { Default.Register(&GitDiffTool{}) }

func (GitDiffTool) Definition() api.ToolDef {
    return api.ToolDef{
        Name:        "git_diff",
        Description: "Show uncommitted changes in the current repo.",
        InputSchema: map[string]any{},
        Required:    []string{},
    }
}

func (GitDiffTool) Execute(_ string) (string, bool) {
    out, err := exec.Command("git", "diff").CombinedOutput()
    if err != nil { return string(out), true }
    return string(out), false
}
```

Drop the file in. Run `go run .`. Type `/tools` — `git_diff` is in the list, the model can call it. **No edits to `main.go`** — `main` already imports `internal/tool`, so the new file's `init()` runs when the package loads.

### 3. Compaction strategies

Want to test different ways to handle long conversations? Implement `CompactionStrategy`:

```go
type CompactionStrategy interface {
    Compact(ctx context.Context, messages []Message) ([]Message, error)
}
```

Four are included:

| Strategy | What it does |
|---|---|
| `compact.NoCompaction{}` | Never modifies messages |
| `&compact.SlidingWindow{KeepLast: 10}` | Keeps the last N messages, drops older |
| `&compact.TokenBudget{MaxTokens: 100_000}` | Drops oldest whole turns until the estimated token count fits the budget (byte-count proxy by default; pass a `TokenCounter` to swap in a real `count_tokens` call) |
| `&compact.Summarize{Provider: llm, Threshold: 20, KeepRecent: 6}` | Asks the model to summarize old turns once history hits `Threshold` |

Wrap any of them with `compact.WithLogging(inner, "compactions.log")` to record before/after diffs to a file — useful for comparing strategies.

Swap by changing one line in `main.go`:

```go
compactor = &compact.Summarize{Provider: llm, Threshold: 20, KeepRecent: 6}
```

There's a subtle bit: a naive truncation can leave a `tool_use` block without its matching `tool_result`, and the API will 400. The `SafeSplitPoint` helper in `internal/compact/strategy.go` walks back until it finds a "clean" boundary. All strategies route through it.

## Commands

| Command | Effect |
|---|---|
| `/help` | List all commands |
| `/provider [anthropic\|openai\|openrouter\|mlx] [model]` | Pick or swap the LLM provider (no args opens a picker) |
| `/connect [provider]` | Save an API key for a provider in `~/.config/harness/credentials.json` (masked prompt) |
| `/model [name]` | Pick or change the model (no args opens a filterable picker; lists live models from the server when available) |
| `/permission [ask\|allow\|once\|allowlist tool,tool]` | Show or change the tool permission policy |
| `/tokens` | Show cumulative input/output tokens and estimated cost |
| `/debug [on\|off\|clear]` | Toggle the live debug panel (provider calls, tool dispatch, compaction) |
| `/sessions` | Browse saved sessions and resume one |
| `/new` | Start a new session (current one is saved in `.harness/threads/`) |
| `/save [path]` | Save the conversation as JSON (default `.harness_session.json`) |
| `/load [path]` | Replace the conversation with a saved JSON file |
| `/tools` | List registered tools |
| `/skills` | List installed skills and the directories they were loaded from |
| `/context` | Show the `AGENTS.md` context and skills catalog added to the system prompt |
| `/subagents` | List registered and in-flight subagents |
| `/compact [sliding\|token\|summarize\|none]` | Run compaction (configured strategy, or ad-hoc one) |
| `/verbose [on\|off]` | Toggle before/after printing on compaction |
| `/copy [n]` | Copy the newest (or `n`th-newest) assistant reply to the clipboard |
| `/mouse [on\|off]` | Toggle terminal mouse reporting (on by default; off = native drag-select) |
| `/exit` | Quit gracefully, running the session summary (`ctrl-d` twice skips it) |

## Skills

Skills are on-demand instruction packs following the [Agent Skills](https://agentskills.io) format — a directory with a `SKILL.md` whose YAML frontmatter names it and says when to use it:

```markdown
---
name: deploy
description: Use when shipping a release. Covers the build, tag, and deploy checklist.
---

# Deploying

1. Run `go test ./...`
2. ...
```

Drop it in one of these locations (project before user, `.agents` before `.claude`):

- `<project>/.agents/skills/<name>/SKILL.md` — cross-client convention
- `<project>/.claude/skills/<name>/SKILL.md` — Claude Code compatibility
- `~/.agents/skills/<name>/SKILL.md`, `~/.claude/skills/<name>/SKILL.md`

Only the catalog (name + description + path) goes into the system prompt. When a task matches a description, the model calls the `load_skill` tool to pull in the full body, which also reports the skill's directory so bundled scripts and references can be opened with the normal tools. `/skills` lists what loaded; `/context` shows the catalog the model sees. Skills are read at startup, like `mcp.json` and `AGENTS.md` — restart after adding one.

## Now try

In rough order of difficulty:

1. **Add a `git_diff` tool.** Read `tool_bash.go` for the pattern, write a new `tool_git_diff.go`. Verify `/tools` lists it after.
2. **Swap `TokenBudget`'s byte proxy for a real `count_tokens` call.** Set `TokenBudget.Counter` to a provider-backed `TokenCounter`; the strategy and its tests are already isolated from the estimator.
3. **Add a `PermissionPolicy` abstraction.** Currently every tool call goes through `confirm`. Refactor so a policy decides — `AlwaysAllow`, `AlwaysAsk`, `AllowList{names}`. The policy slots into `main.go` like the other extension points.
4. **Add a second provider.** OpenAI, a local Ollama, or a `MockProvider` that records calls (most useful for the next exercise).
5. **Add tests.** With `MockProvider` you can test the agent loop end-to-end without an API call. Compaction strategies are easy to test on synthetic message histories.

## What's not in here yet

- **Streaming.** The model returns a full response before we render anything. Real coding agents stream tokens as they arrive.
- **Tests.** Nothing's automated yet — see exercise 5.
- **Prompt caching.** Every turn re-sends the full history at full price.
- **Multi-line input.** Bubble Tea's `textarea` would unlock Shift-Enter for newlines.
- **Permission policies.** Approval is hardcoded as "ask every time" — see exercise 3.
- **MCP support.** No external tool servers.

Each one is a worthwhile next chapter.

## Documentation

- [`examples/minimal/`](examples/minimal/) — a single-file (~130 lines) version of the agent loop, no abstractions. The fastest way to see "the essence" before any harness machinery shows up. Run with `go run ./examples/minimal`.
- [`follow_along/`](follow_along/en/README.md) — chapter-length narrative on the *why* of every layer in the harness, in the order it was built. Read in order; about an hour total.

If you want a quick taste, start with `examples/minimal/`. If you want the full story, read `follow_along/` in order.

## Acknowledgments

The structure draws on architectural decisions visible in Claude Code, OpenCode, and Aider. The "build your own X" framing comes from *Build Your Own Redis*, *Crafting Interpreters*, and Thorsten Ball's *Writing An Interpreter In Go*.

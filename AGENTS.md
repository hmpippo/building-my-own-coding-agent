## Layout

- `main.go` — wiring: provider, tools, MCP servers, AGENTS.md, root agent, TUI.
- `commands.go` — slash command registry. Touches every extension point.
- `delegate.go` — the delegate tool. Lives in main to avoid an import cycle.
- `internal/api/` — shared message types. No internal deps.
- `internal/provider/` — `Provider` interface + Anthropic adapter.
- `internal/tool/` — `Tool` interface, `Registry`, one file per local tool.
- `internal/mcp/` — wrappers that expose remote MCP server tools as local Tools.
- `internal/compact/` — compaction strategies (no-op, sliding window, summarize, logging decorator).
- `internal/permission/` — tool approval policies (AlwaysAllow, AlwaysAsk, AllowList, AskOnce) and the Switch shared by root + subagents.
- `internal/agent/` — the agent loop. One `Agent` per conversation.
- `internal/subagent/` — `Subagent` interface + research subagent + active tracker.
- `internal/skill/` — Agent Skills (`SKILL.md`) loader: scans skill roots, renders the catalog, backs the `load_skill` tool.
- `internal/ui/` — banner, spinner, the Bubble Tea program that owns the UI.

## Conventions

- **Errors as tool results, not Go errors.** When a tool fails, return
  `(message, true)` so the model can read and recover. Don't crash the loop.
- **One file per tool / strategy / subagent.** Tools self-register via
  `init()`; subagents register explicitly in `main` because they need a
  `Provider` at construction time.
- **The provider abstraction is real.** Anthropic SDK types are only allowed
  in `internal/provider/anthropic.go`. If you find them anywhere else, that's
  a leak.
- **Comments explain *why*, not *what*.** Names carry the *what*.

## Build / run

```sh
go run .         # launches the TUI; run /connect once to save an API key
go build ./...   # sanity check
go vet ./...     # before committing
```

API keys live only in `~/.config/harness/credentials.json` (0600, honoring
`$XDG_CONFIG_HOME`); env vars are ignored. `/connect` prompts for a provider's
key and saves it, and it takes effect immediately when that provider is active.

## Optional config files

- `mcp.json` — MCP server definitions (see `mcp.example.json`).
- `AGENTS.md` — this file. Lives at the repo root and is committed because
  it's documentation; in a real project you'd decide per-repo whether to
  track it.
- `<project>/.agents/skills/<name>/SKILL.md` (and `.claude/skills/`,
  `~/.agents/skills/`, `~/.claude/skills/`) — Agent Skills, following the
  agentskills.io format. Only the name/description catalog is in the system
  prompt; bodies load on demand via `load_skill`.
---
name: add-tool
description: Use when adding or changing a local tool in this harness (internal/tool/*.go). Covers the Tool interface, self-registration via init(), schema and description rules, the error-as-tool-result convention, and verifying the tool with tests.
---

# Adding a local tool

Every local tool lives in its own file under `internal/tool/` and self-registers
from `init()`. `main` already imports the package, so a new file appears in the
registry without touching `main.go`.

## Steps

1. Pick a snake_case name that does not collide with an existing tool. Check
   with `go run .` → `/tools` or by grepping for `Name:` in `internal/tool/`.
2. Copy the skeleton from `references/template.go` (in this skill's directory)
   to `internal/tool/<name>.go`.
3. Implement `Definition()`:
   - Write the description for the model: say what the tool does and when to
     prefer it over alternatives. This is the only documentation the model sees
     at call time.
   - Keep the JSON schema minimal; mark required fields in `Required`.
4. Implement `Execute(ctx, rawInput)`:
   - Unmarshal into a small local struct; return an error result for bad input.
   - Failures return `(message, true)`, never a Go error or panic — the model
     reads the message and recovers. Success returns `(result, false)`.
   - Cap large output (see `read_file`'s pagination and byte limits) instead of
     returning everything.
5. Tests belong in `internal/tool/<name>_test.go`: build JSON inputs with
   `json.Marshal`, call `Execute` directly, and assert both result and error
   flag. Use `t.TempDir()` for any filesystem work.
6. Verify with `./scripts/verify.sh` from this skill's directory (runs gofmt on
   the file, `go vet ./...`, and the tool package tests), then confirm the tool
   shows up in `/tools`.

## Conventions that bite

- The registry is a plain map keyed by tool name: a duplicate silently replaces
  the earlier tool. Give the new tool a distinct name.
- Permission prompts apply by tool name. Write tools that mutate state so the
  policy can see them; don't sidestep the policy inside `Execute`.
- `write_file` gets a diff preview in the approval modal. If you add another
  mutating tool that deserves a preview, extend the `switch` in
  `internal/agent/agent.go`'s `executeTool`.
- For read-only / inspection tools, keep them out of `write_file`-style diff
  logic and return concise text, not raw JSON dumps.

# Proposal

## Why

`plumb hook stop` currently evaluates `git diff` + `git ls-files` across the entire working tree of `cwd` (and runs `task check:fast` whenever any dirty file exists), regardless of what the current agent turn actually did. Because harnesses reset `continuationActive` / `stop_hook_active` on every new user message, read-only turns in a dirty workspace (such as `/btw` sessions alongside pre-existing or concurrent edits) get falsely blocked on every message, while stray cross-repo edits outside `cwd` escape the culprit agent's Stop hook.

## What Changes

- Accept `transcriptPath` (Antigravity) and `transcript_path` (Claude Code / Codex) in `plumb hook stop` stdin payloads.
- Add a stateless, read-only streaming JSONL transcript parser (`internal/lint/transcript.go`) supporting Antigravity, Codex, and Claude Code session transcripts without line-length caps.
- Scope Stop-hook linting and `check:fast` execution to the current user turn:
  - Short-circuit read-only turns (known read-only tools only) to `{}` without invoking packs or `check:fast`.
  - Scope structured-edit-only turns to git-dirty touched file paths grouped by enclosing repository root (`RepoRoot`), catching cross-repo stray edits and running both `plumb` packs and `check:fast` per touched repository.
  - Scope turns involving shell commands, unknown/MCP/subagent tools, or unresolved write targets by filtering repo changes to `mtime >= TurnStart - 1s` (unioned with any explicitly touched git-dirty files), skipping `check:fast` when no files qualify.
- Deduplicate identical Stop-hook blocking reasons across turns using prior Stop-hook records already present in the transcript.
- Fall back cleanly to existing working-tree `changedFilesIn(dir)` behavior whenever `transcriptPath` is absent, unreadable, malformed, unrecognized, or missing a turn boundary.
- Update `ARCHITECTURE.md` to document transcript-scoped Stop-hook resolution.

### Non-Goals & Deferred Items

- **No `PostToolUse` state tracking:** Do not add per-session state files on disk or require extra `PostToolUse` hook entries in harness `hooks.json` configs; preserve `plumb`'s stateless, zero-config architecture.
- **No workspace-boundary write blocking inside `plumb`:** Preventing an agent from editing files outside `workspacePaths` belongs in harness `PreToolUse` hooks, not in `plumb`'s Stop hook.
- **No heuristic shell command parsing:** Shell invocations (`run_command`, `Bash`, `CommandExecution`) rely on filesystem `mtime` scoping rather than attempting fragile AST/shell redirection target inference.

## Capabilities

### New Capabilities

- `stop-hook-turn-scoping`: Stateless transcript-based turn scoping, conservative tool classification, cross-repo touched-file resolution, cross-turn Stop-hook reason deduplication, and fail-safe working-tree fallback for `plumb hook stop`.

### Modified Capabilities

- `stop-hook-fast-gate`: Scope `check:fast` delegation to repositories with in-scope turn changes (skipping repos with no qualifying files and running once per unique touched `RepoRoot` on cross-repo edits).

## Impact

- `internal/lint/hook.go` — extend `stopHookInput`, integrate transcript scoping, per-repo execution, and cross-turn reason deduplication.
- `internal/lint/transcript.go` (new) — streaming JSONL transcript parser for Antigravity, Codex, and Claude Code.
- `internal/lint/scope.go` — helper(s) for grouping explicit touched paths by canonical repository root and resolving per-repo `DiffContext`.
- `internal/lint/hook_test.go` & `internal/lint/transcript_test.go` (new) — unit and integration tests covering all harnesses and edge cases.
- `ARCHITECTURE.md` — update `internal/lint` code map to reflect transcript-scoped Stop hooks.

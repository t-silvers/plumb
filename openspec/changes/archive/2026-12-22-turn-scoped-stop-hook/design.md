# Design

## Context

`plumb hook stop` currently resolves files solely via `changedFilesIn(dir)` (`git diff --name-only --diff-filter=ACM HEAD` + `git ls-files --others --exclude-standard`) and invokes `runFastGate(diff.RepoRoot, stderr)` whenever any dirty file exists in `dir`. See `proposal.md` for motivation and incident background.

Key architectural constraints:
- Zero-config and stateless: no state files written to disk, no background daemons, no `PostToolUse` registrations.
- Strict two-tier severity contract: only `SeverityError` diagnostics enter Stop-hook `reason`.
- Fail-safe on missing/malformed/lagging transcript data: degrade cleanly to `changedFilesIn(dir)`.

## Goals / Non-Goals

**Goals:**
- Parse Antigravity, Codex, and Claude Code JSONL transcripts read-only with unbounded line length (`bufio.Reader.ReadBytes('\n')`).
- Isolate Stop-hook file linting and `check:fast` execution to files actually modified during the current turn, across single or multiple Git repositories.
- Deduplicate identical Stop-hook reasons across turns using transcript records already written by the harness.
- Preserve 100% backward compatibility when `transcriptPath`/`transcript_path` is absent or unreadable.

**Non-Goals:**
- Parsing arbitrary shell command text to infer mutated file paths.
- Persisting turn markers or seen-reason hashes outside the harness transcript.
- Blocking writes outside `workspacePaths` (belongs in harness `PreToolUse`).

## Decisions

### 1. Harness-Dispatched Streaming Parser (`internal/lint/transcript.go`)
- **Decision:** Dispatch record parsing by `harness` (`"antigravity"`, `"codex"`, `"claude"`) using `bufio.Reader.ReadBytes('\n')`.
- **Rationale:** Each harness has distinct turn-boundary and tool-call envelopes observed in live transcripts:
  - **Antigravity:** `USER_EXPLICIT` + `USER_INPUT` (`created_at`), `PLANNER_RESPONSE.tool_calls` with double-JSON-quoted string args (`Path`, `TargetFile`), and `SYSTEM`/`SYSTEM_MESSAGE` containing `Stop hook blocked termination: <reason>` inside `<SYSTEM_MESSAGE>...</SYSTEM_MESSAGE>`.
  - **Codex:** `event_msg` `task_started` (tracking `turn_id` so paired/mid-turn `item_completed(UserMessage)` does not wipe same-turn edits) and legacy `user_message`; nested actions logged under `item_completed` (`FileChange` with exact resolved paths in `changes` + `move_path`, `CommandExecution`, `McpToolCall` with `readOnlyHint`, `HookPrompt.fragments[].text`) alongside direct `custom_tool_call`/`function_call`/`local_shell_call` (`apply_patch`, `exec_command`, `shell`, `shell_command`, `exec`) and `<hook_prompt ...>` user messages. Note: `response_item` `role: "user"` is not treated as a turn boundary when `event_msg` boundaries exist, avoiding `<environment_context>` and `<hook_prompt>` misattribution.
  - **Claude Code:** `type: "user"` with `!isMeta` and non-`tool_result` content (and not a Stop-hook feedback injection) marks turn boundaries; `type: "assistant"` `message.content[]` `tool_use` blocks capture `Edit`/`MultiEdit`/`Write` (`file_path`), `NotebookEdit` (`notebook_path`), and `Bash`.
- **Alternative considered:** Schema-agnostic heuristic JSON sniffing. Rejected because overlapping field names (`type`, `content`, `role`) across harnesses make explicit per-harness parsing clearer, safer, and easier to test against real fixtures.

### 2. Conservative Read-Only Allowlist with `mtime` Fallback
- **Decision:** Short-circuit to `{}` only when every tool call in the current turn is in an explicit allowlist of known read-only tools (plus Codex `McpToolCall` with `readOnlyHint: true`). Route shell tools, subagent-spawning tools (`invoke_subagent`, `swarm`, `run_workflow`, `spawn_agent`, `Agent`, `Task`), unknown/MCP tools, and structured write tools with unextractable paths to the `mtime >= TurnStart - 1s` working-tree filter (unioned with any explicitly touched git-dirty files).
- **Rationale:** Ensures newly introduced harness tools, mutating MCP servers, and delegated subagent edits cannot silently bypass linting, while still excluding pre-existing dirty files (`mtime < TurnStart - 1s`). The 1-second skew accounts for whole-second transcript timestamps (observed in Antigravity `created_at`) and filesystem timestamp granularity.
- **Alternative considered:** Denylist-only classification treating unknown tools as read-only. Rejected due to silent false-negative risk when harnesses rename tools or when MCP/subagent tools write files.

### 3. Per-Repo Target Grouping via Git Dirty-Set Intersection (`internal/lint/scope.go`)
- **Decision:** Group explicit `TouchedPaths` by canonical `gitTopLevel(filepath.Dir(p))` (`engine.CanonicalPath`), load `changedFilesIn(repoRoot)` once per touched repo, and intersect canonical touched paths against that repo's dirty file set. Run `checkFiles` and `runFastGate` once per unique touched `RepoRoot`.
- **Rationale:** Automatically respects `.gitignore`, `.git/info/exclude`, global excludes, reverted/clean files, unborn `HEAD` `DiffContext`, symlinks (`/var` vs `/private/var` on macOS), and non-Git scratch/artifact files (e.g. Antigravity artifacts under `~/.gemini/antigravity/brain/`) without duplicating gitignore logic or leaking secrets scans onto ignored files like `.env`. Also catches stray cross-repo edits with both `plumb` packs and that repo's `check:fast`.
- **Alternative considered:** Running `checkFiles` directly on raw `TouchedPaths` without checking `changedFilesIn(repoRoot)`. Rejected because `engine.ScanSecrets` on a single file path does not filter gitignored files (like `.env`), and non-git Antigravity artifacts would trigger unintended linting.

### 4. Exact-Match Cross-Turn Reason Deduplication
- **Decision:** Extract prior Stop-hook blocking reason bodies from earlier harness records (`SYSTEM_MESSAGE` in Antigravity, `HookPrompt`/`<hook_prompt>` in Codex, Stop-hook feedback/system messages in Claude Code). If the newly computed `reason` matches any prior recorded reason verbatim (after trimming whitespace), return `{}`.
- **Rationale:** Prevents re-blocking on persistent, already-surfaced diagnostics across follow-up user messages without writing state to disk, while still blocking immediately on any new or changed diagnostic.

## Risks / Trade-offs

- **[Concurrent write during unknown/MCP or shell turn]** → If another agent modifies a file in the same repo *after* `TurnStart - 1s` during a turn that invokes a shell or unknown/MCP tool, the `mtime` filter will include it. Accepted trade-off: pre-existing dirty files remain excluded, and pure read-only / structured-edit turns avoid `mtime` entirely.
- **[Transcript flush lag / truncated trailing line]** → If a harness invokes Stop before flushing valid JSONL, `parseTranscriptTurn` fails safe (`ok = false`) on any malformed JSON line or missing turn boundary and degrades to `changedFilesIn(dir)` rather than silently passing.
- **[Multi-repo `check:fast` latency]** → Touching files in multiple repos opting into `check:fast` runs each touched repo's `check:fast` sequentially under `fastgate`'s existing timeout. Mitigated because each repo runs at most once per Stop hook and non-opting repos incur zero subprocesses.

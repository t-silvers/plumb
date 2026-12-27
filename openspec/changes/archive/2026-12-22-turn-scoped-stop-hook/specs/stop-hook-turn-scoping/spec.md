# stop-hook-turn-scoping Specification

## Purpose

Scope `plumb hook stop` strictly to files modified during the current coding-agent turn by parsing harness session transcripts read-only, preventing false blocks on pre-existing dirty edits while catching cross-repo stray edits and preserving fail-safe fallback behavior.

## ADDED Requirements

### Requirement: Stateless current-turn transcript parsing across supported harnesses

`plumb hook stop --harness <codex|antigravity|claude>` SHALL accept either `transcriptPath` or `transcript_path` on `stdin` and parse the referenced JSONL transcript read-only without line-length limits to determine the current user turn boundary, turn start timestamp, tool activity classification, resolved file paths touched by structured write/edit tools, and prior Stop-hook blocking reasons.

#### Scenario: Antigravity double-quoted tool argument paths are normalized

- **WHEN** an Antigravity transcript records a `USER_INPUT` boundary followed by a `PLANNER_RESPONSE` tool call (`edit_file`, `write_file`, `replace_file_content`, `multi_replace_file_content`, or `write_to_file`) whose `Path` or `TargetFile` argument is JSON-quoted inside a string (e.g. `"\"/abs/path/Taskfile.yml\""`)
- **THEN** `plumb` unquotes and resolves the path cleanly as a touched file for the current turn.

#### Scenario: Codex FileChange, apply_patch, and HookPrompt records are parsed

- **WHEN** a Codex transcript records a turn starting at `task_started`, `item_completed` (`UserMessage`), or `user_message` followed by `item_completed` (`FileChange`, `CommandExecution`, `McpToolCall`, `HookPrompt`) or direct `apply_patch` / shell calls
- **THEN** `plumb` extracts touched file paths from `FileChange` entries and `apply_patch` headers, classifies shell/unknown activity accurately without treating `<hook_prompt>` user messages as new user turns, and collects prior `HookPrompt` blocking reasons.

#### Scenario: Claude Code tool_result entries do not reset the user turn boundary

- **WHEN** a Claude Code transcript contains a human `type: "user"` prompt followed by `assistant` `tool_use` blocks (`Edit`, `MultiEdit`, `Write`, `NotebookEdit`, `Bash`) and subsequent `type: "user"` `tool_result` or `isMeta: true` entries
- **THEN** `plumb` anchors the current turn at the human `type: "user"` prompt and retains all tool calls made after it.

#### Scenario: Transcript lines larger than 64 KiB parse without error

- **WHEN** a transcript JSONL file contains a line exceeding 64 KiB (such as large tool output or thinking blocks)
- **THEN** `plumb` parses the transcript completely without truncating or failing due to scanner buffer limits.

### Requirement: Turn-scoped file selection and conservative tool classification

When a valid current turn is parsed, `plumb hook stop` SHALL classify tools using a conservative read-only allowlist: read-only turns SHALL return `{}` immediately; structured-edit-only turns SHALL lint only git-dirty touched files grouped by enclosing `RepoRoot`; and turns with shell, unrecognized/MCP/subagent (excluding Codex `McpToolCall` with `readOnlyHint: true`), or unresolved write tools SHALL filter working-tree changes to `mtime >= TurnStart - 1s` unioned with touched git-dirty files.

#### Scenario: Read-only turn in a dirty repository returns empty decision

- **WHEN** a repository contains a pre-existing modified file with `plumb` errors and the current turn in the transcript contains only known read-only tool calls (such as `read_file`, `Read`, or `view_image`)
- **THEN** `plumb hook stop` returns `{}` with exit code `0` and does not invoke packs or `check:fast`.

#### Scenario: Structured-edit-only turn ignores unrelated pre-existing dirty files

- **WHEN** a repository contains a pre-existing dirty file with `plumb` errors and the current turn only edits a separate clean file via a structured edit tool
- **THEN** `plumb hook stop` checks only the touched file and returns `{}` without reporting diagnostics from the unrelated dirty file.

#### Scenario: Cross-repo stray edit via structured tool blocks the culprit agent

- **WHEN** an agent's `cwd` is a clean repository A and its transcript shows a structured write/edit tool modifying a dirty file with `plumb` errors in repository B
- **THEN** `plumb hook stop` resolves repository B's Git root and `DiffContext`, checks the touched file, and returns the harness blocking decision containing repository B's diagnostic.

#### Scenario: Read-only shell or unknown tool turn excludes pre-existing dirty files via mtime

- **WHEN** a repository contains a dirty file whose modification time is older than `TurnStart - 1s` and the current turn invokes a shell command or unrecognized/MCP tool without modifying any repository file
- **THEN** the `mtime` filter excludes the pre-existing file and `plumb hook stop` returns `{}` without running `check:fast`.

#### Scenario: Mutating shell or unknown tool turn blocks on newly modified files

- **WHEN** a repository contains a dirty file with `plumb` errors whose modification time is at or after `TurnStart - 1s` and the current turn invokes a shell command or unrecognized/MCP tool
- **THEN** `plumb hook stop` includes that file and returns the harness blocking decision with its `SeverityError` diagnostics.

### Requirement: Cross-turn Stop-hook reason deduplication

Before returning a blocking decision when a transcript was parsed, `plumb hook stop` SHALL compare the rendered `reason` against prior Stop-hook blocking reasons recorded earlier in the same transcript and return `{}` if an identical `reason` was already surfaced.

#### Scenario: Identical blocking reason from a prior turn is not repeated

- **WHEN** a prior turn in the transcript already recorded a Stop-hook block with the exact same `plumb` `reason` text and the current turn produces the identical `reason`
- **THEN** `plumb hook stop` returns `{}` instead of re-blocking on the unchanged finding.

#### Scenario: New or changed diagnostic still blocks after a prior Stop-hook block

- **WHEN** a prior turn recorded a Stop-hook block for error A and the current turn produces a different blocking `reason` (error B or changed diagnostic text)
- **THEN** `plumb hook stop` returns the harness blocking decision with the new `reason`.

### Requirement: Fail-safe fallback on missing, unreadable, or untrusted transcripts

Whenever `transcriptPath` / `transcript_path` is omitted, points to a missing or unreadable file, contains malformed JSON, has an unrecognized schema, lacks a user turn boundary, or requires `mtime` filtering without a valid `TurnStart` timestamp, `plumb hook stop` SHALL fall back cleanly to evaluating `changedFilesIn(dir)` without crashing or silently bypassing linting.

#### Scenario: Missing or malformed transcript falls back to working-tree scope

- **WHEN** `plumb hook stop` receives no transcript path, a nonexistent transcript path, malformed JSONL, or a transcript lacking a user turn boundary in a repository with a dirty `plumb`-failing file
- **THEN** `plumb hook stop` falls back to `changedFilesIn(dir)` and returns the harness blocking decision with exit code `0`.

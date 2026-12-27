# stop-hook-turn-scoping Specification

## Purpose

Scope `plumb hook stop` to files modified during the current coding-agent turn by extracting the latest human user-turn start timestamp from harness transcripts read-only and filtering repository changes by modification time, preventing false blocks on pre-existing dirty edits while preserving fail-safe fallback behavior.

## Requirements

### Requirement: Stateless current-turn start timestamp extraction across supported harnesses

`plumb hook stop --harness <codex|antigravity|claude>` SHALL accept either `transcriptPath` or `transcript_path` on `stdin` and stream the referenced JSONL transcript read-only without line-length limits to extract the latest human user-turn start timestamp (`turnStart`).

#### Scenario: Antigravity latest USER_INPUT timestamp is extracted across >64 KiB lines

- **WHEN** an Antigravity transcript contains multiple `USER_EXPLICIT` `USER_INPUT` entries and model lines exceeding 64 KiB
- **THEN** `plumb` extracts the `created_at` (or `timestamp`) of the latest `USER_INPUT` entry without truncation or scanner errors.

#### Scenario: Codex event_msg task_started timestamp is preserved across same-turn UserMessage entries

- **WHEN** a Codex transcript records `event_msg` `task_started` with a `turn_id` followed by `item_completed` (`UserMessage`) carrying the same `turn_id`
- **THEN** `plumb` anchors `turnStart` at `task_started` without advancing it on same-turn `UserMessage` entries.

#### Scenario: Claude Code tool_result, isMeta, and stop-hook feedback entries do not advance turnStart

- **WHEN** a Claude Code transcript records a human `type: "user"` prompt followed by `tool_result`, `isMeta: true`, or `"Stop hook feedback:"` user entries
- **THEN** `plumb` retains the timestamp of the human `type: "user"` prompt as `turnStart`.

### Requirement: Turn-scoped mtime filtering for Stop-hook checks and fast gate

When a valid `turnStart` timestamp is extracted, `plumb hook stop` SHALL filter working-tree changes from `changedFilesIn(dir)` to existing non-directory files whose modification time is at or after `turnStart - 1s`, and SHALL return `{}` without running packs or `check:fast` when no files remain.

#### Scenario: Read-only turn in a dirty repository skips packs and check:fast

- **WHEN** a repository contains pre-existing dirty files with `plumb` errors and a failing `check:fast` task whose modification times predate `turnStart - 1s`
- **THEN** `plumb hook stop` returns `{}` with exit code `0` and does not spawn `task` or run packs.

#### Scenario: Fresh edit blocks without blaming unrelated pre-existing dirty files

- **WHEN** a repository contains a pre-existing dirty file predating `turnStart - 1s` and a newly modified file at or after `turnStart - 1s`
- **THEN** `plumb hook stop` checks only the newly modified file and excludes diagnostics from the pre-existing dirty file.

### Requirement: Fail-safe fallback on missing, unreadable, or untrusted transcripts

Whenever `transcriptPath` / `transcript_path` is omitted, points to a missing or unreadable file, contains malformed JSON, has an unrecognized schema, or lacks a valid `turnStart` timestamp on the latest user turn, `plumb hook stop` SHALL fall back cleanly to evaluating unfiltered `changedFilesIn(dir)`.

#### Scenario: Missing, malformed, or timestamp-less transcript falls back to working-tree scope

- **WHEN** `plumb hook stop` receives no transcript path, a nonexistent file, malformed JSONL, unrecognized JSON, or a latest user turn without a timestamp in a repository with a dirty `plumb`-failing file
- **THEN** `plumb hook stop` evaluates unfiltered `changedFilesIn(dir)` and returns the harness blocking decision with exit code `0`.

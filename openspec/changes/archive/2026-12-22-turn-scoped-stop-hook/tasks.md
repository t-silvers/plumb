# Tasks

## 1. Streaming Transcript Parser (`internal/lint/transcript.go`)

- [x] 1.1 Implement streaming JSONL transcript parsing (`bufio.Reader.ReadBytes('\n')`) for Antigravity, Codex, and Claude Code in `internal/lint/transcript.go` (turn boundaries, `TurnStart`, conservative read-only allowlist, double-quoted Antigravity arg unquoting, Codex `FileChange`/`apply_patch`/`HookPrompt` extraction, Claude `tool_result`/`isMeta` handling, and prior Stop-hook reason extraction), verified by unit tests in `internal/lint/transcript_test.go` covering all three harnesses, >64 KiB lines, and malformed/unrecognized inputs.

## 2. Per-Repo Target Resolution and Turn-Scoped Stop Hook (`internal/lint/scope.go`, `internal/lint/hook.go`)

- [x] 2.1 Add per-repo target grouping helpers in `internal/lint/scope.go` that map explicit touched paths to canonical `gitTopLevel` roots and intersect them with each repo's `changedFilesIn(repoRoot)` dirty set (preserving `DiffContext`, `.gitignore` exclusions, symlink canonicalization, and non-Git skipping), verified by `go test ./internal/lint/...`.
- [x] 2.2 Extend `stopHookInput` and `stopDecision` in `internal/lint/hook.go` to accept `transcriptPath`/`transcript_path`, apply the turn-scoping decision matrix (read-only short-circuit, structured-edit per-repo packs + `check:fast`, shell/unknown `mtime >= TurnStart - 1s` filtering, cross-turn reason deduplication, and fail-safe fallback), and add end-to-end integration tests in `internal/lint/hook_test.go` covering all 9 required scenarios across Antigravity, Codex, and Claude Code.

## 3. Architecture Docs & Full Verification

- [x] 3.1 Update `ARCHITECTURE.md` to document stateless transcript-scoped Stop-hook resolution in `internal/lint`, verified by reading the updated section against the implementation.
- [x] 3.2 Run `task check` (`mise fmt --check`, `gofmt`, `go vet`, `ast-grep` rule tests, and `gotestsum ./...`) and verify every check exits 0 cleanly.

## Workflow follow-up

- Sync delta specs into `openspec/specs/` and archive the completed `turn-scoped-stop-hook` change.
- Validate the archived specs with `openspec validate --specs`.

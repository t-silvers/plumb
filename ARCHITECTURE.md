# Architecture

This document describes the high-level structure of `plumb`, where key parts of the codebase live, and the invariants that hold across packages.

## Bird's-Eye View

`plumb` is a fast, zero-config CLI for project-level invariants that sit in the seams between formatters and language linters: portable tool configuration (`mise.toml`, `Taskfile.yml`, `pyproject.toml`, `profiles.yml`), framework-specific footguns (`dlt`, `dbt`, Quarto/Marimo reports), secrets, and local runtime hygiene.

Every invocation follows a single linear pipeline:

```text
CLI / Stop hook  ──▶  scope resolution  ──▶  packs + engines  ──▶  Reporter  ──▶  text / JSON / hook decision
  (cmd/plumb,          (explicit files,       (CUE, Betterleaks,    (in-memory     (rendered once at the
   internal/lint)       git diff, or dir)      ast-grep, yaml/sh)    diagnostics)   CLI boundary)
```

`plumb` is stateless and read-only: it inspects files on disk, emits structured diagnostics, and exits with a deterministic status code (`0` clean or advisory-only, `1` errors, `2` usage/tool/IO error).

## Code Map

### `cmd/plumb`

Thin executable entrypoint. Resolves the build version, constructs the ordered slice of registered packs, injects the in-process secret scanner, and delegates to `internal/lint.App.Run`. Keeping `main` minimal lets CLI and hook behavior be tested end-to-end in-process under `internal/lint`.

### `internal/diag`

Defines the shared `Diagnostic` record (`Path`, `Line`, `Col`, `RuleID`, `Severity`, `Message`, `Hint`) and the concurrency-safe `Reporter`. All text, deduplicated Stop-hook text (`WriteText`), and JSON formatting lives here so packs never write directly to stdout or stderr.

### `internal/lint`

Owns CLI dispatch, pack contracts, Git diff scoping, and the agent Stop-hook adapter:

- **`cli.go`** — builds the Cobra command tree (`audit`, `check`, `hook`, `doctor`, `version`, and dynamically registered per-pack subcommands), exports the Usage KDL spec via `--usage-spec` (`cobra_usage`), enforces fail-closed subcommand/flag/scope validation, filters diff-scoped files by each pack's repo-relative `SkipDir` predicate, centralizes single-pass secret scanning for `audit`, and maps `Reporter` state to exit codes.
- **`pack.go`** — defines ordered pack descriptors with command metadata, directory-skip predicates, directory validation and batch file checks. `DiffContext` carries a Git baseline for scoped checks. Direct pack invocations share target selection and file scanning. Directory checks control when to scan secrets, while audit owns one central scan.
- **`scope.go`** — resolves `--changed` (uncommitted tracked edits plus untracked non-ignored files, including unborn `HEAD`) and `--branch <ref>` (merge-base diff) via `git`.
- **`transcript.go`** — stateless, streaming JSONL reader (no line-length cap) that extracts the latest human user-turn start timestamp from Antigravity, Codex, and Claude Code transcripts.
- **`hook.go` & `fastgate.go`** — adapts `plumb check --changed --secrets` to the Stop-hook JSON protocols expected by Codex, Claude Code, and Antigravity: filtering dirty working-tree files to `mtime >= turnStart - 1s` when a valid transcript turn timestamp is available (failing safe to full `changedFilesIn` otherwise), deduplicating repeated `(RuleID, Hint)` blocks, enforcing single-retry loop guards, filtering strictly to `error` diagnostics, and optionally running a repository-root `Taskfile.yml`'s public `check:fast` task under a bounded process-group timeout and capped output budget.

### `internal/engine`

Reusable checking engines shared across packs:

- **`cue.go`** — compiles embedded CUE schemas once (`sync.Once`), indexes `@plumb(rule="...", hint="...")` schema attributes by line so CUE unification failures map to stable rule IDs and remediation hints, and decodes TOML, JSON, JSONC (via line/column-preserving comment and trailing-comma stripping), and YAML inputs with source positions.
- **`secrets.go`** — embeds Betterleaks in-process with its prefilter, skips binaries and gitignored paths in Git repos, and applies a narrow exemption filter for common non-secret data-modeling key names (such as `citation_key` or `surrogate_key`).
- **`astgrep.go`** — concatenates embedded YAML rule files for `ast-grep scan --inline-rules --json=stream` and fails closed if `ast-grep` exits non-zero without valid error diagnostics.
- **`gitignore.go`** — wraps `git check-ignore` and provides shared Git repo-root discovery.
- **`files.go`** — walks files with pack-specific pruning and provides common file, directory and symlink checks.

### `internal/taskyaml`

Shares ordered YAML mapping reads, primary Taskfile selection and local include resolution between the Taskfile analyzer and the Stop hook. The analyzer follows recursive includes. The hook checks only the repository root and direct includes exposing the gate.

### `internal/packs/<pack>`

Self-contained rule packs (`biome`, `dbt`, `dlt`, `mise`, `openspec`, `python`, `report`, `taskfile`). Each pack owns its own embedded CUE schemas (`cue/`), `ast-grep` rules and native rule test suites (`ast/`, `ast-tests/`, `sgconfig.yml`), Go analysis helpers, and unit tests.

Every pack supports three execution modes:

1. **File/diff mode (`plumb check`, `plumb hook stop`):** Inspects only the passed files and stays silent on unrelated paths so cross-repo runs never emit false positives.
2. **Audit mode (`plumb audit [dir]`):** Auto-detects whether the pack applies to a directory, skips inapplicable frameworks silently (without requiring `ast-grep` when no Python files exist), and leaves secret scanning to `plumb audit`'s single central pass.
3. **Explicit directory mode (`plumb <pack> [dir]`):** Walks a repository, enforces strict framework-presence and repo-level invariants (such as `.gitignore` rules, missing required configs, or optional local runtime state like `dlt` pipeline dirs and DuckDB files), and optionally scans for secrets.

## Architectural Invariants

- **Zero-config and stateless:** Policy lives in each repository's native configuration files (`pyproject.toml`, `mise.toml`, `Taskfile.yml`, etc.). `plumb` requires no project-level config file of its own, starts no background processes, and writes no state to disk.
- **Data separated from presentation:** Packs emit plain `Diagnostic` structs into a `Reporter` and never format output themselves. Text formatting, JSON serialization, and Stop-hook JSON envelopes are produced strictly at the CLI boundary in `internal/diag` and `internal/lint`.
- **Two-tier severity contract:** `error` diagnostics exit `1` and block Stop hooks; `advisory` diagnostics render on the CLI with exit `0` and never block or appear in Stop-hook prompts.
- **Fail closed on operational errors, never silently pass:** Bad flags, missing required external tools, unresolvable Git base refs, directory arguments passed to `plumb check`, and malformed tool output exit `2` rather than succeeding silently.
- **In-process first, batched when external:** Schema validation (`cue`), secret scanning (`betterleaks`), and Taskfile YAML/shell parsing (`yaml/v3`, `mvdan/sh`) run in-process. External binaries (`ast-grep`, `git`, `duckdb`) are called only by packs that require them, and `ast-grep` is batched once per ruleset bucket rather than once per file.
- **Diff-scoped grace for legacy config sections:** When checking uncommitted or branch diffs, `python` compares `[tool.ruff]` and `[tool.ty]` subtrees against the Git baseline and downgrades untouched sections to `advisory`, preventing unrelated edits (like dependency or version bumps) from blocking while full runs still enforce `error`.

## Boundaries

`plumb` intentionally leaves adjacent responsibilities to dedicated tools:

- **Formatting:** Dedicated formatters (`gofmt`, `ruff format`, `biome`, `mise fmt`, etc.) own code formatting. `plumb` validates configuration invariants and never rewrites source files.
- **General language linting and type checking:** Language-native linters and type checkers (`ruff`, `ty`, `biome lint`, `go vet`) own broad language rules. `plumb` verifies that those tools are wired safely and catches narrow framework traps they do not cover.
- **Task orchestration and continuous monitoring:** Multi-step verification workflows belong in `Taskfile.yml` and CI rather than inside `plumb`.
- **Workspace write boundaries and concurrent-agent isolation:** Blocking stray edits outside a workspace belongs in harness `PreToolUse` hooks or sandboxes, and isolating concurrent writers belongs in Git worktrees. `plumb hook stop` scopes checks within `cwd` to files modified since the current turn's start timestamp (`mtime >= turnStart - 1s`) rather than attributing individual tool calls across repositories.

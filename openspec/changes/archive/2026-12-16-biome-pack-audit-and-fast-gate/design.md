# Design

## Context

See `proposal.md` for motivation and scope. Relevant observed structure in `plumb` (`v0.6.0`):

- `internal/engine/cue.go` decodes `.toml`, `.json`, `.yaml`, and `.yml` via `decodeTarget`; `cuejson.Extract` requires strict RFC 8259 JSON and rejects comments and trailing commas.
- `internal/packs/report/` currently embeds `cue/biome.cue` and validates `biome.json` only inside `paper/`/`notebooks/` repositories, unconditionally requiring `!!.beads`, `!!.agents`, and `!!openspec`.
- `internal/lint/cli.go` dispatches `check` (strictly file/diff-scoped; rejects directories with exit `2`), `hook stop`, `doctor`, and per-pack subcommands. Four packs (`dbt`, `dlt`, `python`, `report`) run Betterleaks independently inside `Run` and emit missing-framework errors when invoked on non-matching directories.
- `internal/diag/diag.go` keeps `Diagnostic` presentation-free and renders text via `WriteText(w, errorsOnly)` / `Format(d)`. Several rules (notably `internal/packs/taskfile/rules.go`) emit distinct parameterized `Hint` strings under a single `RuleID`.
- `internal/lint/hook.go` implements the cross-harness Stop hook (`codex`, `antigravity`, `claude`) with a one-retry loop guard (`stop_hook_active` / `continuationActive`).

## Goals / Non-Goals

**Goals:**
- Support `.jsonc` in `internal/engine/cue.go` with exact 1-based line and column diagnostics and zero new third-party dependencies in `go.mod`.
- Provide a dedicated repo-agnostic `biome` pack (`internal/packs/biome/`) that supports allowlist configs, rejects `vcs.useIgnoreFile: true`, and checks exclusions contextually without false positives.
- Provide `plumb audit [dir]` through an explicit `AuditPack` interface with single-pass secret scanning, zero absent-framework errors, and zero `ast-grep` requirement on non-Python repos.
- Reduce Stop-hook prompt noise via `(RuleID, Hint)` deduplication and add safe, bounded, fail-open `check:fast` Taskfile delegation without turning `plumb` into a parser zoo or daemon.
- Structure implementation in two clean waves: Wave 1 (static JSONC + `biome` pack + `plumb audit`) followed by Wave 2 (Stop-hook prompt budget + `check:fast` fast gate).

**Non-Goals:**
- Implementing a `dprint` pack, generic `DiffPack` baseline ratcheting, or `--format sarif|sensor` (all deferred until concrete live configs/consumers exist).
- Moving `.jscpd.json` or `.habit-hooks/config.toml` out of `internal/packs/python/`.
- Executing file formatters or spawning background polling daemons.

## Decisions

### 1. Zero-dependency line/column-preserving JSONC stripper in `internal/engine/cue.go`
- **Choice:** Add an internal helper `stripJSONC(src []byte) []byte` (~50 LOC) invoked for `.jsonc` in `decodeTarget` before `cuejson.Extract`:
  - Track string literal state (`"` with `\` escapes) so comment tokens and commas inside strings are untouched.
  - Replace `// ...` and `/* ... */` bytes outside strings with ASCII spaces while preserving `\n` (and `\r`) verbatim so every subsequent token keeps its exact original 1-based line and column.
  - Replace trailing `,` outside strings when the next non-whitespace, non-comment byte is `}` or `]` with ASCII space.
- **Alternatives considered:**
  - *Delegating `.jsonc` to `cue/parser`:* Rejected because CUE's parser supports `//` line comments and trailing commas but rejects `/* ... */` block comments.
  - *Adding a third-party JSONC dependency (e.g., `hujson`/`jsonc`):* Unnecessary dependency weight in `go.mod` for a small, easily unit-tested state machine.

### 2. Dedicated `biome` pack evaluated via decoded CUE value in Go (removing `report/cue/biome.cue`)
- **Choice:** Create `internal/packs/biome/` registered in `cmd/plumb/main.go` (`plumb biome [--json] [path...]`) and remove `biome.json` handling and `cue/biome.cue` from `internal/packs/report/`. Decode `biome.json`/`biome.jsonc` through CUE's JSON/JSONC decoder and evaluate rules in Go (mirroring `internal/packs/python/pyproject.go`) so filesystem/git context and line/column positions combine cleanly:
  - `biome/no-vcs-ignore` (`error`): flag `vcs.useIgnoreFile == true`.
  - `biome/includes-required` (`error`): require `files.includes` as a string array.
  - Broad-include detector: treat `files.includes` as broad when any non-negated entry matches a root/recursive catch-all (`**`, `*`, `.`, `./`, `./**`, `./*`).
  - Under broad includes only:
    - `biome/exclude-agents` (`error`): require a `!!` exclusion matching `.agents` (`^!!(\*\*/)?\.agents(/\*\*)?$`).
    - `biome/exclude-beads` (`error`): require `!!.beads` only when `<configDir>/.beads` directory exists.
    - `biome/exclude-openspec` (`error`): require `!!openspec` only when `<configDir>/openspec` exists and is gitignored (`engine.CheckGitignored`).
  - Directory runs (`plumb biome [dir]` and `AuditDir`) walk the directory (skipping hidden/vendored/skipped dirs) and exit `0` silently when no `biome.json`/`biome.jsonc` is present (matching `mise` and `taskfile`).
- **Alternatives considered:**
  - *Keeping `biome.json` in `report` or creating a vague `hygiene` pack:* Rejected because 5 of 7 existing packs are tool-named (`dbt`, `dlt`, `mise`, `openspec`, `taskfile`), and `biome` belongs at parity alongside future `dprint`.
  - *Pure CUE schema without Go context:* Cannot distinguish committed OpenSpec stores (which intentionally format `openspec/`) from gitignored local `openspec/` or detect whether `.beads/` exists.

### 3. `plumb audit [dir]` with `AuditPack` interface and centralized secret scanning
- **Choice:** Add `type AuditPack interface { AuditDir(dir string, r *diag.Reporter) (ran bool, err error) }` in `internal/lint/pack.go` and a new top-level command `plumb audit [--no-secrets] [--json] [dir]` (default `.`) in `internal/lint/cli.go`.
  - Keep `plumb check <dir>` failing closed with exit `2` (updating its hint text to also mention `plumb audit <dir>`).
  - Run `engine.ScanSecrets(target, r)` once centrally in `runAudit` unless `--no-secrets` is set; individual `AuditDir` implementations never invoke `ScanSecrets`.
  - Pack `AuditDir` applicability:
    - `biome`: runs iff ≥1 `biome.json` or `biome.jsonc` found.
    - `dbt`: runs iff ≥1 `dbt_project.yml` or `profiles.yml` found.
    - `dlt`: runs iff ≥1 `.dlt/config.toml` found (full checks + AST) or any `.py` imports `dlt` (embedded AST only, never emitting `dlt/missing-config`).
    - `mise`: runs iff ≥1 committed `mise*.toml` found.
    - `openspec`: runs iff `openspec/` exists and is not gitignored.
    - `python`: runs config checks iff ≥1 `pyproject.toml`, `.habit-hooks/config.toml`, or `.jscpd.json` found; invokes `ast-grep` only iff ≥1 `.py` file exists under `dir` (so Go/docs repos never require `ast-grep` on `PATH`).
    - `report`: runs iff `paper/` or `notebooks/` exists.
    - `taskfile`: runs iff ≥1 Taskfile discovered.
  - Keep explicit `plumb <pack> [dir]` subcommands strictly enforcing missing-project errors (`python/missing-pyproject`, `dlt/missing-config`, `report/not-report-project`) for CI starter smoke tests.
- **Alternatives considered:**
  - *`plumb check --all` or `plumb check <dir>`:* Rejected because `check` is file/diff-scoped (`--secrets` off by default, diff-downgraded `pyproject.toml`), whereas repo-wide audits need full structural/gitignore checks and centralized secret scanning on by default.

### 4. Stop-hook `(RuleID, Hint)` edge deduplication
- **Choice:** Add `TextOptions{ErrorsOnly bool, DedupHints bool}` and `WriteTextWithOptions(w io.Writer, opts TextOptions) error` in `internal/diag/diag.go` (keeping `WriteText(w, errorsOnly)` backwards-compatible). Track emitted `(d.RuleID, strings.TrimSpace(d.Hint))` pairs; emit the `hint:` block only on the first occurrence of each pair while printing every diagnostic location/message line. `plumb hook stop` calls `WriteTextWithOptions(&findings, diag.TextOptions{ErrorsOnly: true, DedupHints: true})`.
- **Alternatives considered:**
  - *Deduplicating on `RuleID` alone:* Rejected because `internal/packs/taskfile/rules.go` emits distinct parameterized hints under shared rule IDs (`taskfile/included-file-global-leak`, `taskfile/builtin-var-collision`, etc.); keying on `RuleID` alone would silently drop actionable guidance.
  - *Grouping diagnostics into a new struct/JSON schema:* Rejected to keep `diag.Diagnostic` presentation-free and `--json` backwards-compatible.

### 5. Option C `check:fast` Taskfile delegation in `plumb hook stop`
- **Choice:** Add `internal/lint/fastgate.go` (plus `fastgate_unix.go` / `fastgate_other.go` for `Setpgid` + negative-PID `SIGKILL` cleanup on macOS/Linux):
  - **Discovery:** Inspect only `diff.RepoRoot` for primary root Taskfile names (`Taskfile.yml`, `Taskfile.yaml`, `taskfile.yml`, `taskfile.yaml`) via `go.yaml.in/yaml/v3` (never climbing above `RepoRoot`, zero `task` subprocess on non-opting repos). Match top-level `tasks["check:fast"]`, or narrow local-include fallback (`includes.check` containing task `fast`, or `flatten: true` local include containing `check:fast`; ignore remote includes).
  - **Invocation:** Run `task -t <rootTaskfile> -d <repoRoot> check:fast` with zero required args, `Stdin = nil`, and child env appending `NO_COLOR=1`, `CLICOLOR=0`, `FORCE_COLOR=0`, `PLUMB_SKIP_STOP_HOOK=1`.
  - **Lifecycle & retry coupling:** Always run both `checkFiles` (`plumb` packs + secrets) and `check:fast` in the same Stop-hook pass (never short-circuit on `plumb` errors) so the agent receives all blocking findings within the single allowed retry turn.
  - **Bounds & fail-open guards:** Default timeout `15s` (override via `PLUMB_FAST_GATE_TIMEOUT`), kill entire child process group on deadline, warn to `stderr`, and fail-open on timeout, missing `task` binary, or `internal: true` `check:fast`. Honor `PLUMB_SKIP_FAST_GATE=1` alongside `PLUMB_SKIP_STOP_HOOK=1`. Read combined stdout+stderr through a `64 KiB` bounded buffer, strip ANSI CSI/OSC sequences, keep the leading `40` lines / `4 KiB` (whichever hits first), and append `... (truncated; run 'task check:fast' for full output)` when truncated.
  - **Advisory hygiene & dogfooding:** Add `taskfile/fast-gate-internal` and `taskfile/fast-gate-formatter` `advisory` checks in `internal/packs/taskfile/rules.go` when a Taskfile defines `check:fast`, and add `check:fast` (`go vet ./...`) to `plumb/Taskfile.yml`.
- **Alternatives considered:**
  - *`check:agent` / `hook:stop` / `lint:changed` task names:* Rejected because Go Task requires CLI-invoked tasks to be public (making agent-specific names leak into human `task --list`), and `lint:changed` breaks whole-repo typecheckers (`ty`, `go vet`, `openspec validate`) and standalone human runs.
  - *Passing changed files via CLI args or `PLUMB_CHANGED_FILES`:* Rejected in v1 due to Go Task `CLI_ARGS` space-splitting, `ARG_MAX`, POSIX NUL-in-env limits, and `Taskfile.yml` coupling to `plumb`; fast semantic checks run sub-second whole-repo with warm caches.
  - *Plain `exec.CommandContext`:* Rejected because killing only `task` leaves grandchild linter processes holding stdout/stderr pipes open and hanging `cmd.Wait()`.

## Risks / Trade-offs

- **Pre-v1 rule-ID move (`report/biome-*` → `biome/*`)** → Document clearly in `README.md` and update `internal/packs/report/pack_test.go`; `plumb` is `0.x` and moving now avoids duplicate findings permanently.
- **Cold-cache `check:fast` latency exceeding `15s` in heavy repos** → Fail-open timeout prevents bricking agent replies, and `PLUMB_FAST_GATE_TIMEOUT` / `PLUMB_SKIP_FAST_GATE=1` give immediate per-repo or per-session tuning without editing `plumb`.
- **Pure file deletions in `changedFilesIn` (`--diff-filter=ACM`)** → Deleting a file currently yields `len(files) == 0` and skips the Stop hook; acceptable in v1 to keep clean/Q&A turns zero-cost, and easy to revisit if deletion-only broken imports become frequent.
- **Cross-platform process-group kill** → Isolate `syscall.SysProcAttr{Setpgid: true}` and `syscall.Kill(-pid, syscall.SIGKILL)` behind `//go:build unix` (`fastgate_unix.go`) with a clean `cmd.Process.Kill()` fallback (`fastgate_other.go`) so non-Unix builds still compile.

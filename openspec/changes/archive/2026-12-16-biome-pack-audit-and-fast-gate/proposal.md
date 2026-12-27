# Proposal

## Why

Four concrete gaps limit `plumb` as a stateless invariant checker and cross-harness coding-agent gatekeeper today: (1) `biome.json` hygiene is trapped inside the `report` pack (invisible outside `paper/`/`notebooks/` repos, unable to parse `.jsonc`, and incompatible with explicit allowlist `files.includes` or OpenSpec store repos); (2) there is no single repo-wide command to audit all applicable packs without tripping missing-framework errors or scanning secrets four times; (3) repeated identical `hint:` lines waste agent context tokens in Stop-hook replies; and (4) `plumb hook stop` catches `plumb`'s own invariants while leaving fast semantic linters/typecheckers (`ruff check`, `ty`, `biome lint`, `go vet`) unenforced in unsupervised agent sessions. Addressing these four empirically grounded items together prepares `plumb` cleanly for future `dprint` adoption while staying strictly stateless and zero-config.

## What Changes

- **Line/column-preserving JSONC decoding (`internal/engine/cue.go`):** Support `.jsonc` inputs (stripping `//` line comments, `/* ... */` block comments, and trailing commas while preserving exact line/column numbers) ahead of CUE JSON decoding.
- **Dedicated `biome` pack (`internal/packs/biome/`, `plumb biome [dir|file]`):**
  - **BREAKING (pre-v1):** Move Biome config validation out of `internal/packs/report` (`report/biome-*`) into a standalone repo-agnostic `biome` pack (`biome/*`) covering both `biome.json` and `biome.jsonc`.
  - Rework rules to reflect empirical Biome constraints: reject `vcs.useIgnoreFile: true` (`biome/no-vcs-ignore`), require explicit `files.includes` (`biome/includes-required`), and gate broad-include exclusions (`!!.agents`, contextual `!!.beads` only when `.beads/` exists, and contextual `!!openspec` only when `openspec/` is gitignored/local rather than intentionally formatted) so explicit allowlist configs pass cleanly.
- **Repo-wide auto-detecting audit (`plumb audit [--no-secrets] [--json] [dir]`):**
  - Introduce an optional `AuditPack` interface (`AuditDir(dir string, r *diag.Reporter) (ran bool, err error)`) across all packs so `plumb audit` discovers and runs every applicable pack without emitting absent-framework errors (`missing-pyproject`, `missing-config`, `not-report-project`) or requiring `ast-grep` on non-Python repositories.
  - Centralize Betterleaks secret scanning once inside `plumb audit` (on by default, `--no-secrets` to skip) instead of re-scanning per pack.
- **Stop-hook prompt budgeting & Option C `check:fast` delegation (`internal/diag`, `internal/lint/hook.go`, `internal/packs/taskfile`):**
  - Add Stop-hook text rendering that deduplicates repeated hints keyed on `(RuleID, strings.TrimSpace(Hint))`—preserving distinct parameterized hints (e.g., `taskfile` rules) and keeping `Diagnostic` structs and `--json` output unchanged.
  - Extend `plumb hook stop --harness <codex|antigravity|claude>` to detect a public `check:fast` task in the repo-root Taskfile via in-process YAML parsing (zero subprocess overhead when absent), invoke `task -t <rootTaskfile> -d <repoRoot> check:fast` with zero required args under a bounded `15s` timeout (`PLUMB_FAST_GATE_TIMEOUT`) with process-group kill (`Setpgid: true`) and fail-open timeout semantics, cap ANSI-stripped output at `40` lines / `4 KiB` (64 KiB read cap), combine failures with `plumb`'s own errors in the single retry pass, and support `PLUMB_SKIP_FAST_GATE=1`.
  - Add an opt-in `advisory` check in `internal/packs/taskfile` when a Taskfile defines `check:fast` as `internal: true` or runs mechanical formatters inside it, and dogfood `check:fast` (`go vet ./...`) in `plumb`'s own `Taskfile.yml`.

### Explicit Non-Goals & Deferred Roadmap

- **Deferred — `dprint` pack:** Deferred until 1–2 real repositories adopt `dprint.json(c)` so plugin pinning, Wasm sandbox config-drift, and single-formatter ownership checks are forged against live configs rather than speculated up front. JSONC support in this change lays the engine prerequisite.
- **Deferred — Generic `DiffPack` ratchets & `--format sarif|sensor`:** Deferred until active CI workflows or downstream inferential reviewers consume those outputs.
- **Non-goal — Moving `.jscpd.json` / `.habit-hooks/config.toml` out of `python`:** Kept in `python` (`python.AuditDir` validates them whenever present without requiring `pyproject.toml`) to preserve `plumb python .` coverage and avoid a catch-all junk-drawer pack.
- **Non-goal — Sidecar daemon, watch mode, TUI, formatting execution, or per-repo `.plumb.yaml`:** Permanently out of scope.

## Capabilities

### New Capabilities

- `biome-pack`: Repo-agnostic Biome configuration hygiene (`biome.json` and `biome.jsonc`) with line/column-preserving JSONC decoding, `vcs.useIgnoreFile: false` enforcement, allowlist-compatible `files.includes` gating, and contextual exclusions.
- `repo-audit`: Auto-detecting full-repository audit command (`plumb audit [dir]`) orchestrating applicable packs via `AuditPack` with single-pass secret scanning and silent skipping of inapplicable frameworks.
- `stop-hook-fast-gate`: Token-efficient Stop-hook text rendering with `(rule_id, hint)` deduplication and optional zero-arg delegation to a repository's public `check:fast` Taskfile target under bounded timeout, process-group isolation, and capped output.

### Modified Capabilities

_(None — first OpenSpec change in `plumb`.)_

## Impact

- **Engine & diagnostics:** `internal/engine/cue.go` (JSONC stripper + `.jsonc` dispatch), `internal/diag/diag.go` (edge text rendering option for `(RuleID, Hint)` deduplication).
- **CLI & hook orchestration:** `cmd/plumb/main.go` (register `biome.New()`), `internal/lint/pack.go` (`AuditPack` interface), `internal/lint/cli.go` (`plumb audit` subcommand), `internal/lint/hook.go` (deduplicated Stop-hook rendering + `check:fast` YAML discovery and bounded subprocess execution).
- **Packs:** New `internal/packs/biome/` package; `internal/packs/report/` drops `cue/biome.cue` and duplicate `biome.json` checks; all packs (`biome`, `dbt`, `dlt`, `mise`, `openspec`, `python`, `report`, `taskfile`) implement `AuditPack`; `internal/packs/taskfile/` adds `check:fast` advisory hygiene.
- **Repo dogfooding & docs:** `Taskfile.yml` adds `check:fast`; `README.md` and `ARCHITECTURE.md` updated alongside implementation in the apply phase.

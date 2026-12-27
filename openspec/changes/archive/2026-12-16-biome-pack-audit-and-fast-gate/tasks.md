# Tasks

## 1. Wave 1 — JSONC Engine & Dedicated `biome` Pack

- [x] 1.1 Implement zero-dependency line/column-preserving `stripJSONC` and `.jsonc` dispatch in `internal/engine/cue.go` (plus exported `DecodeJSONC` helper for Go packs); verify with unit tests in `internal/engine/cue_test.go` covering `//` comments, multi-line `/* ... */` comments, trailing commas, quoted strings containing comment tokens, and exact 1-based line/column preservation.
- [x] 1.2 Create `internal/packs/biome/` (`biome/no-vcs-ignore`, `biome/includes-required`, broad-include-gated `biome/exclude-agents`, contextual `biome/exclude-beads`, contextual `biome/exclude-openspec`), register `biome.New()` in `cmd/plumb/main.go`, and verify with unit tests in `internal/packs/biome/pack_test.go` covering `biome.json`, `biome.jsonc`, allowlist configs, broad configs, OpenSpec stores (committed `openspec/`), gitignored `openspec/`, `.beads/` presence/absence, and silent exit `0` when absent.
- [x] 1.3 Remove `biome.json` validation and `cue/biome.cue` from `internal/packs/report/`, update `internal/packs/report/pack_test.go` and `README.md` pack summary, and verify `go test ./internal/packs/report ./internal/packs/biome` passes with zero duplicate Biome findings in report repos.

## 2. Wave 1 — Repo-Wide Auto-Detecting `plumb audit`

- [x] 2.1 Add `AuditPack` (`AuditDir(dir string, r *diag.Reporter) (ran bool, err error)`) to `internal/lint/pack.go` and implement `AuditDir` across all 8 packs (`biome`, `dbt`, `dlt`, `mise`, `openspec`, `python`, `report`, `taskfile`) without per-pack secret scans, without absent-framework errors, and without invoking `ast-grep` when no `.py` files exist; verify via pack unit tests covering matching and non-matching directories.
- [x] 2.2 Implement `plumb audit [--no-secrets] [--json] [dir]` in `internal/lint/cli.go` (default `.`, centralized single-pass Betterleaks scan, standard `0`/`1`/`2` exit codes, updated `plumb check <dir>` error hint, updated `printUsage`), update `README.md` usage docs, and verify via `internal/lint/cli_test.go` covering clean polyglot repos, error repos, single-pass deduplicated secret reporting, `--no-secrets`, `--json`, and non-Python repo audits with `ast-grep` absent from `PATH`.

## 3. Wave 2 — Stop-Hook Prompt Budgeting & Option C `check:fast` Delegation

- [x] 3.1 Add `TextOptions{ErrorsOnly, DedupHints}` and `WriteTextWithOptions` in `internal/diag/diag.go` keying hint deduplication on `(RuleID, strings.TrimSpace(Hint))` and wire it into `internal/lint/hook.go`; verify via `internal/diag/diag_test.go` and `internal/lint/hook_test.go` that identical `(rule_id, hint)` hints collapse once, distinct parameterized hints under the same `rule_id` are preserved, and `--json` retains all per-diagnostic hints.
- [x] 3.2 Implement `check:fast` root-Taskfile YAML discovery and bounded subprocess execution (`internal/lint/fastgate.go`, `fastgate_unix.go`, `fastgate_other.go`) inside `internal/lint/hook.go` (zero subprocess overhead when absent, `task -t <rootTaskfile> -d <repoRoot> check:fast`, `15s` default timeout via `PLUMB_FAST_GATE_TIMEOUT`, process-group kill + fail-open on timeout/missing `task`/`internal: true`, `PLUMB_SKIP_FAST_GATE=1`, `PLUMB_SKIP_STOP_HOOK=1` + no-color child env, 64 KiB read cap + ANSI stripping + 40-line / 4 KiB head cap, combined in one pass with `plumb` errors); verify with tests in `internal/lint/hook_test.go` covering all branches including hanging child-process-group timeout cleanup.
- [x] 3.3 Add `taskfile/fast-gate-internal` and `taskfile/fast-gate-formatter` `advisory` rules to `internal/packs/taskfile/rules.go` (firing only when `check:fast` is explicitly defined), add `check:fast` (`go vet ./...`) to `plumb`'s own `Taskfile.yml`, update `README.md` and present-tense `ARCHITECTURE.md` (Code Map & invariants) to reflect shipped behavior, and verify via `internal/packs/taskfile/pack_test.go` and `task check:fast`.

## 4. Full Verification

- [x] 4.1 Run `task check` and `task build` in `plumb`, plus `./bin/plumb audit .` against `plumb` itself, and verify all checks exit `0`.

## Workflow follow-up

- Review implementation against specs (`openspec verify` / `/openspec-verify-change`) and archive `biome-pack-audit-and-fast-gate` once shipped.

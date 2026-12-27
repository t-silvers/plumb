# stop-hook-fast-gate Specification

## Purpose

Keep coding-agent Stop-hook prompts concise through per-`(rule_id, hint)` deduplication and enable optional, bounded-timeout delegation from `plumb hook stop` to a repository's public `check:fast` Taskfile target.

## Requirements

### Requirement: Stop-hook hint deduplication keyed by rule and hint text

When formatting `error` diagnostics for `plumb hook stop`, `plumb` SHALL emit each unique `(rule_id, trimmed hint)` hint at most once per Stop-hook response while preserving distinct parameterized hints sharing a `rule_id` and leaving `Diagnostic` structs and `--json` output unchanged.

#### Scenario: Repeated identical rule and hint collapses to one hint line

- **WHEN** three lines in modified files emit `mise/portable-path` with the identical remediation hint during `plumb hook stop`
- **THEN** all three diagnostic locations appear in the Stop-hook `reason`, while the identical `hint:` text appears only once.

#### Scenario: Distinct parameterized hints under the same rule ID are preserved

- **WHEN** a Taskfile emits `taskfile/included-file-global-leak` twice with different hints (one for `dotenv:` and one for `env:`) during `plumb hook stop`
- **THEN** both distinct `hint:` lines are preserved in the Stop-hook `reason`.

#### Scenario: JSON output keeps full per-diagnostic hint fields

- **WHEN** a user runs `plumb check --json` on files triggering repeated identical rules
- **THEN** every JSON diagnostic object retains its `hint` field unchanged.

### Requirement: In-process root Taskfile detection and zero-arg check:fast delegation

`plumb hook stop --harness <codex|antigravity|claude>` SHALL detect a public `check:fast` task in the repository-root Taskfile via in-process YAML parsing (without spawning `task` on non-opting repositories or turns with no in-scope changed files) and, when present and not bypassed by `PLUMB_SKIP_FAST_GATE=1`, run `task -t <rootTaskfile> -d <repoRoot> check:fast` with zero required arguments in the same pass as `plumb` checks.

#### Scenario: Repository without check:fast incurs zero task subprocess overhead

- **WHEN** `plumb hook stop` runs in a repository whose root Taskfile omits `check:fast` (or that has no Taskfile)
- **THEN** `plumb` does not spawn `task` and decides solely from `plumb` file and secret checks.

#### Scenario: Failing check:fast blocks alongside plumb findings in one retry pass

- **WHEN** a repository defines a public `check:fast` task that exits non-zero and in-scope modified files also trigger a `plumb` error
- **THEN** `plumb hook stop` runs both checks in the same pass and emits a single harness blocking decision (`block` for codex/claude, `continue` for antigravity) combining both failure sections.

#### Scenario: PLUMB_SKIP_FAST_GATE=1 skips check:fast while keeping plumb checks active

- **WHEN** `PLUMB_SKIP_FAST_GATE=1` is set during `plumb hook stop`
- **THEN** `check:fast` is not invoked while `plumb`'s own changed-file and secret checks still execute normally.

#### Scenario: Turn with no files modified since turn start skips check:fast

- **WHEN** a repository defines a failing `check:fast` task and has pre-existing dirty files predating `turnStart - 1s`, leaving zero in-scope changed files for the current turn
- **THEN** `plumb hook stop` does not spawn `task` and returns `{}`.

### Requirement: Bounded timeout, process-group cleanup, and capped output for check:fast

Fast-gate execution in `plumb hook stop` SHALL enforce a bounded timeout (default `15s`, configurable via `PLUMB_FAST_GATE_TIMEOUT`), terminate the full child process group on expiry while failing open with a `stderr` warning, set `PLUMB_SKIP_STOP_HOOK=1` and no-color env vars on the child, and cap ANSI-stripped surfaced output at 40 lines or 4 KiB (with a 64 KiB read limit).

#### Scenario: Hanging check:fast times out cleanly and fails open

- **WHEN** a repository's `check:fast` spawns a child process that exceeds `PLUMB_FAST_GATE_TIMEOUT`
- **THEN** `plumb` kills the entire child process group, writes a timeout warning to `stderr`, and does not block the Stop hook on the timeout (while still surfacing any `plumb` errors).

#### Scenario: Verbose check:fast failure output is ANSI-stripped and truncated

- **WHEN** `check:fast` fails and emits ANSI-colored output exceeding 40 lines or 4 KiB
- **THEN** the Stop-hook `reason` strips ANSI escape sequences, retains the leading 40 lines / 4 KiB, and appends a truncation note instructing the agent to run `task check:fast`.

#### Scenario: Missing task binary or internal check:fast fails open with warning

- **WHEN** a repository defines `check:fast` as `internal: true`, or `task` is unavailable on `PATH`
- **THEN** `plumb hook stop` writes a concise warning to `stderr`, skips fast-gate execution, and still completes `plumb`'s own checks cleanly.

### Requirement: Advisory taskfile hygiene for check:fast definitions

When a Taskfile explicitly defines a `check:fast` task, the `taskfile` pack SHALL emit `advisory` diagnostics if `check:fast` is marked `internal: true` (`taskfile/fast-gate-internal`) or invokes mechanical formatting commands (`taskfile/fast-gate-formatter`), without ever requiring repositories to define `check:fast`.

#### Scenario: Taskfile omitting check:fast produces no advisory

- **WHEN** `plumb taskfile .` checks a Taskfile that does not define `check:fast`
- **THEN** no `taskfile/fast-gate-*` diagnostics are emitted.

#### Scenario: Taskfile marks check:fast internal or invokes a formatter

- **WHEN** `plumb taskfile .` checks a Taskfile whose `check:fast` sets `internal: true` or runs `biome format`, `biome ci`, `ruff format`, `gofmt`, `mise fmt`, or `dprint check`
- **THEN** the `taskfile` pack emits the corresponding `advisory` diagnostic with exit code `0`.

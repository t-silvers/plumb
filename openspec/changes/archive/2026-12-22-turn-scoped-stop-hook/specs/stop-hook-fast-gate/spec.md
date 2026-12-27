# Spec Delta

## MODIFIED Requirements

### Requirement: In-process root Taskfile detection and zero-arg check:fast delegation

`plumb hook stop --harness <codex|antigravity|claude>` SHALL detect a public `check:fast` task in each in-scope repository's root Taskfile via in-process YAML parsing (without spawning `task` on non-opting repositories or repositories with no in-scope turn changes) and, when present and not bypassed by `PLUMB_SKIP_FAST_GATE=1`, run `task -t <rootTaskfile> -d <repoRoot> check:fast` at most once per unique touched `RepoRoot` with zero required arguments in the same pass as `plumb` checks.

#### Scenario: Repository without check:fast incurs zero task subprocess overhead

- **WHEN** `plumb hook stop` runs in a repository whose root Taskfile omits `check:fast` (or that has no Taskfile)
- **THEN** `plumb` does not spawn `task` and decides solely from `plumb` file and secret checks.

#### Scenario: Failing check:fast blocks alongside plumb findings in one retry pass

- **WHEN** a repository defines a public `check:fast` task that exits non-zero and in-scope modified files also trigger a `plumb` error
- **THEN** `plumb hook stop` runs both checks in the same pass and emits a single harness blocking decision (`block` for codex/claude, `continue` for antigravity) combining both failure sections.

#### Scenario: PLUMB_SKIP_FAST_GATE=1 skips check:fast while keeping plumb checks active

- **WHEN** `PLUMB_SKIP_FAST_GATE=1` is set during `plumb hook stop`
- **THEN** `check:fast` is not invoked while `plumb`'s own changed-file and secret checks still execute normally.

#### Scenario: Turn with no qualifying changed files skips check:fast

- **WHEN** a repository defines a failing `check:fast` task and has a pre-existing dirty file, but transcript scoping identifies zero qualifying files for the current turn (read-only turn or read-only shell turn)
- **THEN** `plumb hook stop` does not spawn `task` and returns `{}`.

#### Scenario: Cross-repo structured edit runs check:fast for each touched repository

- **WHEN** an agent's `cwd` is repository A (clean) and its current turn edits a file in repository B whose root Taskfile defines a public `check:fast` task
- **THEN** `plumb hook stop` invokes `check:fast` once for repository B (and not for clean repository A) in the same pass as `plumb` file checks.

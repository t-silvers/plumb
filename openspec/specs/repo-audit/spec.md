# repo-audit Specification

## Purpose

Provide a single auto-detecting full-repository audit command (`plumb audit`) that discovers and runs all applicable packs with centralized single-pass secret scanning and zero false missing-framework errors.

## Requirements

### Requirement: Repo-wide auto-detecting audit command

`plumb` SHALL provide `plumb audit [--no-secrets] [--json] [dir]` (defaulting to `.`) that runs every applicable registered pack against the target directory, preserves standard exit codes (`0` clean/advisory-only, `1` errors, `2` invalid flags or missing path/tool), and keeps `plumb check <dir>` failing closed with exit code `2`.

#### Scenario: Audit a clean polyglot repository

- **WHEN** a user runs `plumb audit .` on a clean repository containing `mise.toml` and `Taskfile.yml`
- **THEN** only the applicable packs run, stdout is empty (or `[]` with `--json`), and the command exits with code `0`.

#### Scenario: Audit fails with exit code 1 when an applicable pack reports errors

- **WHEN** a user runs `plumb audit .` on a repository containing a `mise.toml` with a hardcoded `/Users/...` path
- **THEN** the diagnostic is emitted in text or JSON format and the command exits with code `1`.

#### Scenario: Explicit directory argument to plumb check remains rejected

- **WHEN** a user runs `plumb check .`
- **THEN** `plumb` exits with code `2` and instructs the user to pass files, `--changed`, `--branch`, `plumb audit`, or `plumb <pack> <dir>`.

### Requirement: Silent skip of inapplicable frameworks and optional ast-grep avoidance

During `plumb audit`, packs without matching repository markers SHALL skip silently without emitting missing-framework errors (`dbt/missing-project`, `dlt/missing-config`, `python/missing-pyproject`, `report/not-report-project`) and SHALL NOT invoke `ast-grep` when no Python files exist in the target directory.

#### Scenario: Audit a Go or documentation repository without Python or ast-grep

- **WHEN** `plumb audit .` runs on a repository containing no `.py`, `pyproject.toml`, `dbt_project.yml`, `.dlt/config.toml`, `paper/`, or `notebooks/` files—even when `ast-grep` is absent from `PATH`
- **THEN** inapplicable packs skip silently, `ast-grep` is not invoked, and `plumb audit .` succeeds without missing-framework or missing-tool errors.

#### Scenario: Explicit pack subcommands retain strict presence assertions

- **WHEN** a user runs `plumb python .` or `plumb report .` explicitly on a directory lacking `pyproject.toml` or `paper/`/`notebooks/`
- **THEN** the explicit pack subcommand still emits its missing-project error and exits with code `1`.

### Requirement: Centralized single-pass secret scanning during audit

`plumb audit` SHALL run Betterleaks secret scanning at most once across the target directory by default (omitted when `--no-secrets` is passed), and individual packs invoked through `AuditPack` SHALL NOT run redundant secret scans.

#### Scenario: Repository with multiple packs and one secret reports each secret once

- **WHEN** a repository matching `python`, `dlt`, and `report` contains a single hardcoded API token and is checked via `plumb audit .`
- **THEN** the secret finding is emitted exactly once rather than duplicated per pack.

#### Scenario: Audit with --no-secrets skips secret scanning

- **WHEN** a user runs `plumb audit --no-secrets .` on a directory containing a test secret fixture
- **THEN** no `secrets/*` diagnostics are emitted.

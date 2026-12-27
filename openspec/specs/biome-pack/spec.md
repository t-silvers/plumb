# biome-pack Specification

## Purpose

Validate Biome configuration files (`biome.json` and `biome.jsonc`) across any repository using line/column-preserving JSONC decoding, enforcing explicit file scoping, safe ignore behavior, and contextual exclusions without duplicating checks inside domain-specific packs.

## Requirements

### Requirement: Line and column preserving JSONC decoding

The CUE validation engine SHALL decode `.jsonc` files containing `//` line comments, `/* ... */` block comments, and trailing commas while preserving exact 1-based line and column positions for emitted diagnostics.

#### Scenario: Validate a JSONC file containing comments and trailing commas

- **WHEN** the CUE engine validates a `.jsonc` file with `//` comments, multi-line `/* ... */` comments, and trailing commas that violates a schema rule on line 12
- **THEN** the file decodes without syntax error and the emitted diagnostic reports the exact line and column of the offending field in the original `.jsonc` source.

#### Scenario: Preserve string literals containing comment sequences

- **WHEN** a `.jsonc` file contains string values with `//`, `/*`, or commas inside quoted strings (such as URLs or glob patterns)
- **THEN** the decoder leaves those string contents unmodified during comment and trailing-comma stripping.

### Requirement: Repo-agnostic Biome pack and CLI dispatch

`plumb` SHALL expose a standalone `biome` pack (`plumb biome [--json] [path...]`) that validates `biome.json` and `biome.jsonc` in any repository, runs silently with exit code `0` when a target directory contains no Biome config, and replaces `report`-pack Biome validation so no duplicate Biome diagnostics are emitted.

#### Scenario: Run biome pack on a non-report repository

- **WHEN** a user runs `plumb biome .` or `plumb check biome.jsonc` in a repository without `paper/` or `notebooks/`
- **THEN** the `biome` pack validates the configuration and reports structured `biome/*` diagnostics with exit code `1` on errors or `0` when clean.

#### Scenario: Run biome pack on a directory without Biome config

- **WHEN** a user runs `plumb biome .` on a repository containing neither `biome.json` nor `biome.jsonc`
- **THEN** the command emits no findings (or `[]` with `--json`) and exits with code `0`.

#### Scenario: Report pack does not duplicate Biome validation

- **WHEN** a report repository containing `paper/` and a violating `biome.json` is checked via `plumb check --changed` or `plumb audit .`
- **THEN** each Biome violation is reported once under a `biome/*` rule ID and never duplicated under `report/biome-*`.

### Requirement: Biome VCS ignore and explicit includes enforcement

The `biome` pack SHALL reject `vcs.useIgnoreFile: true` (`biome/no-vcs-ignore`) and require an explicit `files.includes` array (`biome/includes-required`) on every validated `biome.json` and `biome.jsonc`.

#### Scenario: Biome config enables vcs.useIgnoreFile

- **WHEN** a `biome.json` or `biome.jsonc` sets `vcs.useIgnoreFile` to `true`
- **THEN** the `biome` pack emits an `error` diagnostic with rule `biome/no-vcs-ignore` and an actionable remediation hint.

#### Scenario: Biome config omits files.includes

- **WHEN** a `biome.json` or `biome.jsonc` omits `files.includes`
- **THEN** the `biome` pack emits an `error` diagnostic with rule `biome/includes-required`.

### Requirement: Allowlist-compatible contextual exclusions for broad Biome includes

When `files.includes` uses a broad or root pattern (such as `**`, `*`, `.`, or `./**`), the `biome` pack SHALL require `!!.agents` (`biome/exclude-agents`), require `!!.beads` only when a `.beads/` directory exists (`biome/exclude-beads`), and require `!!openspec` only when `openspec/` exists and is gitignored (`biome/exclude-openspec`); explicit allowlist configs without broad includes SHALL pass without exclusion boilerplate.

#### Scenario: Explicit allowlist Biome config passes without broad exclusions

- **WHEN** a `biome.json` scopes `files.includes` strictly to explicit targets (such as `["Taskfile.yml", "biome.json", ".github/**/*.yml"]`) without broad root globs
- **THEN** the `biome` pack emits no exclusion errors and exits with code `0`.

#### Scenario: Broad Biome config intentionally formatting committed openspec passes

- **WHEN** a repository uses `files.includes` containing `**` and `!!.agents` while tracking a non-gitignored `openspec/` directory without `.beads/`
- **THEN** the `biome` pack does not emit `biome/exclude-openspec` or `biome/exclude-beads` errors.

#### Scenario: Broad Biome config misses agent or gitignored openspec exclusion

- **WHEN** a repository uses `files.includes` containing `**` without `!!.agents` (or has a gitignored `openspec/` without `!!openspec`, or has `.beads/` without `!!.beads`)
- **THEN** the `biome` pack emits the corresponding `error` diagnostic (`biome/exclude-agents`, `biome/exclude-openspec`, or `biome/exclude-beads`).

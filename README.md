# plumb

Fast CLI for project-level invariants — configs, Python AST rules, secrets, and local runtime state.

Embeds CUE and Betterleaks, batches `ast-grep` per ruleset, and wraps native checks (`git`, `duckdb`). Outputs `path:line:col: error|advisory [rule-id]: message` + `hint:` (or JSON via `--json`).

## Install

Recommended (via [`mise`](https://mise.jdx.dev), a dev tool version manager):

```sh
mise use -g go:github.com/t-silvers/plumb/cmd/plumb
plumb doctor
plumb version
```

Or install from a local checkout with `task install` (builds `bin/plumb` and symlinks `~/.local/bin/plumb`, warning if another `plumb` install is on `PATH`). Run `task uninstall` to remove the symlink when switching back to `mise`.

- **Built in:** `cue`, `betterleaks`
- **External (only when a pack needs them):** `ast-grep` (`dlt`, `python`, `report`), `git` (`--changed`/`--branch`/gitignore checks), `duckdb` (`--duckdb`)

## Usage

Pass flags before paths. Run `plumb --help` for the pack list.

```sh
# Specific files, uncommitted changes, or branch diff
plumb check pipeline.py mise.toml
plumb check --changed --secrets
plumb check --branch main
plumb check --json --changed                     # JSON array ([] when clean)

# Full repo / monorepo pack runs (all accept --json)
plumb mise .
plumb openspec .
plumb dbt .
plumb dlt .                                      # also checks $DLT_DATA_DIR/pipelines if set
plumb dlt --pipelines-dir ./data/pipelines --duckdb ./data/dev.duckdb .
plumb python .
plumb report .
plumb taskfile .

plumb doctor [pack...]
```

### Exit codes

| Code | Meaning |
| :--- | :--- |
| `0` | Clean (or `advisory` findings only) |
| `1` | One or more `error` findings |
| `2` | Bad flags, missing required tool, or unreadable path |

## Agent Stop Hook

Coding agents support hooks triggered by stages of the reply lifecycle. The **Stop** hook runs right before the agent finishes a reply; `plumb hook stop --harness <codex|antigravity|claude>` plugs into it, checks modified/untracked files (`plumb check --changed --secrets`), and prints the JSON decision that agent expects (`{}` to finish, or `{"decision": "block"|"continue", "reason": "..."}` to send `error` findings back for fixing).

- Only `error` findings block or appear in the prompt (`advisory` never blocks or leaks).
- Exits cleanly (`{}`) outside Git repos and stops after one retry (no loops).
- Set `PLUMB_SKIP_STOP_HOOK=1` to bypass in automated/orchestrator runs (e.g., `codex exec`).

Harness commands:

- **Codex (`~/.codex/hooks.json`):** `plumb hook stop --harness codex`
- **Antigravity (`~/.gemini/config/hooks.json`):** `plumb hook stop --harness antigravity`
- **Claude Code (`~/.claude/settings.json`):** `plumb hook stop --harness claude`

## Policy & Escapes

Zero-config by design: policy stays in each repo's native configs (`pyproject.toml`, `mise.toml`), and diagnostics carry remediation hints.

- **Diff-scoped `pyproject.toml`:** In `hook stop`, `check --changed`, and `check --branch`, untouched `[tool.ruff]` and `[tool.ty]` sections downgrade to `advisory` — so `version` bumps and `uv add` don't fail on unrelated lint config. New `pyproject.toml` files, explicit file args, and `plumb python .` enforce full `error`.
- **Taskfile tiers:**
  - `error` (blocking): `builtin-var-collision`, `mvdan-negated-pipeline`, `wildcard-shadowing`, `included-file-global-leak` (`dotenv`/`env`), and `redundant-devnull-in-check`.
  - `advisory` (style & ergonomics): `unnecessary-single-quotes`, `spaced-go-template`, `field-order`, `defensive-pipefail`, `public-metadata`, and included top-level `vars:`.
- **Python Ruff tiers:**
  - `error` (blocking): `extend-select` (no bare `select`), `E402`, `B905`, `PERF401`, and `[tool.ty.src]` `.agents` exclusion.
  - `advisory` (recommended): `C901`, `PLR0912`, `PLR0913`, `PLR0915`. Adopt incrementally on existing repos via `[tool.ruff.lint.per-file-ignores]` ratchets and exclude `tests/**`.
- **Secrets (`betterleaks`):** `generic-api-key` exempts common non-secret modeling keys (e.g., `citation_key`, `sort_key`, `partition_key`, `surrogate_key`). Annotate one-off fixtures inline with `# betterleaks:allow`.

## Packs

Rule definitions live in `internal/packs/<pack>/` (source of truth; see `plumb --help`).

| Pack | Scope | Engines |
| :--- | :--- | :--- |
| `dbt` | `profiles.yml` portability & DuckLake `:memory:` persistence, secrets, `.gitignore` hygiene | CUE, Betterleaks, `git check-ignore` |
| `dlt` | `.dlt/config.toml`, `mise.dev.toml` refresh, `dlt` AST footguns, secrets, local pipeline state & DuckDB `dev_mode` GC | CUE, `ast-grep`, Betterleaks, `duckdb` |
| `mise` | Committed `mise*.toml` portability/backends/env and `.gitignore` coverage for `mise.local.toml` / `mise.*.local.toml` | CUE, `git check-ignore` |
| `openspec` | `openspec/config.yaml` and `Taskfile.yml` strict-validation wiring (skips gitignored `openspec/`) | CUE, `git check-ignore` |
| `python` | `pyproject.toml` Ruff/`ty` hygiene, Habit Hooks & `jscpd` scoping, Python AST bug rules | Go/CUE, `ast-grep`, Betterleaks |
| `report` | Quarto/TinyTeX toolchains, `Taskfile.yml`/`biome.json` wiring, Marimo single-import hygiene, freeze-lock guards | CUE, `ast-grep`, Betterleaks |
| `taskfile` | `Taskfile.yml`, `Taskfile.*.yml`, and `taskfiles/**/*.yml` built-in var collisions, `mvdan/sh` negated pipelines, wildcard shadowing, included-file leaks, redundant `/dev/null`, and style | YAML (`yaml/v3`), `mvdan/sh` |

## Development

```sh
task check            # mise fmt, gofmt, go vet, ast-grep test, gotestsum
task build
```

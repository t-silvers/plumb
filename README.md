# plumb

> Personal, opinionated CLI built around my own stack. Rules are hardcoded and may change without notice; feel free to fork or borrow ideas.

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

Run `plumb --help` for the grouped command and pack list, or `plumb <command> --help` for subcommand flags.

```sh
# Full-repo auto-detecting audit (all applicable packs + single-pass secrets)
plumb audit .
plumb audit --json .
plumb audit --no-secrets .

# Specific files, uncommitted changes, or branch diff
plumb check pipeline.py mise.toml
plumb check --changed --secrets
plumb check --branch main
plumb check --json --changed                     # JSON array ([] when clean)

# Full repo / monorepo pack runs (all accept --json)
plumb biome .
plumb mise .
plumb openspec .
plumb dbt .
plumb dlt .                                      # also checks $DLT_DATA_DIR/pipelines if set
plumb dlt --pipelines-dir ./data/pipelines --duckdb ./data/dev.duckdb .
plumb python .
plumb report .
plumb taskfile .

plumb doctor [pack...]
plumb version
```

### Shell completions & Usage spec

`plumb` exports a [Usage](https://usage.jdx.dev) KDL specification via `plumb --usage-spec` for completions, Markdown docs, and manpages (Cobra's built-in `plumb completion <bash|zsh|fish|powershell>` is also available):

```sh
usage generate completion zsh plumb --usage-cmd 'plumb --usage-spec'
```

### Exit codes

| Code | Meaning                                              |
| :--- | :--------------------------------------------------- |
| `0`  | Clean (or `advisory` findings only)                  |
| `1`  | One or more `error` findings                         |
| `2`  | Bad flags, missing required tool, or unreadable path |

## Where plumb Fits

`plumb` checks what formatters, language linters, and tests miss: repo configs (`mise.toml`, `Taskfile.yml`, `pyproject.toml`, `biome.json`), secrets, a handful of framework bugs (`dlt`, `dbt`, Marimo), and local state like DuckDB dev tables. It only reads files and reports findings; it never formats code or runs your tests.

```text
  Edit / Save ──▶ Formatters (gofmt, biome, ruff format, mise fmt)
                       │  reformat files
                       ▼
  Fast Loop   ──▶ plumb (changed files + secrets) ──▶ optional check:fast
  (Agent Stop,         │  configs & framework rules      (go vet, ruff, ty)
   local diff)         ▼
  PR / CI     ──▶ Full checks (plumb audit / --branch, linters, tests)
```

### Alongside other tools

- **Formatters** (`gofmt`, `biome`, `ruff format`, `mise fmt`) rewrite files. `plumb` never edits files; it only checks configs (such as `biome` includes and ignores).
- **Linters & type checkers** (`ruff`, `ty`, `biome lint`, `go vet`) check your code. `plumb` checks their repo config and adds narrow rules they do not cover (`Taskfile.yml`, `mise.toml`, `dlt`, `dbt`).
- **Task runners & CI** (`task`, GitHub Actions) run builds and tests. Call `plumb` from them like any other check; it has no daemon or watch mode.

### When to run it

- **While working / on agent turns:** `plumb hook stop` or `plumb check --changed --secrets` checks dirty files and catches secrets quickly.
- **On a branch / PR:** `plumb check --branch main` checks everything changed on the branch (untouched `[tool.ruff]`/`[tool.ty]` sections in `pyproject.toml` downgrade to `advisory` so unrelated edits don't fail).
- **Across a whole repo / in CI:** `plumb audit .` runs every matching pack and scans for secrets once. Run `plumb <pack> .` directly when you want missing configs to fail or want local state checks (like `plumb dlt --duckdb`).

#### Agent Stop Hook

Coding agents can run a **Stop** hook right before finishing a reply. `plumb hook stop --harness <codex|antigravity|claude>` runs `plumb check --changed --secrets` and prints the JSON the harness expects (`{}` to finish, or `{"decision": "block"|"continue", "reason": "..."}` to send errors back for a fix).

- Only `error` findings block or appear in the prompt (`advisory` never does). Repeated `(rule_id, hint)` hints are printed once.
- When the harness supplies `transcriptPath` / `transcript_path`, `plumb` reads the latest user-turn start timestamp and scopes checks (and `check:fast`) to dirty files in `cwd` with `mtime >= turnStart - 1s` so read-only turns and pre-existing dirty edits don't block; missing or unparseable transcripts fall back to all changed files. Enforcing workspace write boundaries (blocking stray edits outside `cwd`) is intentionally left to harness `PreToolUse` hooks.
- Exits cleanly (`{}`) outside Git repos and stops after one retry so agents don't loop.
- If the repo root `Taskfile.yml` defines a public `check:fast` task (e.g., `go vet ./...` or `ruff check`), `plumb hook stop` runs `task -t <rootTaskfile> -d <repoRoot> check:fast` in the same pass. It times out after `15s` (`PLUMB_FAST_GATE_TIMEOUT`), fails open if `task` is missing or times out, and strips ANSI / caps output at 40 lines or 4 KiB.
- Set `PLUMB_SKIP_STOP_HOOK=1` to skip the hook in scripts or orchestrators (e.g., `codex exec`), or `PLUMB_SKIP_FAST_GATE=1` to skip just `check:fast`.

Harness commands:

- **Codex (`~/.codex/hooks.json`):** `plumb hook stop --harness codex`
- **Antigravity (`~/.gemini/config/hooks.json`):** `plumb hook stop --harness antigravity`
- **Claude Code (`~/.claude/settings.json`):** `plumb hook stop --harness claude`

## Policy & Escapes

Zero-config by design: policy stays in each repo's native configs (`pyproject.toml`, `mise.toml`), and diagnostics carry remediation hints.

- **Diff-scoped `pyproject.toml`:** In `hook stop`, `check --changed`, and `check --branch`, untouched `[tool.ruff]` and `[tool.ty]` sections downgrade to `advisory` — so `version` bumps and `uv add` don't fail on unrelated lint config. New `pyproject.toml` files, explicit file args, and `plumb python .` enforce full `error`.
- **Taskfile tiers:**
  - `error` (blocking): `builtin-var-collision`, `mvdan-negated-pipeline`, `wildcard-shadowing`, `included-file-global-leak` (`dotenv`/`env`), and `redundant-devnull-in-check`.
  - `advisory` (style & ergonomics): `unnecessary-single-quotes`, `spaced-go-template`, `field-order`, `defensive-pipefail`, `public-metadata`, included top-level `vars:`, and `fast-gate-internal` / `fast-gate-formatter` when `check:fast` is defined.
- **Python Ruff tiers:**
  - `error` (blocking): `extend-select` (no bare `select`), `E402`, `B905`, `PERF401`, and `[tool.ty.src]` `.agents` exclusion.
  - `advisory` (recommended): `C901`, `PLR0912`, `PLR0913`, `PLR0915`. Adopt incrementally on existing repos via `[tool.ruff.lint.per-file-ignores]` ratchets and exclude `tests/**`.
- **Secrets (`betterleaks`):** `generic-api-key` exempts common non-secret modeling keys (e.g., `citation_key`, `sort_key`, `partition_key`, `surrogate_key`). Annotate one-off fixtures inline with `# betterleaks:allow`.

## Packs

Rule definitions live in `internal/packs/<pack>/` (source of truth; see `plumb --help`).

| Pack       | Scope                                                                                                                                                                                       | Engines                                |
| :--------- | :------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ | :------------------------------------- |
| `biome`    | `biome.json` / `biome.jsonc` `vcs.useIgnoreFile: false`, explicit `files.includes`, and broad-glob exclusions (`.agents`, contextual `.beads` / gitignored `openspec/`)                     | Go/CUE (JSONC), `git check-ignore`     |
| `dbt`      | `profiles.yml` portability & DuckLake `:memory:` persistence, secrets, `.gitignore` hygiene                                                                                                 | CUE, Betterleaks, `git check-ignore`   |
| `dlt`      | `.dlt/config.toml`, `mise.dev.toml` refresh, `dlt` AST footguns, secrets, local pipeline state & DuckDB `dev_mode` GC                                                                       | CUE, `ast-grep`, Betterleaks, `duckdb` |
| `mise`     | Committed `mise*.toml` portability/backends/env and `.gitignore` coverage for `mise.local.toml` / `mise.*.local.toml`                                                                       | CUE, `git check-ignore`                |
| `openspec` | `openspec/config.yaml` and `Taskfile.yml` strict-validation wiring (skips gitignored `openspec/`)                                                                                           | CUE, `git check-ignore`                |
| `python`   | `pyproject.toml` Ruff/`ty` hygiene, Habit Hooks & `jscpd` scoping, Python AST bug rules                                                                                                     | Go/CUE, `ast-grep`, Betterleaks        |
| `report`   | Quarto/TinyTeX toolchains, `Taskfile.yml` wiring, Marimo single-import hygiene, freeze-lock guards                                                                                          | CUE, `ast-grep`, Betterleaks           |
| `taskfile` | `Taskfile.yml`, `Taskfile.*.yml`, and `taskfiles/**/*.yml` built-in var collisions, `mvdan/sh` negated pipelines, wildcard shadowing, included-file leaks, redundant `/dev/null`, and style | YAML (`yaml/v3`), `mvdan/sh`           |

## Development

See [ARCHITECTURE.md](ARCHITECTURE.md) for the codebase map and design invariants.

```sh
go vet ./...
task test             # ast-grep rule tests + Go test suite
task build
```

package mise_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/t-silvers/plumb/internal/diag"
	"github.com/t-silvers/plumb/internal/lint"
	"github.com/t-silvers/plumb/internal/packs/mise"
)

func writeFile(t *testing.T, path, content string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func assertRulesAndHints(t *testing.T, r *diag.Reporter) {
	t.Helper()
	if len(r.Diagnostics()) == 0 {
		t.Fatal("expected at least one diagnostic")
	}
	for _, d := range r.Diagnostics() {
		if d.RuleID == "" {
			t.Errorf("diagnostic missing RuleID: %+v", d)
		}
		if d.Hint == "" {
			t.Errorf("diagnostic missing Hint: %+v", d)
		}
		if d.Path == "" {
			t.Errorf("diagnostic missing Path: %+v", d)
		}
	}
}

func hasRule(r *diag.Reporter, ruleID string) bool {
	for _, d := range r.Diagnostics() {
		if d.RuleID == ruleID {
			return true
		}
	}
	return false
}

func TestMiseHostPathsAndLocalIgnore(t *testing.T) {
	tmp := t.TempDir()
	writeFile(t, filepath.Join(tmp, "mise.toml"), "[env]\n_ = { python = { venv = { path = \".venv\" } } }\nDEV_MODE = 0\nDATA = \"/Volumes/ExternalDisk/x\"\n")
	local := writeFile(t, filepath.Join(tmp, "mise.local.toml"), "[vars]\ndata_dir = \"/Volumes/ExternalDisk/ok\"\n")

	pack := mise.Pack
	r := diag.NewReporter()
	err := pack.CheckFiles([]string{local}, lint.DiffContext{}, r)
	if err != nil || r.HasErrors() || len(r.Diagnostics()) > 0 {
		t.Fatalf("mise.local.toml should be ignored: hasErr=%v err=%v out=%q", r.HasErrors(), err, r.String())
	}

	r = diag.NewReporter()
	err = pack.RunTargets([]string{tmp}, lint.DirOptions{}, r)
	if err != nil || !r.HasErrors() || !strings.Contains(r.String(), "/Volumes/ExternalDisk/x") || !hasRule(r, "mise/portable-path") {
		t.Fatalf("expected host path finding: hasErr=%v err=%v out=%q", r.HasErrors(), err, r.String())
	}
	assertRulesAndHints(t, r)

	// Single-file `plumb mise mise.local.toml` skips local override consistently with CheckFile.
	r = diag.NewReporter()
	if err := pack.RunTargets([]string{local}, lint.DirOptions{}, r); err != nil || r.HasErrors() || len(r.Diagnostics()) > 0 {
		t.Fatalf("single-file mise.local.toml should be skipped: hasErr=%v err=%v out=%q", r.HasErrors(), err, r.String())
	}

	// Vendored apm_modules/ directories are skipped by directory walks.
	cleanRepo := t.TempDir()
	writeFile(t, filepath.Join(cleanRepo, "mise.toml"), "[vars]\ndata_dir = \"{{ config_root }}/data\"\n")
	writeFile(t, filepath.Join(cleanRepo, "apm_modules", "third-party", "mise.toml"), "[env]\nBAD = \"/Users/upstream/x\"\n")
	r = diag.NewReporter()
	if err := pack.RunTargets([]string{cleanRepo}, lint.DirOptions{}, r); err != nil || r.HasErrors() {
		t.Fatalf("apm_modules/ should be skipped during mise walk: hasErr=%v err=%v out=%q", r.HasErrors(), err, r.String())
	}
}

func TestMiseExpandedRulesAndMultiConstraintCollision(t *testing.T) {
	tmp := t.TempDir()
	// Clean root config with ambient {{ env.HOME }} and pinned Go + GOTOOLCHAIN=local.
	writeFile(t, filepath.Join(tmp, "mise.toml"), `
[tools]
go = "1.27"
"pypi:black" = "latest"

[settings.python]
uv_venv_auto = "source"

[vars]
data_dir = "{{ config_root }}/data"

[env]
CACHE = "{{ env.HOME }}/.cache/demo"
PYTHONPATH = "{{ env.PYTHONPATH }}:src"
DATA_DIR = "{{ vars.data_dir }}"
GOTOOLCHAIN = "local"
`)

	pack := mise.Pack
	r := diag.NewReporter()
	err := pack.RunTargets([]string{tmp}, lint.DirOptions{}, r)
	if err != nil || r.HasErrors() {
		t.Fatalf("expected clean root mise.toml: hasErr=%v err=%v out=%q", r.HasErrors(), err, r.String())
	}

	// Nested subpackage violating deprecated backends, bool uv_venv_auto, sibling env ref, and missing GOTOOLCHAIN.
	writeFile(t, filepath.Join(tmp, "sub", "mise.toml"), `
[tools]
go = "1.27"
"pipx:black" = "latest"
"ubi:owner/tool" = "latest"

[settings.pipx]
uvx = true

[settings.python]
uv_venv_auto = true

[env]
DATA_DIR = "{{ config_root }}/data"
DLT_DATA_DIR = "{{ env.DATA_DIR }}"
`)

	r = diag.NewReporter()
	err = pack.RunTargets([]string{tmp}, lint.DirOptions{}, r)
	if err != nil || !r.HasErrors() {
		t.Fatalf("expected nested mise.toml findings: hasErr=%v err=%v out=%q", r.HasErrors(), err, r.String())
	}
	assertRulesAndHints(t, r)
	for _, want := range []string{"pipx:black", "ubi:owner/tool", "settings.pipx", "uv_venv_auto", "DLT_DATA_DIR", "GOTOOLCHAIN"} {
		if !strings.Contains(r.String(), want) {
			t.Errorf("missing %q in CUE output:\n%s", want, r.String())
		}
	}
	for _, wantRule := range []string{
		"mise/deprecated-backend",
		"mise/deprecated-settings-pipx",
		"mise/uv-venv-auto-string",
		"mise/sibling-env-ref",
		"mise/go-gotoolchain-local",
	} {
		if !hasRule(r, wantRule) {
			t.Errorf("missing rule %q in CUE output:\n%s", wantRule, r.String())
		}
	}

	// Multi-constraint collision on a single env.<k> key must emit DISTINCT rules and hints
	// for both #PortablePath and sibling {{ env.<ref> }}.
	collision := writeFile(t, filepath.Join(t.TempDir(), "mise.toml"), `
[env]
BASE = "{{ config_root }}"
COMBO = "/Users/alice/{{ env.BASE }}"
`)
	r = diag.NewReporter()
	if err := pack.CheckFiles([]string{collision}, lint.DiffContext{}, r); err != nil || !r.HasErrors() {
		t.Fatalf("expected multi-constraint collision findings: hasErr=%v err=%v out=%q", r.HasErrors(), err, r.String())
	}
	assertRulesAndHints(t, r)
	if !hasRule(r, "mise/portable-path") || !hasRule(r, "mise/sibling-env-ref") {
		t.Fatalf("expected both mise/portable-path and mise/sibling-env-ref on same key:\n%s", r.String())
	}

	// Table-only CUE error still prints the failing file path, rule ID, and hint.
	pipxOnly := writeFile(t, filepath.Join(t.TempDir(), "mise.toml"), "[settings.pipx]\nuvx = true\n")
	r = diag.NewReporter()
	err = pack.CheckFiles([]string{pipxOnly}, lint.DiffContext{}, r)
	if err != nil || !r.HasErrors() || !strings.Contains(r.String(), pipxOnly) || !hasRule(r, "mise/deprecated-settings-pipx") {
		t.Fatalf("expected failing file path %q and rule in CUE output: hasErr=%v err=%v out=%q", pipxOnly, r.HasErrors(), err, r.String())
	}
	assertRulesAndHints(t, r)

	// Disjunction field uv_venv_auto = true emits strictly ONE mise/uv-venv-auto-string diagnostic with Line > 0
	// and zero generic mise/config-schema header fallbacks.
	uvBool := writeFile(t, filepath.Join(t.TempDir(), "mise.toml"), "[settings.python]\nuv_venv_auto = true\n")
	r = diag.NewReporter()
	err = pack.CheckFiles([]string{uvBool}, lint.DiffContext{}, r)
	if err != nil || len(r.Diagnostics()) != 1 || r.Diagnostics()[0].RuleID != "mise/uv-venv-auto-string" || r.Diagnostics()[0].Line != 2 {
		t.Fatalf("expected single line-2 mise/uv-venv-auto-string diagnostic, got err=%v diags=%+v", err, r.Diagnostics())
	}
	assertRulesAndHints(t, r)
}

func TestMiseLocalGitignoreGuard(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	initGit := func(dir string) {
		t.Helper()
		if out, err := exec.Command("git", "-C", dir, "init", "-q").CombinedOutput(); err != nil {
			t.Fatalf("git init: %v (%s)", err, out)
		}
	}

	missing := t.TempDir()
	initGit(missing)
	writeFile(t, filepath.Join(missing, "mise.toml"), "[vars]\ndata_dir = \"{{ config_root }}/data\"\n")
	writeFile(t, filepath.Join(missing, ".gitignore"), ".venv/\n")

	pack := mise.Pack
	r := diag.NewReporter()
	err := pack.RunTargets([]string{missing}, lint.DirOptions{}, r)
	if err != nil || !r.HasErrors() || !hasRule(r, "mise/local-gitignore") {
		t.Fatalf("expected missing local ignore finding: hasErr=%v err=%v out=%q", r.HasErrors(), err, r.String())
	}
	assertRulesAndHints(t, r)
	for _, want := range []string{"mise.local.toml", "mise.dev.local.toml", "mise.prod.local.toml", "mise.inspect.local.toml"} {
		if !strings.Contains(r.String(), want) {
			t.Errorf("expected %q in missing ignore output:\n%s", want, r.String())
		}
	}

	// Partial .gitignore covering only local/dev must still catch unignored prod and inspect local overlays.
	partial := t.TempDir()
	initGit(partial)
	writeFile(t, filepath.Join(partial, "mise.toml"), "[vars]\ndata_dir = \"{{ config_root }}/data\"\n")
	writeFile(t, filepath.Join(partial, ".gitignore"), "mise.local.toml\nmise.dev.local.toml\n")
	r = diag.NewReporter()
	err = pack.RunTargets([]string{partial}, lint.DirOptions{}, r)
	if err != nil || !r.HasErrors() || !hasRule(r, "mise/local-gitignore") {
		t.Fatalf("expected missing prod/inspect local ignore finding: hasErr=%v err=%v out=%q", r.HasErrors(), err, r.String())
	}
	for _, want := range []string{"mise.prod.local.toml", "mise.inspect.local.toml"} {
		if !strings.Contains(r.String(), want) {
			t.Errorf("expected %q in partial ignore output:\n%s", want, r.String())
		}
	}

	ok := t.TempDir()
	initGit(ok)
	writeFile(t, filepath.Join(ok, "mise.toml"), "[vars]\ndata_dir = \"{{ config_root }}/data\"\n")
	writeFile(t, filepath.Join(ok, ".gitignore"), ".venv/\nmise.local.toml\nmise.*.local.toml\n")
	r = diag.NewReporter()
	err = pack.RunTargets([]string{ok}, lint.DirOptions{}, r)
	if err != nil || r.HasErrors() || len(r.Diagnostics()) > 0 {
		t.Fatalf("expected clean .gitignore: hasErr=%v err=%v out=%q", r.HasErrors(), err, r.String())
	}

	// Anchored root rules must still catch unignored subpkg/mise.local.toml.
	anchored := t.TempDir()
	initGit(anchored)
	writeFile(t, filepath.Join(anchored, "mise.toml"), "[vars]\ndata_dir = \"{{ config_root }}/data\"\n")
	writeFile(t, filepath.Join(anchored, "subpkg", "mise.toml"), "[vars]\ndata_dir = \"{{ config_root }}/data\"\n")
	writeFile(t, filepath.Join(anchored, ".gitignore"), "/mise.local.toml\n/mise.*.local.toml\n")
	r = diag.NewReporter()
	err = pack.RunTargets([]string{anchored}, lint.DirOptions{}, r)
	if err != nil || !r.HasErrors() || !strings.Contains(r.String(), "subpkg") {
		t.Fatalf("expected subpkg missing ignore finding under anchored root rules: hasErr=%v err=%v out=%q", r.HasErrors(), err, r.String())
	}

	// Subpackage-local .gitignore satisfies subpkg/mise.toml when root has no mise.toml.
	subOnly := t.TempDir()
	initGit(subOnly)
	writeFile(t, filepath.Join(subOnly, "subpkg", "mise.toml"), "[vars]\ndata_dir = \"{{ config_root }}/data\"\n")
	writeFile(t, filepath.Join(subOnly, "subpkg", ".gitignore"), "mise.local.toml\nmise.*.local.toml\n")
	r = diag.NewReporter()
	err = pack.RunTargets([]string{subOnly}, lint.DirOptions{}, r)
	if err != nil || r.HasErrors() || len(r.Diagnostics()) > 0 {
		t.Fatalf("subpkg-local .gitignore should satisfy subpkg/mise.toml: hasErr=%v err=%v out=%q", r.HasErrors(), err, r.String())
	}
}

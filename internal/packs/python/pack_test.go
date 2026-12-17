package python_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/t-silvers/plumb/internal/diag"
	"github.com/t-silvers/plumb/internal/lint"
	"github.com/t-silvers/plumb/internal/packs/python"
)

const fullRuffHeader = `[tool.ruff.lint]
extend-select = ["E402", "B905", "PERF401", "C901", "PLR0912", "PLR0913", "PLR0915"]
`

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

func checkSingle(t *testing.T, relPath, content string) *diag.Reporter {
	t.Helper()
	p := writeFile(t, filepath.Join(t.TempDir(), relPath), content)
	r := diag.NewReporter()
	if err := python.Pack.CheckFiles([]string{p}, lint.DiffContext{}, r); err != nil {
		t.Fatalf("CheckFile(%s): %v", relPath, err)
	}
	for _, d := range r.Diagnostics() {
		if d.RuleID == "" || d.Hint == "" || d.Path == "" {
			t.Errorf("incomplete diagnostic: %+v", d)
		}
	}
	return r
}

func ruleIDs(r *diag.Reporter, sev diag.Severity) []string {
	var out []string
	for _, d := range r.Diagnostics() {
		if sev == "" || d.Severity == sev {
			out = append(out, d.RuleID)
		}
	}
	slices.Sort(out)
	return out
}

func assertRules(t *testing.T, r *diag.Reporter, wantErr, wantAdv []string) {
	t.Helper()
	slices.Sort(wantErr)
	slices.Sort(wantAdv)
	if got := ruleIDs(r, diag.SeverityError); !slices.Equal(got, wantErr) {
		t.Errorf("errors:\n got:  %v\n want: %v\nfull:\n%s", got, wantErr, r.String())
	}
	if got := ruleIDs(r, diag.SeverityAdvisory); !slices.Equal(got, wantAdv) {
		t.Errorf("advisories:\n got:  %v\n want: %v\nfull:\n%s", got, wantAdv, r.String())
	}
}

func TestPythonPyprojectRules(t *testing.T) {
	allComplexity := []string{
		"python/ruff-require-c901",
		"python/ruff-require-plr0912",
		"python/ruff-require-plr0913",
		"python/ruff-require-plr0915",
	}

	cases := []struct {
		name     string
		toml     string
		wantErr  []string
		wantAdv  []string
		wantLine bool // verify field-anchored line numbers (> 0)
	}{
		{
			name: "full-baseline-with-ratchet-clean",
			toml: fullRuffHeader + `
[tool.ruff.lint.per-file-ignores]
"src/legacy.py" = ["C901", "PLR0912"]
"tests/**" = ["PLR0913"]

[tool.ty.src]
exclude = [".agents", "openspec"]
`,
		},
		{
			name: "broad-ruff-prefixes-satisfy-baseline",
			toml: "[tool.ruff.lint]\nextend-select = [\"E\", \"B\", \"PERF\", \"C90\", \"PLR\"]\n",
		},
		{
			name: "all-prefix-satisfies-baseline",
			toml: "[tool.ruff.lint]\nextend-select = [\"ALL\"]\n",
		},
		{
			name:    "missing-tool-table",
			toml:    "[project]\nname = \"demo\"\n",
			wantErr: []string{"python/ruff-config-required"},
		},
		{
			name:    "empty-ruff-lint",
			toml:    "[tool.ruff.lint]\n",
			wantErr: []string{"python/ruff-extend-select-required"},
		},
		{
			name:     "multi-header-ruff-lint-missing-extend-select-keeps-line",
			toml:     "[tool.ruff.lint]\n[tool.ruff.lint.per-file-ignores]\n\"tests/**\" = [\"S101\"]\n",
			wantErr:  []string{"python/ruff-extend-select-required"},
			wantLine: true,
		},
		{
			name:     "non-list-extend-select",
			toml:     "[tool.ruff.lint]\nextend-select = \"E402\"\n",
			wantErr:  []string{"python/ruff-extend-select-required"},
			wantLine: true,
		},
		{
			name:     "core-only-emits-complexity-advisories-only",
			toml:     "[tool.ruff.lint]\nextend-select = [\"E402\", \"B905\", \"PERF401\"]\n",
			wantAdv:  allComplexity,
			wantLine: true,
		},
		{
			name:     "bare-select-single-pass",
			toml:     "[tool.ruff.lint]\nselect = [\"E\", \"F\"]\n",
			wantErr:  []string{"python/ruff-no-bare-select", "python/ruff-require-b905", "python/ruff-require-perf401"},
			wantAdv:  allComplexity,
			wantLine: true,
		},
		{
			name:     "both-select-and-extend-select-evaluates-extend-select",
			toml:     "[tool.ruff.lint]\nselect = [\"E\", \"F\", \"B\", \"PERF\"]\nextend-select = [\"E402\"]\n",
			wantErr:  []string{"python/ruff-no-bare-select", "python/ruff-require-b905", "python/ruff-require-perf401"},
			wantAdv:  allComplexity,
			wantLine: true,
		},
		{
			name:    "missing-ty-src-table",
			toml:    fullRuffHeader + "\n[tool.ty]\n",
			wantErr: []string{"python/ty-exclude-agents"},
		},
		{
			name:     "non-list-ty-include",
			toml:     fullRuffHeader + "\n[tool.ty.src]\ninclude = \"src\"\n",
			wantErr:  []string{"python/ty-exclude-agents"},
			wantLine: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := checkSingle(t, "pyproject.toml", tc.toml)
			assertRules(t, r, tc.wantErr, tc.wantAdv)
			if tc.wantLine {
				for _, d := range r.Diagnostics() {
					if d.Line <= 0 {
						t.Errorf("expected line > 0 on %+v", d)
					}
				}
			}
			if tc.name == "core-only-emits-complexity-advisories-only" {
				for _, d := range r.Diagnostics() {
					if !strings.Contains(d.Hint, "per-file-ignores") {
						t.Errorf("complexity hint missing per-file-ignores ratchet: %+v", d)
					}
				}
			}
		})
	}
}

func TestPythonTySrcRules(t *testing.T) {
	cases := []struct {
		body     string
		wantPass bool
	}{
		{`include = ["src", "tests"]`, true},
		{`exclude = [".agents"]`, true},
		{"include = [\".\"]\nexclude = [\".agents\"]", true},
		{`include = ["."]`, false},
		{`include = ["**/*.py"]`, false},
		{`include = ["src", ".agents"]`, false},
		{`exclude = ["openspec"]`, false},
	}
	for _, tc := range cases {
		r := checkSingle(t, "pyproject.toml", fullRuffHeader+"\n[tool.ty.src]\n"+tc.body+"\n")
		if tc.wantPass {
			assertRules(t, r, nil, nil)
		} else {
			assertRules(t, r, []string{"python/ty-exclude-agents"}, nil)
		}
	}
}

func TestPythonWorkspaceAndPureDBT(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	pack := python.Pack

	// Clean uv workspace: root configures Ruff + ty; member inherits cleanly.
	tmp := t.TempDir()
	if err := exec.Command("git", "init", "-q", tmp).Run(); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(tmp, "pyproject.toml"), fullRuffHeader+"\n[tool.ty.src]\nexclude = [\".agents\"]\n[tool.uv.workspace]\nmembers = [\"el\"]\n")
	member := writeFile(t, filepath.Join(tmp, "el", "pyproject.toml"), "[project]\nname = \"demo-el\"\n")
	writeFile(t, filepath.Join(tmp, ".habit-hooks", "config.toml"), "files = [\"**/*.py\", \"!**/tests/**\"]\n")
	writeFile(t, filepath.Join(tmp, ".jscpd.json"), `{"path": ["el"], "ignore": ["**/tests/**"]}`)
	writeFile(t, filepath.Join(tmp, "el", "clean.py"), "x = isinstance(1, int) and not isinstance(1, bool)\n")

	r := diag.NewReporter()
	if err := pack.RunTargets([]string{tmp}, lint.DirOptions{}, r); err != nil || r.HasErrors() {
		t.Fatalf("clean workspace failed: err=%v out=%q", err, r.String())
	}

	// Workspace member with bare select fails.
	writeFile(t, member, "[tool.ruff.lint]\nselect = [\"E\"]\n")
	r = diag.NewReporter()
	if err := pack.CheckFiles([]string{member}, lint.DiffContext{}, r); err != nil {
		t.Fatal(err)
	}
	assertRules(t, r, []string{"python/ruff-no-bare-select"}, nil)

	// Pure-dbt repo (dbt_project.yml + no [tool.ruff]) skips Ruff; declaring [tool.ruff] enforces it.
	dbtDir := t.TempDir()
	writeFile(t, filepath.Join(dbtDir, "dbt_project.yml"), "name: wh\n")
	dbtPy := writeFile(t, filepath.Join(dbtDir, "pyproject.toml"), "[project]\nname = \"wh\"\n[tool.uv]\npackage = false\n")
	r = diag.NewReporter()
	if err := pack.CheckFiles([]string{dbtPy}, lint.DiffContext{}, r); err != nil {
		t.Fatal(err)
	}
	assertRules(t, r, nil, nil)

	writeFile(t, dbtPy, "[project]\nname = \"wh\"\n[tool.ruff.lint]\nselect = [\"E\"]\n")
	r = diag.NewReporter()
	if err := pack.CheckFiles([]string{dbtPy}, lint.DiffContext{}, r); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(ruleIDs(r, diag.SeverityError), "python/ruff-no-bare-select") {
		t.Fatalf("dbt repo declaring [tool.ruff] must enforce Ruff:\n%s", r.String())
	}
}

func TestPythonHabitHooksJscpdAndAST(t *testing.T) {
	assertRules(t, checkSingle(t, ".habit-hooks/config.toml", "plugins = [\"python\"]\n"),
		[]string{"python/habit-hooks-files-required"}, nil)
	assertRules(t, checkSingle(t, ".habit-hooks/config.toml", "files = [\"**/*.py\"]\n"),
		[]string{"python/habit-hooks-exclude-tests"}, nil)
	assertRules(t, checkSingle(t, ".jscpd.json", `{"path": ["."]}`),
		[]string{"python/jscpd-ignore-required"}, nil)
	assertRules(t, checkSingle(t, ".jscpd.json", `{"path": ["."], "ignore": ["**/.venv/**"]}`),
		[]string{"python/jscpd-ignore-agents", "python/jscpd-ignore-locks", "python/jscpd-ignore-openspec", "python/jscpd-ignore-tests"}, nil)

	badPy := "def bad(con, model, x):\n    con.read_parquet([]).filter(f\"m = '{model}'\")\n    return isinstance(x, int), \"/Volumes/Ext/data\"\n"
	assertRules(t, checkSingle(t, "mod.py", badPy),
		[]string{"python-hardcoded-host-path", "python-isinstance-int-allows-bool", "python-sql-fstring-interpolation"}, nil)
}

func TestPythonAuditDirStandaloneJscpdWithoutASTGrep(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, ".jscpd.json"), `{"path": ["."]}`)
	t.Setenv("PATH", t.TempDir())

	r := diag.NewReporter()
	err := python.Pack.CheckDir(dir, lint.DirOptions{Audit: true}, r)
	if err != nil {
		t.Fatalf("expected .jscpd.json AuditDir to run without ast-grep, err=%v", err)
	}
	assertRules(t, r, []string{"python/jscpd-ignore-required"}, nil)
}

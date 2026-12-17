package report_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/t-silvers/plumb/internal/diag"
	"github.com/t-silvers/plumb/internal/lint"
	"github.com/t-silvers/plumb/internal/packs/report"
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

func TestReportPackValidAndViolations(t *testing.T) {
	pack := report.Pack

	// Clean report repo passes.
	ok := t.TempDir()
	writeFile(t, filepath.Join(ok, "paper", "manuscript.qmd"), "---\ntitle: Demo\n---\n")
	writeFile(t, filepath.Join(ok, "notebooks", "vignette.py"), "import marimo\napp = marimo.App()\n@app.cell\ndef _():\n    import marimo as mo\n    return (mo,)\n")
	writeFile(t, filepath.Join(ok, "mise.toml"), "[tools]\n\"github:quarto-dev/quarto-cli\" = { version = \"latest\", asset_pattern = \"*macos.tar.gz\" }\ntinytex = \"latest\"\n")
	writeFile(t, filepath.Join(ok, "Taskfile.yml"), `version: '3'
tasks:
  lint:
    cmds:
      - uv run marimo check notebooks/vignette.py
  paper:pdf:
    cmds:
      - quarto render paper/manuscript.qmd --to pdf
  notebook:
    cmds:
      - uv run marimo edit notebooks/vignette.py
`)
	writeFile(t, filepath.Join(ok, "biome.json"), `{"files":{"includes":["**","!!.beads","!!.agents","!!openspec"]}}`)
	writeFile(t, filepath.Join(ok, "analysis.py"), "def load_lock(d): return d['sha256']\n")

	r := diag.NewReporter()
	err := pack.RunTargets([]string{ok}, lint.DirOptions{}, r)
	if err != nil || r.HasErrors() {
		t.Fatalf("expected clean report repo, hasErr=%v err=%v out=%q", r.HasErrors(), err, r.String())
	}

	// Non-report repo CheckFile is silent (no false positives in Stop hook).
	nonReport := t.TempDir()
	libMise := writeFile(t, filepath.Join(nonReport, "mise.toml"), "[tools]\npython = \"3.14\"\n")
	r = diag.NewReporter()
	err = pack.CheckFiles([]string{libMise}, lint.DiffContext{}, r)
	if err != nil || r.HasErrors() {
		t.Fatalf("expected non-report mise.toml to be ignored, hasErr=%v err=%v out=%q", r.HasErrors(), err, r.String())
	}

	// Repo with notebooks/ only (no paper/) does NOT require Quarto/TinyTeX in mise.toml.
	nbOnly := t.TempDir()
	writeFile(t, filepath.Join(nbOnly, "notebooks", "sub", "explore.py"), "import marimo\n@app.cell\ndef _():\n    import marimo as mo\n")
	nbMise := writeFile(t, filepath.Join(nbOnly, "mise.toml"), "[tools]\npython = \"3.14\"\n")
	writeFile(t, filepath.Join(nbOnly, "Taskfile.yml"), "version: '3'\ntasks:\n  lint:\n    cmds:\n      - uv run marimo check notebooks\n  notebook:\n    cmds:\n      - uv run marimo edit notebooks/sub/explore.py\n")
	r = diag.NewReporter()
	if err := pack.CheckFiles([]string{nbMise}, lint.DiffContext{}, r); err != nil || r.HasErrors() {
		t.Fatalf("notebooks-only repo mise.toml should not require Quarto/TinyTeX: hasErr=%v err=%v out=%q", r.HasErrors(), err, r.String())
	}
	r = diag.NewReporter()
	if err := pack.RunTargets([]string{nbOnly}, lint.DirOptions{}, r); err != nil || r.HasErrors() {
		t.Fatalf("notebooks-only repo Run should pass without paper/ or Quarto: hasErr=%v err=%v out=%q", r.HasErrors(), err, r.String())
	}

	// Broken report repo triggers all checks with structured rule IDs and hints.
	bad := t.TempDir()
	writeFile(t, filepath.Join(bad, "paper", "manuscript.md"), "# Draft\n")
	writeFile(t, filepath.Join(bad, "notebooks", "vignette.py"), "import marimo\n@app.cell\ndef _():\n    import marimo as mo\n@app.cell\ndef _():\n    import marimo as mo_2\n")
	writeFile(t, filepath.Join(bad, "mise.toml"), "[tools]\npython = \"3.14\"\n")
	writeFile(t, filepath.Join(bad, "Taskfile.yml"), "version: '3'\ntasks:\n  lint:\n    cmds:\n      - ruff check .\n  check:\n    cmds:\n      - task: lint\n")
	writeFile(t, filepath.Join(bad, "biome.json"), `{"files":{"includes":["**"]}}`)
	writeFile(t, filepath.Join(bad, "analysis.py"), `LOCK = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"`+"\n")

	r = diag.NewReporter()
	err = pack.RunTargets([]string{bad}, lint.DirOptions{}, r)
	if err != nil || !r.HasErrors() {
		t.Fatalf("expected report violations, hasErr=%v err=%v out=%q", r.HasErrors(), err, r.String())
	}
	assertRulesAndHints(t, r)
	for _, want := range []string{
		"github:quarto-dev/quarto-cli",
		"tinytex",
		"_requires_quarto_render_task",
		"_requires_marimo_check",
		"_requires_notebook_task",
		"duplicate 'import marimo'",
		"report-hardcoded-evidence-sha",
	} {
		if !strings.Contains(r.String(), want) {
			t.Errorf("expected %q in report output:\n%s", want, r.String())
		}
	}
	for _, wantRule := range []string{
		"report/mise-quarto-required",
		"report/mise-tinytex-required",
		"report/taskfile-quarto-render",
		"report/taskfile-marimo-check",
		"report/taskfile-marimo-run",
		"report/marimo-duplicate-import",
		"report-hardcoded-evidence-sha",
	} {
		if !hasRule(r, wantRule) {
			t.Errorf("expected rule %q in report output:\n%s", wantRule, r.String())
		}
	}
	// Biome validation moved to the standalone biome pack (no duplicate report/biome-* rules).
	for _, d := range r.Diagnostics() {
		if strings.HasPrefix(d.RuleID, "report/biome-") {
			t.Errorf("unexpected duplicate biome rule in report pack: %+v", d)
		}
	}

	// Missing [tools] in mise.toml and missing tasks: in Taskfile.yml emit required-field rules.
	emptyReport := t.TempDir()
	writeFile(t, filepath.Join(emptyReport, "paper", "manuscript.qmd"), "# Draft\n")
	writeFile(t, filepath.Join(emptyReport, "mise.toml"), "[env]\nFOO = \"1\"\n")
	writeFile(t, filepath.Join(emptyReport, "Taskfile.yml"), "version: '3'\n")
	r = diag.NewReporter()
	if err := pack.RunTargets([]string{emptyReport}, lint.DirOptions{}, r); err != nil || !r.HasErrors() {
		t.Fatalf("expected missing tools/tasks errors: hasErr=%v err=%v out=%q", r.HasErrors(), err, r.String())
	}
	assertRulesAndHints(t, r)
	if !hasRule(r, "report/mise-tools-required") || !hasRule(r, "report/taskfile-tasks-required") {
		t.Fatalf("expected report/mise-tools-required and report/taskfile-tasks-required:\n%s", r.String())
	}
}

func TestReportTaskfileShorthandTasks(t *testing.T) {
	pack := report.Pack

	// String and list shorthand tasks satisfy both Quarto render and Marimo notebook schemas.
	shorthand := t.TempDir()
	writeFile(t, filepath.Join(shorthand, "paper", "manuscript.qmd"), "# Draft\n")
	writeFile(t, filepath.Join(shorthand, "notebooks", "explore.py"), "import marimo\n")
	writeFile(t, filepath.Join(shorthand, "mise.toml"), "[tools]\n\"github:quarto-dev/quarto-cli\" = \"latest\"\ntinytex = \"latest\"\n")
	writeFile(t, filepath.Join(shorthand, "Taskfile.yml"), `version: '3'
tasks:
  lint:shell: .github/scripts/lint-shell.sh .
  paper:pdf: quarto render paper/manuscript.qmd --to pdf
  lint:
    - echo checking
    - uv run marimo check notebooks/explore.py
  notebook:
    - cmd: uv run marimo edit notebooks/explore.py
`)
	r := diag.NewReporter()
	if err := pack.RunTargets([]string{shorthand}, lint.DirOptions{}, r); err != nil || r.HasErrors() || len(r.Diagnostics()) > 0 {
		t.Fatalf("expected report shorthand Taskfile to pass cleanly: err=%v out=%q", err, r.String())
	}

	// Non-list cmds inside a struct task must fail cleanly without misattributing to report/taskfile-tasks-required.
	badCmds := t.TempDir()
	writeFile(t, filepath.Join(badCmds, "paper", "manuscript.qmd"), "# Draft\n")
	writeFile(t, filepath.Join(badCmds, "notebooks", "explore.py"), "import marimo\n")
	writeFile(t, filepath.Join(badCmds, "mise.toml"), "[tools]\n\"github:quarto-dev/quarto-cli\" = \"latest\"\ntinytex = \"latest\"\n")
	writeFile(t, filepath.Join(badCmds, "Taskfile.yml"), "version: '3'\ntasks:\n  paper:\n    cmds: quarto render paper/manuscript.qmd\n")
	r = diag.NewReporter()
	if err := pack.RunTargets([]string{badCmds}, lint.DirOptions{}, r); err != nil || !r.HasErrors() || hasRule(r, "report/taskfile-tasks-required") {
		t.Fatalf("non-list cmds must not misattribute to report/taskfile-tasks-required: err=%v out=%q", err, r.String())
	}
	assertRulesAndHints(t, r)
}

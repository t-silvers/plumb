package lint_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/t-silvers/plumb/internal/diag"
	"github.com/t-silvers/plumb/internal/engine"
	"github.com/t-silvers/plumb/internal/lint"
	"github.com/t-silvers/plumb/internal/packs/biome"
	"github.com/t-silvers/plumb/internal/packs/dbt"
	"github.com/t-silvers/plumb/internal/packs/dlt"
	"github.com/t-silvers/plumb/internal/packs/mise"
	"github.com/t-silvers/plumb/internal/packs/openspec"
	"github.com/t-silvers/plumb/internal/packs/python"
	"github.com/t-silvers/plumb/internal/packs/report"
	"github.com/t-silvers/plumb/internal/packs/taskfile"
)

func TestCLICheckHookAndDoctor(t *testing.T) {
	packs := []lint.Pack{dlt.Pack, mise.Pack}
	inProcess := []string{"cue", "betterleaks"}

	tmp := t.TempDir()
	clean := filepath.Join(tmp, "mise.toml")
	if err := os.WriteFile(clean, []byte("[vars]\ndata_dir = \"{{ config_root }}/data\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fakePAT := "ghp_" + "aB3dE5fG7hI9jK1mN3pQ5rS7tU9vW1xY3zA5"
	leak := filepath.Join(tmp, "leak.txt")
	if err := os.WriteFile(leak, []byte("GITHUB_TOKEN="+fakePAT+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Clean check is silent exit 0 (and safely ignores deleted paths).
	var out, errBuf bytes.Buffer
	code := lint.Run([]string{"check", clean, filepath.Join(tmp, "deleted.py")}, packs, inProcess, engine.ScanSecrets, nil, &out, &errBuf)
	if code != 0 || out.Len() != 0 {
		t.Fatalf("expected silent exit 0, got code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}

	// Explicit directory arg fails closed (exit 2), never silently skips.
	errBuf.Reset()
	code = lint.Run([]string{"check", tmp}, packs, inProcess, engine.ScanSecrets, nil, &out, &errBuf)
	if code != 2 || !strings.Contains(errBuf.String(), "is a directory") || !strings.Contains(errBuf.String(), "plumb audit") {
		t.Fatalf("expected exit 2 on directory arg mentioning plumb audit, got code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}

	// --secrets catches leak in-process via Betterleaks with rule ID and remediation hint.
	out.Reset()
	code = lint.Run([]string{"check", "--secrets", leak}, packs, inProcess, engine.ScanSecrets, nil, &out, &errBuf)
	if code != 1 || !strings.Contains(out.String(), "github-pat") || !strings.Contains(out.String(), "hint:") {
		t.Fatalf("expected betterleaks finding with hint, got code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}

	// Advisory-only findings render with `advisory [rule]` and `hint:`, and exit 0.
	advDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(advDir, ".dlt"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(advDir, ".dlt", "config.toml"), []byte("[runtime]\ndlthub_telemetry = false\n[load]\ndelete_completed_jobs = true\n[pipelines.promote]\ndestination_type = 'duckdb'\ndataset_name = 'mart'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	advPy := filepath.Join(advDir, "warehouse.py")
	if err := os.WriteFile(advPy, []byte("import dlt\np = dlt.pipeline('promote', destination='duckdb', dataset_name='mart')\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errBuf.Reset()
	code = lint.Run([]string{"check", advPy}, packs, inProcess, engine.ScanSecrets, nil, &out, &errBuf)
	if code != 0 || !strings.Contains(out.String(), "advisory [dlt-pipeline-overrides-config]") || !strings.Contains(out.String(), "hint:") {
		t.Fatalf("expected advisory-only exit 0 with hint, got code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}

	// doctor reports in-process and pack tools; doctor mise checks zero external tools.
	out.Reset()
	code = lint.Run([]string{"doctor"}, packs, inProcess, engine.ScanSecrets, nil, &out, &errBuf)
	if code != 0 || !strings.Contains(out.String(), "betterleaks") || !strings.Contains(out.String(), "ast-grep") {
		t.Fatalf("doctor failed: code=%d out=%q", code, out.String())
	}
	out.Reset()
	code = lint.Run([]string{"doctor", "mise"}, packs, inProcess, engine.ScanSecrets, nil, &out, &errBuf)
	if code != 0 || strings.Contains(out.String(), "ast-grep") {
		t.Fatalf("doctor mise should not require ast-grep: code=%d out=%q", code, out.String())
	}

	// --help exits 0 on check, hook stop, and pack subcommands; bad pack flags exit 2 without double-printing.
	for _, helpArgs := range [][]string{{"check", "--help"}, {"hook", "stop", "--help"}, {"dlt", "--help"}, {"mise", "--help"}} {
		out.Reset()
		errBuf.Reset()
		if code := lint.Run(helpArgs, packs, inProcess, engine.ScanSecrets, nil, &out, &errBuf); code != 0 {
			t.Fatalf("%v expected exit 0, got %d", helpArgs, code)
		}
	}
	out.Reset()
	errBuf.Reset()
	if code := lint.Run([]string{"dlt", "--bogus-flag"}, packs, inProcess, engine.ScanSecrets, nil, &out, &errBuf); code != 2 {
		t.Fatalf("expected exit 2 on bad pack flag, got %d", code)
	}
	if count := strings.Count(errBuf.String(), "unknown flag: --bogus-flag"); count != 1 {
		t.Fatalf("expected bad pack flag error printed once, got count=%d stderr=%q", count, errBuf.String())
	}
}

func TestCLIBranchAndChangedScoping(t *testing.T) {
	packs := []lint.Pack{dlt.Pack, mise.Pack}
	inProcess := []string{"cue", "betterleaks"}
	tmp := t.TempDir()

	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", tmp}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, out)
		}
	}
	git("init", "-q", "-b", "main")
	git("config", "user.email", "test@example.com")
	git("config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(tmp, "mise.toml"), []byte("[vars]\ndata_dir = \"{{ config_root }}/data\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git("add", "mise.toml")
	git("commit", "-q", "-m", "base")
	git("checkout", "-q", "-b", "feat")

	// Mutually exclusive scope flags fail closed (exit 2).
	t.Chdir(tmp)
	var out, errBuf bytes.Buffer
	if code := lint.Run([]string{"check", "--branch", "main", "--changed"}, packs, inProcess, engine.ScanSecrets, nil, &out, &errBuf); code != 2 {
		t.Fatalf("expected exit 2 on conflicting scopes, got %d", code)
	}
	// Unresolvable base ref fails closed (exit 2), never silent pass.
	if code := lint.Run([]string{"check", "--branch", "nonexistent-ref"}, packs, inProcess, engine.ScanSecrets, nil, &out, &errBuf); code != 2 {
		t.Fatalf("expected exit 2 on unknown ref, got %d", code)
	}

	// Introduce uncommitted host path -> --changed catches it.
	if err := os.WriteFile(filepath.Join(tmp, "mise.toml"), []byte("[env]\nDATA = \"/Volumes/ExternalDisk/bad\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errBuf.Reset()
	if code := lint.Run([]string{"check", "--changed"}, packs, inProcess, engine.ScanSecrets, nil, &out, &errBuf); code != 1 || !strings.Contains(out.String(), "/Volumes/ExternalDisk/bad") {
		t.Fatalf("expected --changed to flag mise.toml, got code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}

	// Commit on feature branch -> --branch main catches it via merge-base.
	git("add", "mise.toml")
	git("commit", "-q", "-m", "bad mise")
	out.Reset()
	errBuf.Reset()
	if code := lint.Run([]string{"check", "--branch", "main"}, packs, inProcess, engine.ScanSecrets, nil, &out, &errBuf); code != 1 || !strings.Contains(out.String(), "/Volumes/ExternalDisk/bad") {
		t.Fatalf("expected --branch main to flag committed mise.toml, got code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}
}

func TestCLIJSONOutputCheckAndPacks(t *testing.T) {
	packs := []lint.Pack{dlt.Pack, mise.Pack}
	inProcess := []string{"cue", "betterleaks"}

	tmp := t.TempDir()
	clean := filepath.Join(tmp, "mise.toml")
	if err := os.WriteFile(clean, []byte("[vars]\ndata_dir = \"{{ config_root }}/data\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	badMiseDir := t.TempDir()
	badMise := filepath.Join(badMiseDir, "mise.toml")
	if err := os.WriteFile(badMise, []byte("[env]\nDATA = \"/Users/alice/data\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	advDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(advDir, ".dlt"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(advDir, ".dlt", "config.toml"), []byte("[runtime]\ndlthub_telemetry = false\n[load]\ndelete_completed_jobs = true\n[pipelines.promote]\ndestination_type = 'duckdb'\ndataset_name = 'mart'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	advPy := filepath.Join(advDir, "warehouse.py")
	if err := os.WriteFile(advPy, []byte("import dlt\np = dlt.pipeline('promote', destination='duckdb', dataset_name='mart')\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Clean check --json -> [], exit 0.
	var out, errBuf bytes.Buffer
	code := lint.Run([]string{"check", "--json", clean}, packs, inProcess, engine.ScanSecrets, nil, &out, &errBuf)
	if code != 0 || strings.TrimSpace(out.String()) != "[]" {
		t.Fatalf("expected [] exit 0, got code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}

	// Advisory-only check --json -> valid JSON array with severity=advisory, exit 0.
	out.Reset()
	errBuf.Reset()
	code = lint.Run([]string{"check", "--json", advPy}, packs, inProcess, engine.ScanSecrets, nil, &out, &errBuf)
	if code != 0 {
		t.Fatalf("expected advisory-only exit 0, got code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}
	var advDiags []diag.Diagnostic
	if err := json.Unmarshal(out.Bytes(), &advDiags); err != nil {
		t.Fatalf("invalid advisory JSON %q: %v", out.String(), err)
	}
	if len(advDiags) != 1 || advDiags[0].Severity != diag.SeverityAdvisory || advDiags[0].RuleID != "dlt-pipeline-overrides-config" {
		t.Fatalf("unexpected advisory diagnostics: %+v", advDiags)
	}

	// Error check --json -> valid JSON array with severity=error, exit 1.
	out.Reset()
	errBuf.Reset()
	code = lint.Run([]string{"check", "--json", badMise}, packs, inProcess, engine.ScanSecrets, nil, &out, &errBuf)
	if code != 1 {
		t.Fatalf("expected error exit 1, got code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}
	var errDiags []diag.Diagnostic
	if err := json.Unmarshal(out.Bytes(), &errDiags); err != nil {
		t.Fatalf("invalid error JSON %q: %v", out.String(), err)
	}
	if len(errDiags) != 1 || errDiags[0].Severity != diag.SeverityError || errDiags[0].RuleID != "mise/portable-path" || errDiags[0].Hint == "" {
		t.Fatalf("unexpected error diagnostics: %+v", errDiags)
	}

	// Pack subcommands support --json (clean, advisory-only, and error) and advertise --json in --help.
	out.Reset()
	errBuf.Reset()
	code = lint.Run([]string{"mise", "--json", tmp}, packs, inProcess, engine.ScanSecrets, nil, &out, &errBuf)
	if code != 0 || strings.TrimSpace(out.String()) != "[]" {
		t.Fatalf("plumb mise --json clean expected [] exit 0, got code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	code = lint.Run([]string{"mise", "--json", badMiseDir}, packs, inProcess, engine.ScanSecrets, nil, &out, &errBuf)
	if code != 1 {
		t.Fatalf("plumb mise --json bad expected exit 1, got code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}
	errDiags = nil
	if err := json.Unmarshal(out.Bytes(), &errDiags); err != nil || len(errDiags) != 1 || errDiags[0].RuleID != "mise/portable-path" {
		t.Fatalf("unexpected plumb mise --json output %q (err=%v)", out.String(), err)
	}

	out.Reset()
	errBuf.Reset()
	code = lint.Run([]string{"dlt", "--json", "--no-secrets", advDir}, packs, inProcess, engine.ScanSecrets, nil, &out, &errBuf)
	if code != 0 {
		t.Fatalf("plumb dlt --json advisory expected exit 0, got code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}
	advDiags = nil
	if err := json.Unmarshal(out.Bytes(), &advDiags); err != nil || len(advDiags) != 1 || advDiags[0].Severity != diag.SeverityAdvisory {
		t.Fatalf("unexpected plumb dlt --json output %q (err=%v)", out.String(), err)
	}

	out.Reset()
	errBuf.Reset()
	code = lint.Run([]string{"dlt", "--help"}, packs, inProcess, engine.ScanSecrets, nil, &out, &errBuf)
	if code != 0 || !strings.Contains(out.String(), "--json") || errBuf.Len() != 0 {
		t.Fatalf("plumb dlt --help should advertise --json flag on stdout: code=%d out=%q stderr=%q", code, out.String(), errBuf.String())
	}
}

func TestCLIBatchASTGrepInvocationsPerPack(t *testing.T) {
	realASTGrep, err := exec.LookPath("ast-grep")
	if err != nil {
		t.Skip("ast-grep not available")
	}

	binDir := t.TempDir()
	logFile := filepath.Join(t.TempDir(), "ast-grep-calls.log")
	shim := filepath.Join(binDir, "ast-grep")
	script := fmt.Sprintf("#!/bin/sh\necho \"CALL\" >> %q\nexec %q \"$@\"\n", logFile, realASTGrep)
	if err := os.WriteFile(shim, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	countCalls := func() int {
		t.Helper()
		raw, err := os.ReadFile(logFile)
		if err != nil {
			if os.IsNotExist(err) {
				return 0
			}
			t.Fatal(err)
		}
		trimmed := strings.TrimSpace(string(raw))
		if trimmed == "" {
			return 0
		}
		return len(strings.Split(trimmed, "\n"))
	}
	resetLog := func() {
		t.Helper()
		_ = os.Remove(logFile)
	}

	// 1. python.Pack: checking 3 .py files invokes ast-grep ONCE (not 3 times) and reports findings from all 3.
	pyDir := t.TempDir()
	var pyFiles []string
	for i := range 3 {
		p := filepath.Join(pyDir, fmt.Sprintf("mod_%d.py", i))
		if err := os.WriteFile(p, []byte("x = isinstance(v, int)\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		pyFiles = append(pyFiles, p)
	}
	resetLog()
	var out, errBuf bytes.Buffer
	code := lint.Run(append([]string{"check", "--json"}, pyFiles...), []lint.Pack{python.Pack}, []string{"cue", "betterleaks"}, engine.ScanSecrets, nil, &out, &errBuf)
	if code != 1 {
		t.Fatalf("expected exit 1 for 3 bad python files, got code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}
	if calls := countCalls(); calls != 1 {
		t.Fatalf("expected python.Pack to invoke ast-grep 1 time for 3 .py files, got %d", calls)
	}
	var diags []diag.Diagnostic
	if err := json.Unmarshal(out.Bytes(), &diags); err != nil || len(diags) != 3 {
		t.Fatalf("expected 3 batched diagnostics from 3 files, got len=%d err=%v out=%q", len(diags), err, out.String())
	}

	// 2. report.Pack: checking 3 .py files inside a report repo invokes ast-grep ONCE.
	repDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repDir, "paper"), 0o755); err != nil {
		t.Fatal(err)
	}
	var repFiles []string
	for i := range 3 {
		p := filepath.Join(repDir, fmt.Sprintf("fig_%d.py", i))
		if err := os.WriteFile(p, []byte("LOCK = \"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		repFiles = append(repFiles, p)
	}
	resetLog()
	out.Reset()
	errBuf.Reset()
	code = lint.Run(append([]string{"check", "--json"}, repFiles...), []lint.Pack{report.Pack}, []string{"cue", "betterleaks"}, engine.ScanSecrets, nil, &out, &errBuf)
	if code != 1 {
		t.Fatalf("expected exit 1 for 3 bad report files, got code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}
	if calls := countCalls(); calls != 1 {
		t.Fatalf("expected report.Pack to invoke ast-grep 1 time for 3 .py files, got %d", calls)
	}
	diags = nil
	if err := json.Unmarshal(out.Bytes(), &diags); err != nil || len(diags) != 3 {
		t.Fatalf("expected 3 batched report diagnostics, got len=%d err=%v out=%q", len(diags), err, out.String())
	}

	// 3. dlt.Pack: 2 pipeline-config files + 2 embedded/import-dlt files invoke ast-grep 2 times (once per bucket, not 4).
	dltPipeDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dltPipeDir, ".dlt"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dltPipeDir, ".dlt", "config.toml"), []byte("[runtime]\ndlthub_telemetry = false\n[load]\ndelete_completed_jobs = true\n[pipelines.promote]\ndestination_type = 'duckdb'\ndataset_name = 'mart'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dltEmbDir := t.TempDir()
	var dltFiles []string
	for i := range 2 {
		p := filepath.Join(dltPipeDir, fmt.Sprintf("pipe_%d.py", i))
		if err := os.WriteFile(p, []byte("import dlt\np = dlt.pipeline('promote', destination='duckdb', dataset_name='mart')\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		dltFiles = append(dltFiles, p)
	}
	for i := range 2 {
		p := filepath.Join(dltEmbDir, fmt.Sprintf("emb_%d.py", i))
		if err := os.WriteFile(p, []byte("import dlt\np = dlt.pipeline('promote', destination='duckdb', dataset_name='mart', dev_mode=True)\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		dltFiles = append(dltFiles, p)
	}
	resetLog()
	out.Reset()
	errBuf.Reset()
	code = lint.Run(append([]string{"check", "--json"}, dltFiles...), []lint.Pack{dlt.Pack}, []string{"cue", "betterleaks"}, engine.ScanSecrets, nil, &out, &errBuf)
	if code != 1 {
		t.Fatalf("expected exit 1 for dlt batch with dev_mode=True, got code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}
	if calls := countCalls(); calls != 2 {
		t.Fatalf("expected dlt.Pack to invoke ast-grep 2 times (1 per ruleset bucket) for 4 .py files, got %d", calls)
	}
	diags = nil
	if err := json.Unmarshal(out.Bytes(), &diags); err != nil {
		t.Fatalf("invalid dlt batch JSON %q: %v", out.String(), err)
	}
	// 2 advisory overrides from pipeline bucket + 2 dev_mode errors from embedded bucket (embedded bucket skips override rule).
	var advCount, errCount int
	for _, d := range diags {
		if d.RuleID == "dlt-pipeline-overrides-config" && d.Severity == diag.SeverityAdvisory {
			advCount++
		}
		if d.RuleID == "dlt-hardcoded-dev-mode" && d.Severity == diag.SeverityError {
			errCount++
		}
	}
	if advCount != 2 || errCount != 2 {
		t.Fatalf("expected 2 advisories (pipeline bucket only) and 2 dev_mode errors (embedded bucket), got adv=%d err=%d diags=%+v", advCount, errCount, diags)
	}
}

func TestCLIPyprojectDiffScoping(t *testing.T) {
	packs := []lint.Pack{python.Pack}
	inProcess := []string{"cue", "betterleaks"}
	tmp := t.TempDir()

	git := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", tmp}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, out)
		}
	}
	run := func(args ...string) (int, string) {
		t.Helper()
		var out, errBuf bytes.Buffer
		code := lint.Run(args, packs, inProcess, engine.ScanSecrets, nil, &out, &errBuf)
		if errBuf.Len() > 0 {
			t.Fatalf("%v stderr=%q", args, errBuf.String())
		}
		return code, out.String()
	}

	base := "[project]\nname = \"demo\"\nversion = \"0.5.0\"\n\n[tool.ruff.lint]\nselect = [\"E\", \"F\"]\n"
	p := filepath.Join(tmp, "pyproject.toml")
	if err := os.WriteFile(p, []byte(base), 0o600); err != nil {
		t.Fatal(err)
	}
	git("init", "-q", "-b", "main")
	git("config", "user.email", "test@example.com")
	git("config", "user.name", "Test")
	git("add", "pyproject.toml")
	git("commit", "-q", "-m", "base")
	git("checkout", "-q", "-b", "feat")
	t.Chdir(tmp)

	// Version bump: --changed downgrades untouched [tool.ruff] to advisory (exit 0);
	// explicit file args and `plumb python .` stay full error (exit 1).
	bumped := strings.Replace(base, "0.5.0", "0.6.0", 1)
	if err := os.WriteFile(p, []byte(bumped), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out := run("check", "--changed"); code != 0 || !strings.Contains(out, "advisory [python/ruff-no-bare-select]") || !strings.Contains(out, "untouched [tool.ruff] section") || strings.Contains(out, "error [") {
		t.Fatalf("check --changed on version bump: code=%d out=%q", code, out)
	}
	for _, args := range [][]string{{"check", "pyproject.toml"}, {"python", "--no-secrets", "."}} {
		if code, out := run(args...); code != 1 || !strings.Contains(out, "error [python/ruff-no-bare-select]") {
			t.Fatalf("%v should exit 1 with error: code=%d out=%q", args, code, out)
		}
	}

	// Committed version bump -> --branch main downgrades to advisory (exit 0).
	git("add", "pyproject.toml")
	git("commit", "-q", "-m", "bump version")
	if code, out := run("check", "--branch", "main"); code != 0 || !strings.Contains(out, "advisory [python/ruff-no-bare-select]") {
		t.Fatalf("check --branch main on version bump: code=%d out=%q", code, out)
	}

	// Committed [tool.ruff.lint] edit -> --branch main fails with error (exit 1).
	if err := os.WriteFile(p, []byte(strings.Replace(bumped, `["E", "F"]`, `["E", "F", "I"]`, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	git("add", "pyproject.toml")
	git("commit", "-q", "-m", "edit ruff")
	if code, out := run("check", "--branch", "main"); code != 1 || !strings.Contains(out, "error [python/ruff-no-bare-select]") {
		t.Fatalf("check --branch main after ruff edit: code=%d out=%q", code, out)
	}
}

func TestCLIAuditAutoDetectionAndSinglePassSecrets(t *testing.T) {
	allPacks := []lint.Pack{
		biome.Pack, dbt.Pack, dlt.Pack, mise.Pack,
		openspec.Pack, python.Pack, report.Pack, taskfile.New(),
	}
	run := func(args ...string) (int, string, string) {
		t.Helper()
		var out, errBuf bytes.Buffer
		return lint.Run(args, allPacks, []string{"cue", "betterleaks"}, engine.ScanSecrets, nil, &out, &errBuf), out.String(), errBuf.String()
	}

	// 1. Clean non-Python polyglot repo skips absent frameworks and never requires ast-grep.
	poly := t.TempDir()
	writeHookFile(t, filepath.Join(poly, "mise.toml"), "[vars]\ndata_dir = \"{{ config_root }}/data\"\n")
	writeHookFile(t, filepath.Join(poly, "Taskfile.yml"), "version: '3'\ntasks:\n  lint:\n    desc: Run checks\n    cmds: [echo ok]\n")
	writeHookFile(t, filepath.Join(poly, "biome.json"), `{"files":{"includes":["Taskfile.yml","biome.json"]}}`)

	t.Run("non-python-without-ast-grep", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		if code, out, errStr := run("audit", poly); code != 0 || out != "" || errStr != "" {
			t.Fatalf("clean audit failed: code=%d out=%q err=%q", code, out, errStr)
		}
		if code, out, errStr := run("audit", "--json", poly); code != 0 || strings.TrimSpace(out) != "[]" || errStr != "" {
			t.Fatalf("clean audit --json failed: code=%d out=%q err=%q", code, out, errStr)
		}
	})

	// 2. Applicable pack error exits 1; file arg / bad flag exit 2; --help exits 0.
	writeHookFile(t, filepath.Join(poly, "mise.toml"), "[env]\nDATA = \"/Users/alice/bad\"\n")
	if code, out, errStr := run("audit", poly); code != 1 || !strings.Contains(out, "mise/portable-path") || errStr != "" {
		t.Fatalf("expected mise/portable-path exit 1, got code=%d out=%q err=%q", code, out, errStr)
	}
	if code, _, _ := run("audit", "--help"); code != 0 {
		t.Fatalf("audit --help expected exit 0, got %d", code)
	}
	if code, _, _ := run("audit", filepath.Join(poly, "mise.toml")); code != 2 {
		t.Fatalf("audit on file expected exit 2, got %d", code)
	}

	// 3. Multi-pack repo (python + dlt + report + biome): 1 secret emitted ONCE, 1 biome error with zero report/biome-* duplication.
	multi := t.TempDir()
	writeHookFile(t, filepath.Join(multi, "pyproject.toml"), "[project]\nname = \"demo\"\n\n[tool.ruff.lint]\nextend-select = [\"E402\", \"B905\", \"PERF401\"]\n")
	writeHookFile(t, filepath.Join(multi, ".dlt", "config.toml"), "[runtime]\ndlthub_telemetry = false\n[load]\ndelete_completed_jobs = true\n")
	writeHookFile(t, filepath.Join(multi, "paper", "manuscript.qmd"), "# Draft\n")
	writeHookFile(t, filepath.Join(multi, "mise.toml"), "[tools]\n\"github:quarto-dev/quarto-cli\" = \"1.0.0\"\ntinytex = \"1.0.0\"\n")
	writeHookFile(t, filepath.Join(multi, "Taskfile.yml"), "version: '3'\ntasks:\n  render:\n    desc: Render manuscript\n    cmds: [quarto render paper/manuscript.qmd]\n")
	writeHookFile(t, filepath.Join(multi, "biome.json"), `{}`)
	writeHookFile(t, filepath.Join(multi, "notes.txt"), "GITHUB_TOKEN="+"ghp_"+"aB3dE5fG7hI9jK1mN3pQ5rS7tU9vW1xY3zA5"+"\n")

	code, out, errStr := run("audit", "--json", multi)
	if code != 1 || errStr != "" {
		t.Fatalf("expected exit 1, got code=%d out=%q err=%q", code, out, errStr)
	}
	var diags []diag.Diagnostic
	if err := json.Unmarshal([]byte(out), &diags); err != nil {
		t.Fatalf("invalid JSON %q: %v", out, err)
	}
	counts := map[string]int{}
	for _, d := range diags {
		if strings.HasPrefix(d.RuleID, "secrets/") {
			counts["secrets"]++
		} else if strings.HasPrefix(d.RuleID, "report/biome-") {
			counts["report/biome"]++
		} else {
			counts[d.RuleID]++
		}
	}
	if counts["secrets"] != 1 || counts["biome/includes-required"] != 1 || counts["report/biome"] != 0 {
		t.Fatalf("unexpected counts %v in %+v", counts, diags)
	}

	if code, out, errStr = run("audit", "--no-secrets", "--json", multi); code != 1 || errStr != "" || strings.Contains(out, "secrets/") {
		t.Fatalf("--no-secrets should omit secrets while keeping biome error: code=%d err=%q out=%s", code, errStr, out)
	}
}

func TestDirectPackTargetsAndSecrets(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "notes.txt")
	writeHookFile(t, file, "no framework markers")
	for _, p := range []lint.Pack{biome.Pack, dbt.Pack, dlt.Pack, mise.Pack, openspec.Pack, python.Pack, report.Pack, taskfile.New()} {
		t.Run(p.Name, func(t *testing.T) {
			var calls []string
			scan := func(path string, r *diag.Reporter) error {
				calls = append(calls, path)
				return nil
			}
			run := func(code int, args ...string) {
				t.Helper()
				calls = nil
				var out, stderr bytes.Buffer
				got := lint.Run(append([]string{p.Name, "--json"}, args...), []lint.Pack{p}, nil, scan, nil, &out, &stderr)
				if got != code || (code == 2 && (out.Len() != 0 || stderr.Len() == 0)) || (code == 0 && (out.String() != "[]\n" || stderr.Len() != 0)) {
					t.Fatalf("%v: want %d, got %d out=%q stderr=%q", args, code, got, out.String(), stderr.String())
				}
			}
			run(2, filepath.Join(dir, "missing"))
			run(0, file)
			switch p.Name {
			case "dbt", "dlt", "python", "report":
				if len(calls) != 1 || calls[0] != file {
					t.Fatalf("expected one scan of unrelated file, got %v", calls)
				}
				run(0, "--no-secrets", file)
				if len(calls) != 0 {
					t.Fatalf("unexpected scans: %v", calls)
				}
				run(2, file, dir)
				if p.Name != "dlt" {
					run(1, dir)
					if len(calls) != 0 {
						t.Fatalf("missing framework scanned secrets: %v", calls)
					}
				}
			default:
				if len(calls) != 0 {
					t.Fatalf("unexpected scans: %v", calls)
				}
				run(2, "--no-secrets", file)
				run(0, file, dir)
			}
		})
	}
}

func TestCLIWithholdsPartialDiagnostics(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "profiles.yml")
	writeHookFile(t, path, "demo:\n  outputs:\n    dev:\n      type: duckdb\n      path: /Users/alice/db.duckdb\n")
	scan := func(path string, r *diag.Reporter) error {
		if !r.HasErrors() {
			t.Fatal("expected profile finding before scanner failure")
		}
		return fmt.Errorf("scan failed")
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"dbt", "--json", path}, "error: scan failed\n"},
		{[]string{"audit", "--json", dir}, "error: (secrets): scan failed\n"},
		{[]string{"check", "--json", "--secrets", path}, "error: (secrets): scan failed\n"},
	} {
		var out, stderr bytes.Buffer
		code := lint.Run(tc.args, []lint.Pack{dbt.Pack}, nil, scan, nil, &out, &stderr)
		if code != 2 || out.Len() != 0 || stderr.String() != tc.want {
			t.Fatalf("%v: got %d out=%q stderr=%q", tc.args, code, out.String(), stderr.String())
		}
	}
}

func TestDoctorSelectionAndToolPriority(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	packs := []lint.Pack{dlt.Pack, python.Pack, {Name: "other", Tools: []lint.ToolCheck{{Name: "ast-grep", Optional: true, InstallHint: "second"}}}}
	var out, stderr bytes.Buffer
	run := func(names ...string) int {
		out.Reset()
		stderr.Reset()
		return lint.Run(append([]string{"doctor"}, names...), packs, []string{"cue"}, nil, nil, &out, &stderr)
	}
	if code := run("dlt", "missing"); code != 2 || out.Len() != 0 || stderr.String() != "error: unknown pack \"missing\"\n" {
		t.Fatalf("unknown selection: %d %q %q", code, out.String(), stderr.String())
	}
	want := "cue          OK (in-process)\nast-grep     MISSING — install: mise use -g ast-grep\nduckdb       MISSING (optional) — install: mise use -g duckdb\n"
	if code := run("dlt", "dlt", "python", "other"); code != 2 || out.String() != want || stderr.Len() != 0 {
		t.Fatalf("repeated selections: %d %q %q", code, out.String(), stderr.String())
	}
	if code := run("other", "python"); code != 0 || !strings.Contains(out.String(), "MISSING (optional) — install: second") {
		t.Fatalf("first declaration: %d %q %q", code, out.String(), stderr.String())
	}
}

func TestCLIDiffModesRespectPackSkipDir(t *testing.T) {
	allPacks := []lint.Pack{
		biome.Pack, dbt.Pack, dlt.Pack, mise.Pack,
		openspec.Pack, python.Pack, report.Pack, taskfile.New(),
	}
	inProcess := []string{"cue", "betterleaks"}
	tmp := t.TempDir()

	git := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", tmp}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, out)
		}
	}
	run := func(args ...string) (int, string, string) {
		t.Helper()
		var out, errBuf bytes.Buffer
		code := lint.Run(args, allPacks, inProcess, engine.ScanSecrets, nil, &out, &errBuf)
		return code, out.String(), errBuf.String()
	}

	writeHookFile(t, filepath.Join(tmp, "mise.toml"), "[vars]\ndata_dir = \"{{ config_root }}/data\"\n")
	git("init", "-q", "-b", "main")
	git("config", "user.email", "test@example.com")
	git("config", "user.name", "Test")
	git("add", "mise.toml")
	git("commit", "-q", "-m", "base")
	git("checkout", "-q", "-b", "feat")
	t.Chdir(tmp)

	lockPyproject := filepath.Join(".mise", "locks", "pypi-check-jsonschema", "0.40.0", "pyproject.toml")
	vendorMise := filepath.Join("vendor", "mise.toml")
	writeHookFile(t, filepath.Join(tmp, lockPyproject), "[project]\nname = \"mise-lock\"\n")
	writeHookFile(t, filepath.Join(tmp, "openspec", "changes", "demo", "pyproject.toml"), "[project]\nname = \"spec-demo\"\n")
	writeHookFile(t, filepath.Join(tmp, "openspec", "changes", "demo", "biome.json"), `{}`)
	writeHookFile(t, filepath.Join(tmp, "openspec", "changes", "demo", "Taskfile.yml"), "tasks:\n  bad:\n    cmds: ['! a | b']\n")
	writeHookFile(t, filepath.Join(tmp, vendorMise), "[env]\nDATA = \"/Users/alice/bad\"\n")
	writeHookFile(t, filepath.Join(tmp, "target", "profiles.yml"), "demo:\n  target: dev\n  outputs:\n    dev:\n      type: duckdb\n      path: /Users/alice/db.duckdb\n")

	// --changed skips all pack-ignored directories (and skips calling packs with zero remaining files).
	if code, out, errStr := run("check", "--changed"); code != 0 || out != "" || errStr != "" {
		t.Fatalf("check --changed should skip ignored dirs: code=%d out=%q err=%q", code, out, errStr)
	}
	t.Run("skips pack invocation when all files are filtered", func(t *testing.T) {
		called := false
		probe := lint.Pack{
			Name: "probe",
			SkipDir: func(name string) bool {
				return strings.HasPrefix(name, ".") || name == "openspec" || name == "vendor" || name == "target"
			},
			CheckFiles: func([]string, lint.DiffContext, *diag.Reporter) error {
				called = true
				return nil
			},
		}
		var out, errBuf bytes.Buffer
		if code := lint.Run([]string{"check", "--changed"}, []lint.Pack{probe}, inProcess, engine.ScanSecrets, nil, &out, &errBuf); code != 0 || called {
			t.Fatalf("expected probe pack not to be invoked: code=%d called=%v out=%q err=%q", code, called, out.String(), errBuf.String())
		}
	})

	// Explicit file arguments remain unfiltered for packs that check explicit paths.
	if code, out, errStr := run("check", lockPyproject); code != 1 || !strings.Contains(out, "python/ruff-config-required") || errStr != "" {
		t.Fatalf("explicit check on %s should still fail: code=%d out=%q err=%q", lockPyproject, code, out, errStr)
	}
	if code, out, errStr := run("check", vendorMise); code != 1 || !strings.Contains(out, "mise/portable-path") || errStr != "" {
		t.Fatalf("explicit check on %s should still fail: code=%d out=%q err=%q", vendorMise, code, out, errStr)
	}

	// Mixed batch under --changed: real root violation is reported while skipped-dir files remain silent.
	writeHookFile(t, filepath.Join(tmp, "biome.json"), `{}`)
	if code, out, errStr := run("check", "--changed"); code != 1 || !strings.Contains(out, "biome/includes-required") || strings.Contains(out, "openspec") || strings.Contains(out, ".mise") || errStr != "" {
		t.Fatalf("mixed --changed batch should report only root biome.json: code=%d out=%q err=%q", code, out, errStr)
	}
	if err := os.Remove(filepath.Join(tmp, "biome.json")); err != nil {
		t.Fatal(err)
	}

	// Committed skipped-dir files are also ignored by --branch main.
	git("add", ".")
	git("commit", "-q", "-m", "add skipped-dir files")
	if code, out, errStr := run("check", "--branch", "main"); code != 0 || out != "" || errStr != "" {
		t.Fatalf("check --branch main should skip ignored dirs: code=%d out=%q err=%q", code, out, errStr)
	}

	// --changed --secrets still scans tracked/untracked hidden files like .github/workflows/.
	fakePAT := "ghp_" + "aB3dE5fG7hI9jK1mN3pQ5rS7tU9vW1xY3zA5"
	writeHookFile(t, filepath.Join(tmp, ".github", "workflows", "ci.yml"), "env:\n  TOKEN: "+fakePAT+"\n")
	if code, out, errStr := run("check", "--changed", "--secrets"); code != 1 || !strings.Contains(out, "secrets/github-pat") || errStr != "" {
		t.Fatalf("check --changed --secrets should catch secret in .github/: code=%d out=%q err=%q", code, out, errStr)
	}
}

func TestCLICobraFeaturesAndUsageSpec(t *testing.T) {
	allPacks := []lint.Pack{
		biome.Pack, dbt.Pack, dlt.Pack, mise.Pack,
		openspec.Pack, python.Pack, report.Pack, taskfile.New(),
	}
	runApp := func(args ...string) (int, string, string) {
		t.Helper()
		var out, errBuf bytes.Buffer
		code := lint.App{
			Version:      "v0.9.0",
			Packs:        allPacks,
			BuiltinTools: []string{"cue", "betterleaks"},
			ScanSecrets:  engine.ScanSecrets,
			Stdout:       &out,
			Stderr:       &errBuf,
		}.Run(args)
		return code, out.String(), errBuf.String()
	}

	// Version subcommand and flags all emit the configured build version.
	for _, args := range [][]string{{"version"}, {"--version"}, {"-v"}} {
		if code, out, errStr := runApp(args...); code != 0 || out != "plumb v0.9.0\n" || errStr != "" {
			t.Fatalf("%v: code=%d out=%q err=%q", args, code, out, errStr)
		}
	}

	// Missing command, unknown commands, flag edge cases, completion/help misuse,
	// missing --harness, extra hook stop args, and empty --branch all fail closed (exit 2).
	tmp := t.TempDir()
	cleanMise := filepath.Join(tmp, "mise.toml")
	writeHookFile(t, cleanMise, "[vars]\ndata_dir = \"{{ config_root }}/data\"\n")

	for _, tc := range []struct {
		args    []string
		wantErr string
	}{
		{nil, "Flags:"},
		{[]string{}, "Usage:"},
		{[]string{""}, `unknown command "" for "plumb"`},
		{[]string{"--"}, "Usage:"},
		{[]string{"--", "bogus"}, `unknown command "bogus" for "plumb"`},
		{[]string{"--version=false"}, "Usage:"},
		{[]string{"--help=false"}, "Usage:"},
		{[]string{"-v", "bogus"}, `unknown command "bogus" for "plumb"`},
		{[]string{"--version", "audit"}, "unknown flag: --version"},
		{[]string{"--version", "foo", "bar"}, `unknown command "foo" for "plumb"`},
		{[]string{"bogus"}, `unknown command "bogus"`},
		{[]string{"hook"}, "Usage:"},
		{[]string{"hook", "bogus"}, `unknown command "bogus" for "plumb hook"`},
		{[]string{"hook", "--", "stop"}, `unknown command "stop" for "plumb hook"`},
		{[]string{"hook", "stop"}, `required flag(s) "harness" not set`},
		{[]string{"hook", "stop", "--harness", "codex", "extra"}, `unknown command "extra" for "plumb hook stop"`},
		{[]string{"completion"}, "Usage:"},
		{[]string{"completion", "bogus"}, `unknown command "bogus" for "plumb completion"`},
		{[]string{"help", "bogus"}, `unknown command "bogus" for "plumb"`},
		{[]string{"help", "hook", "bogus"}, `unknown help topic "hook bogus"`},
		{[]string{"help", "check", "extra"}, `unknown help topic "check extra"`},
		{[]string{"help", ""}, `unknown help topic ""`},
		{[]string{"check", "--branch", "", cleanMise}, "--branch requires a non-empty base ref"},
		{[]string{"check", "--branch", ""}, "--branch requires a non-empty base ref"},
	} {
		if code, out, errStr := runApp(tc.args...); code != 2 || out != "" || !strings.Contains(errStr, tc.wantErr) {
			t.Fatalf("%v: want exit 2 containing %q, got code=%d out=%q err=%q", tc.args, tc.wantErr, code, out, errStr)
		}
	}

	// Valid completion subcommand succeeds on stdout.
	if code, out, errStr := runApp("completion", "zsh"); code != 0 || !strings.Contains(out, "#compdef plumb") || errStr != "" {
		t.Fatalf("completion zsh failed: code=%d len=%d err=%q", code, len(out), errStr)
	}

	// Help on root, subcommands, and via `help` writes to stdout, exits 0,
	// and never advertises a spurious `[flags]` usage line on subcommand containers.
	for _, args := range [][]string{
		{"--help"}, {"-h"}, {"help"}, {"help", "check"}, {"help", "hook"}, {"help", "hook", "stop"},
		{"hook", "--help"}, {"completion", "--help"}, {"doctor", "--help"},
	} {
		code, out, errStr := runApp(args...)
		if code != 0 || !strings.Contains(out, "Usage:") || errStr != "" {
			t.Fatalf("%v: code=%d out=%q err=%q", args, code, out, errStr)
		}
		for _, forbid := range []string{"plumb [flags]", "plumb hook [flags]", "plumb completion [flags]"} {
			if strings.Contains(out, forbid) {
				t.Errorf("%v unexpectedly advertised %q:\n%s", args, forbid, out)
			}
		}
	}

	// Flags placed after positional paths and `--` flag terminators work normally.
	if code, out, errStr := runApp("check", cleanMise, "--json"); code != 0 || strings.TrimSpace(out) != "[]" || errStr != "" {
		t.Fatalf("flags after path in check failed: code=%d out=%q err=%q", code, out, errStr)
	}
	if code, out, errStr := runApp("mise", tmp, "--json"); code != 0 || strings.TrimSpace(out) != "[]" || errStr != "" {
		t.Fatalf("flags after path in pack command failed: code=%d out=%q err=%q", code, out, errStr)
	}
	dashFile := filepath.Join(tmp, "-weird.txt")
	writeHookFile(t, dashFile, "hello\n")
	t.Chdir(tmp)
	if code, out, errStr := runApp("check", "--json", "--", "-weird.txt"); code != 0 || strings.TrimSpace(out) != "[]" || errStr != "" {
		t.Fatalf("check -- -weird.txt failed: code=%d out=%q err=%q", code, out, errStr)
	}

	// Nil I/O writers/reader on App do not panic.
	if code := (lint.App{Version: "v0.9.0", Packs: allPacks}).Run([]string{"version"}); code != 0 {
		t.Fatalf("App with nil streams failed on version: code=%d", code)
	}

	// --usage-spec emits a complete Usage KDL specification for completions and docs.
	code, spec, errStr := runApp("--usage-spec")
	if code != 0 || errStr != "" {
		t.Fatalf("--usage-spec failed: code=%d err=%q", code, errStr)
	}
	for _, want := range []string{
		"name plumb",
		"bin plumb",
		`version "v0.9.0"`,
		"cmd audit",
		"cmd check",
		`arg "[file]…" required=#false var=#true`,
		"cmd hook subcommand_required=#true",
		`flag --harness help="Target harness protocol (codex, antigravity, claude)" required=#true`,
		"cmd doctor",
		`choice "python"`,
		"cmd taskfile",
	} {
		if !strings.Contains(spec, want) {
			t.Errorf("--usage-spec missing %q:\n%s", want, spec)
		}
	}
}

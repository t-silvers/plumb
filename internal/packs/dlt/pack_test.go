package dlt_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/t-silvers/plumb/internal/diag"
	"github.com/t-silvers/plumb/internal/packs/dlt"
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

func TestDLTCheckFileAndMonorepoRun(t *testing.T) {
	tmp := t.TempDir()
	comp := filepath.Join(tmp, "extract_load")
	cfg := writeFile(t, filepath.Join(comp, ".dlt", "config.toml"), `
[runtime]
dlthub_telemetry = true

[pipelines.bad__pipe]
destination_type = "duckdb"
dataset_name = "bad__pipe"
dev_mode = true
`)
	py := writeFile(t, filepath.Join(comp, "pipeline.py"), "import dlt\ndlt.pipeline('x', dev_mode=True)\n")

	pack := dlt.New()
	r := diag.NewReporter()
	err := pack.CheckFile(cfg, r)
	if err != nil || !r.HasErrors() {
		t.Fatalf("expected config findings, hasErr=%v err=%v out=%q", r.HasErrors(), err, r.String())
	}
	assertRulesAndHints(t, r)
	for _, want := range []string{"load", "dlthub_telemetry", "bad__pipe", "dev_mode"} {
		if !strings.Contains(r.String(), want) {
			t.Errorf("expected %q in CUE output:\n%s", want, r.String())
		}
	}
	for _, wantRule := range []string{
		"dlt/telemetry-disabled",
		"dlt/delete-completed-jobs",
		"dlt/pipeline-no-double-underscore",
		"dlt/no-committed-dev-mode",
		"dlt/duckdb-dataset-name-collision",
	} {
		if !hasRule(r, wantRule) {
			t.Errorf("expected rule %q in CUE diagnostics:\n%s", wantRule, r.String())
		}
	}

	r = diag.NewReporter()
	err = pack.CheckFile(py, r)
	if err != nil || !r.HasErrors() || !hasRule(r, "dlt-hardcoded-dev-mode") {
		t.Fatalf("expected ast-grep finding, hasErr=%v err=%v out=%q", r.HasErrors(), err, r.String())
	}
	assertRulesAndHints(t, r)

	// Monorepo root discovers extract_load/.dlt/config.toml
	r = diag.NewReporter()
	err = pack.Run([]string{"--no-secrets", tmp}, r, nil)
	if err != nil || !r.HasErrors() || !strings.Contains(r.String(), "bad__pipe") {
		t.Fatalf("monorepo scan missed subdir .dlt/config.toml: hasErr=%v err=%v out=%q", r.HasErrors(), err, r.String())
	}
	assertRulesAndHints(t, r)
}

func TestDLTMiseDevRefreshCheck(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	pack := dlt.New()

	// Inside a git monorepo, el/.dlt/config.toml checks repo-root mise.dev.toml.
	tmp := t.TempDir()
	if err := exec.Command("git", "init", "-q", tmp).Run(); err != nil {
		t.Fatal(err)
	}
	el := filepath.Join(tmp, "el")
	cfg := writeFile(t, filepath.Join(el, ".dlt", "config.toml"), "[runtime]\ndlthub_telemetry = false\n[load]\ndelete_completed_jobs = true\n[pipelines.alpha]\ndestination_type = \"duckdb\"\ndataset_name = \"raw\"\n[pipelines.beta]\ndestination_type = \"duckdb\"\ndataset_name = \"raw_b\"\n")
	devToml := writeFile(t, filepath.Join(tmp, "mise.dev.toml"), "[env]\nDLT_DATA_DIR = \"scratch\"\nPIPELINES__ALPHA__REFRESH = \"false\"\n")

	r := diag.NewReporter()
	err := pack.Run([]string{"--no-secrets", el}, r, nil)
	if err != nil || !r.HasErrors() || !strings.Contains(r.String(), "PIPELINES__ALPHA__REFRESH") || !strings.Contains(r.String(), "PIPELINES__BETA__REFRESH") {
		t.Fatalf("expected invalid/missing refresh findings for both pipelines: hasErr=%v err=%v out=%q", r.HasErrors(), err, r.String())
	}
	assertRulesAndHints(t, r)
	if !hasRule(r, "dlt/mise-dev-invalid-refresh") || !hasRule(r, "dlt/mise-dev-missing-refresh") {
		t.Fatalf("expected mise-dev refresh rule IDs:\n%s", r.String())
	}

	// CheckFile on mise.dev.toml also triggers the refresh check.
	r = diag.NewReporter()
	err = pack.CheckFile(devToml, r)
	if err != nil || !r.HasErrors() || !strings.Contains(r.String(), "PIPELINES__ALPHA__REFRESH") {
		t.Fatalf("CheckFile(mise.dev.toml) expected refresh finding: hasErr=%v err=%v out=%q", r.HasErrors(), err, r.String())
	}

	// CheckFile on .dlt/config.toml also triggers the refresh check.
	r = diag.NewReporter()
	err = pack.CheckFile(cfg, r)
	if err != nil || !r.HasErrors() || !strings.Contains(r.String(), "PIPELINES__BETA__REFRESH") {
		t.Fatalf("CheckFile(.dlt/config.toml) expected refresh finding: hasErr=%v err=%v out=%q", r.HasErrors(), err, r.String())
	}

	// Valid refresh modes for every declared pipeline pass cleanly.
	writeFile(t, devToml, "[env]\nDLT_DATA_DIR = \"scratch\"\nPIPELINES__ALPHA__REFRESH = \"drop_sources\"\nPIPELINES__BETA__REFRESH = \"drop_data\"\n")
	r = diag.NewReporter()
	err = pack.Run([]string{"--no-secrets", el}, r, nil)
	if err != nil || r.HasErrors() {
		t.Fatalf("expected clean run once all pipelines have valid refresh: hasErr=%v err=%v out=%q", r.HasErrors(), err, r.String())
	}

	// Outside a git repo, scanning a child directory must NOT escape into an unrelated parent mise.dev.toml.
	parent := t.TempDir()
	child := filepath.Join(parent, "child")
	writeFile(t, filepath.Join(child, ".dlt", "config.toml"), "[runtime]\ndlthub_telemetry = false\n[load]\ndelete_completed_jobs = true\n")
	writeFile(t, filepath.Join(parent, "mise.dev.toml"), "[env]\nDLT_DATA_DIR = \"scratch\"\n")
	r = diag.NewReporter()
	if err := pack.Run([]string{"--no-secrets", child}, r, nil); err != nil || r.HasErrors() {
		t.Fatalf("should not escape target boundary into parent mise.dev.toml: hasErr=%v err=%v out=%q", r.HasErrors(), err, r.String())
	}

	// Embedded .dlt (no [pipelines.*]) next to a non-dlt mise.dev.toml (no DLT_* vars) must not false-positive.
	nonDLTDev := t.TempDir()
	writeFile(t, filepath.Join(nonDLTDev, ".dlt", "config.toml"), "[runtime]\ndlthub_telemetry = false\n[load]\ndelete_completed_jobs = true\n")
	writeFile(t, filepath.Join(nonDLTDev, "mise.dev.toml"), "[env]\nDBT_TARGET = \"dev\"\n")
	r = diag.NewReporter()
	if err := pack.Run([]string{"--no-secrets", nonDLTDev}, r, nil); err != nil || r.HasErrors() {
		t.Fatalf("non-dlt mise.dev.toml should not trigger refresh error: hasErr=%v err=%v out=%q", r.HasErrors(), err, r.String())
	}

	// Single-file `plumb dlt <file>` must validate .dlt/config.toml and mise.dev.toml (never silent exit 0).
	badCfg := writeFile(t, filepath.Join(t.TempDir(), ".dlt", "config.toml"), "[runtime]\ndlthub_telemetry = true\n")
	r = diag.NewReporter()
	if err := pack.Run([]string{"--no-secrets", badCfg}, r, nil); err != nil || !r.HasErrors() || !strings.Contains(r.String(), "dlthub_telemetry") {
		t.Fatalf("single-file dlt run should validate .dlt/config.toml: hasErr=%v err=%v out=%q", r.HasErrors(), err, r.String())
	}
	assertRulesAndHints(t, r)

	// Missing [runtime] completely still resolves to dlt/telemetry-disabled.
	emptyCfg := writeFile(t, filepath.Join(t.TempDir(), ".dlt", "config.toml"), "[load]\ndelete_completed_jobs = true\n")
	r = diag.NewReporter()
	if err := pack.CheckFile(emptyCfg, r); err != nil || !r.HasErrors() || !hasRule(r, "dlt/telemetry-disabled") {
		t.Fatalf("missing [runtime] should emit dlt/telemetry-disabled: hasErr=%v err=%v out=%q", r.HasErrors(), err, r.String())
	}
	assertRulesAndHints(t, r)

	badDevDir := t.TempDir()
	writeFile(t, filepath.Join(badDevDir, ".dlt", "config.toml"), "[runtime]\ndlthub_telemetry = false\n[load]\ndelete_completed_jobs = true\n")
	badDev := writeFile(t, filepath.Join(badDevDir, "mise.dev.toml"), "[env]\nDLT_DATA_DIR = \"scratch\"\nPIPELINES__A__REFRESH = \"drop_sources\"\nPIPELINES__B__REFRESH = \"bogus\"\n")
	r = diag.NewReporter()
	if err := pack.Run([]string{"--no-secrets", badDev}, r, nil); err != nil || !r.HasErrors() || !strings.Contains(r.String(), "PIPELINES__B__REFRESH") {
		t.Fatalf("single-file dlt run should flag invalid second refresh key: hasErr=%v err=%v out=%q", r.HasErrors(), err, r.String())
	}
	assertRulesAndHints(t, r)

	malformedDev := writeFile(t, filepath.Join(badDevDir, "mise.dev.toml"), "[env\nbroken = \n")
	r = diag.NewReporter()
	if err := pack.Run([]string{"--no-secrets", malformedDev}, r, nil); err != nil || !r.HasErrors() || !hasRule(r, "dlt/mise-dev-invalid-toml") {
		t.Fatalf("malformed mise.dev.toml should report parse error: hasErr=%v err=%v out=%q", r.HasErrors(), err, r.String())
	}
	assertRulesAndHints(t, r)

	// Overlapping key "PIPELINES__REFRESH" (empty pipeline name) must be flagged invalid.
	overlapDev := writeFile(t, filepath.Join(badDevDir, "mise.dev.toml"), "[env]\nPIPELINES__REFRESH = \"drop_sources\"\n")
	r = diag.NewReporter()
	if err := pack.Run([]string{"--no-secrets", overlapDev}, r, nil); err != nil || !r.HasErrors() || !strings.Contains(r.String(), "PIPELINES__REFRESH") {
		t.Fatalf("overlapping PIPELINES__REFRESH key should be flagged invalid: hasErr=%v err=%v out=%q", r.HasErrors(), err, r.String())
	}
}

func TestDLTMissingConfigAndImportFallback(t *testing.T) {
	tmp := t.TempDir()
	py := writeFile(t, filepath.Join(tmp, "warehouse.py"), "import dlt\ndlt.pipeline('x', dev_mode=True)\n")

	pack := dlt.New()
	// Hook mode still runs AST rules when a file imports dlt without .dlt/config.toml.
	r := diag.NewReporter()
	err := pack.CheckFile(py, r)
	if err != nil || !r.HasErrors() || !hasRule(r, "dlt-hardcoded-dev-mode") {
		t.Fatalf("expected AST hit via import dlt fallback: hasErr=%v err=%v out=%q", r.HasErrors(), err, r.String())
	}

	// Non-dlt Python file outside a .dlt project is skipped.
	other := writeFile(t, filepath.Join(tmp, "other.py"), "x = dict(dev_mode=True)\n")
	r = diag.NewReporter()
	err = pack.CheckFile(other, r)
	if err != nil || r.HasErrors() {
		t.Fatalf("expected non-dlt file to be skipped: hasErr=%v err=%v out=%q", r.HasErrors(), err, r.String())
	}

	// Full pack run flags missing .dlt/config.toml AND still runs AST checks on Python files.
	r = diag.NewReporter()
	err = pack.Run([]string{"--no-secrets", tmp}, r, nil)
	if err != nil || !r.HasErrors() || !hasRule(r, "dlt/missing-config") || !hasRule(r, "dlt-hardcoded-dev-mode") {
		t.Fatalf("expected missing .dlt/config.toml AND AST findings: hasErr=%v err=%v out=%q", r.HasErrors(), err, r.String())
	}
	assertRulesAndHints(t, r)

	// Flags placed after a positional path fail closed instead of silently dropping.
	r = diag.NewReporter()
	if err := pack.Run([]string{tmp, "--pipelines-dir", tmp}, r, nil); err == nil {
		t.Fatal("expected error when flags follow positional target path")
	}
}

func TestDLTRuntimeSchemaStateAndGC(t *testing.T) {
	tmp := t.TempDir()
	writeFile(t, filepath.Join(tmp, ".dlt", "config.toml"), "[runtime]\ndlthub_telemetry = false\n[load]\ndelete_completed_jobs = true\n")
	pdir := filepath.Join(tmp, "pipelines", "demo")
	writeFile(t, filepath.Join(pdir, "load", "new", "pkg1"), "stuck")
	writeFile(t, filepath.Join(pdir, "load", "loaded", "pkg0", "completed_jobs", "a.parquet"), strings.Repeat("x", 64))
	writeFile(t, filepath.Join(pdir, "normalize", "extracted", "orphan.jsonl"), strings.Repeat("y", 32))
	writeFile(t, filepath.Join(pdir, "schemas", "demo.schema.json"), `{
  "tables": {
    "_dlt_loads": {"columns": {"x__v_text": {}}},
    "events": {
      "columns": {"gene__v_1": {}, "score__v_double": {}}
    },
    "keyless_merge": {
      "write_disposition": {"disposition": "merge", "strategy": "upsert"},
      "columns": {"id": {"data_type": "bigint"}}
    },
    "ok_merge": {
      "write_disposition": "merge",
      "columns": {"id": {"primary_key": true}}
    }
  }
}`)
	writeFile(t, filepath.Join(pdir, "state.json"), `{"_local": {"_dev_mode": true}, "pipeline_name": "pilot_source", "dataset_name": "pilot_source", "destination_type": "dlt.destinations.duckdb"}`)
	writeFile(t, filepath.Join(tmp, "pipelines", "devpipe", "state.json"), `{"dataset_name": "raw_20261209120000"}`)

	r := diag.NewReporter()
	t.Setenv("DLT_DATA_DIR", tmp)
	err := dlt.New().Run([]string{"--no-secrets", tmp}, r, nil)
	if err != nil || !r.HasErrors() {
		t.Fatalf("expected runtime findings via DLT_DATA_DIR: hasErr=%v err=%v out=%q", r.HasErrors(), err, r.String())
	}
	assertRulesAndHints(t, r)
	for _, want := range []string{"pending load package", "retained payloads", "orphaned files", "score__v_double", "_merge_requires_key", "raw_20261209120000", "pilot_source"} {
		if !strings.Contains(r.String(), want) {
			t.Errorf("missing %q in output:\n%s", want, r.String())
		}
	}
	for _, wantRule := range []string{
		"dlt/gc-pending-load",
		"dlt/gc-retained-payloads",
		"dlt/gc-orphaned-extracted",
		"dlt/variant-column-drift",
		"dlt/merge-requires-key",
		"dlt/dev-mode-timestamped-dataset",
		"dlt/duckdb-dataset-name-collision",
		"dlt/state-dev-mode-active",
	} {
		if !hasRule(r, wantRule) {
			t.Errorf("missing rule %q in runtime output:\n%s", wantRule, r.String())
		}
	}
}

func TestDLTDuckDBDevSchemas(t *testing.T) {
	if _, err := exec.LookPath("duckdb"); err != nil {
		t.Skip("duckdb CLI not installed")
	}
	tmp := t.TempDir()
	writeFile(t, filepath.Join(tmp, ".dlt", "config.toml"), "[runtime]\ndlthub_telemetry = false\n[load]\ndelete_completed_jobs = true\n")
	db := filepath.Join(tmp, "dev.duckdb")
	if out, err := exec.Command("duckdb", db, "CREATE SCHEMA raw_20261209120000; CREATE SCHEMA raw_20261209120500;").CombinedOutput(); err != nil {
		t.Fatalf("duckdb setup: %v (%s)", err, out)
	}
	r := diag.NewReporter()
	err := dlt.New().Run([]string{"--no-secrets", "--duckdb", db, tmp}, r, nil)
	if err != nil || !r.HasErrors() || !hasRule(r, "dlt/duckdb-dev-schemas") {
		t.Fatalf("expected duckdb dev schema finding: hasErr=%v err=%v out=%q", r.HasErrors(), err, r.String())
	}
	assertRulesAndHints(t, r)
}

func TestDLTPipelineOverridesOnlyWhenConfigDeclaresPipelines(t *testing.T) {
	pack := dlt.New()

	// Embedded pipeline: .dlt/config.toml has only global defaults (no [pipelines.<name>]).
	embedded := t.TempDir()
	writeFile(t, filepath.Join(embedded, ".dlt", "config.toml"), "[runtime]\ndlthub_telemetry = false\n[load]\ndelete_completed_jobs = true\n")
	embPy := writeFile(t, filepath.Join(embedded, "warehouse.py"), "import dlt\np = dlt.pipeline('promote', destination='duckdb', dataset_name='mart', pipelines_dir='/tmp/p')\n")

	r := diag.NewReporter()
	err := pack.Run([]string{"--no-secrets", embedded}, r, nil)
	if err != nil || r.HasErrors() || len(r.Diagnostics()) != 0 {
		t.Fatalf("expected zero override warning without [pipelines.<name>]: hasErr=%v err=%v out=%q", r.HasErrors(), err, r.String())
	}
	r = diag.NewReporter()
	if err := pack.CheckFile(embPy, r); err != nil || r.HasErrors() || len(r.Diagnostics()) != 0 {
		t.Fatalf("CheckFile should skip override warning without [pipelines.<name>]: hasErr=%v err=%v out=%q", r.HasErrors(), err, r.String())
	}

	// Config-driven project: .dlt/config.toml declares [pipelines.promote], so Python override emits Advisory (non-blocking).
	conflicting := t.TempDir()
	writeFile(t, filepath.Join(conflicting, ".dlt", "config.toml"), "[runtime]\ndlthub_telemetry = false\n[load]\ndelete_completed_jobs = true\n[pipelines.promote]\ndestination_type = 'duckdb'\ndataset_name = 'mart'\n")
	confPy := writeFile(t, filepath.Join(conflicting, "warehouse.py"), "import dlt\np = dlt.pipeline('promote', destination='duckdb', dataset_name='mart')\n")

	r = diag.NewReporter()
	if err := pack.Run([]string{"--no-secrets", conflicting}, r, nil); err != nil || r.HasErrors() || !hasRule(r, "dlt-pipeline-overrides-config") {
		t.Fatalf("expected advisory override warning when [pipelines.<name>] is declared: hasErr=%v err=%v out=%q", r.HasErrors(), err, r.String())
	}
	assertRulesAndHints(t, r)
	if r.Diagnostics()[0].Severity != diag.SeverityAdvisory {
		t.Fatalf("expected SeverityAdvisory for dlt-pipeline-overrides-config, got %+v", r.Diagnostics()[0])
	}

	r = diag.NewReporter()
	if err := pack.CheckFile(confPy, r); err != nil || r.HasErrors() || !hasRule(r, "dlt-pipeline-overrides-config") {
		t.Fatalf("CheckFile expected advisory override warning when [pipelines.<name>] is declared: hasErr=%v err=%v out=%q", r.HasErrors(), err, r.String())
	}
	assertRulesAndHints(t, r)
}

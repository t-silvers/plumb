package dbt_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/t-silvers/plumb/internal/diag"
	"github.com/t-silvers/plumb/internal/engine"
	"github.com/t-silvers/plumb/internal/lint"
	"github.com/t-silvers/plumb/internal/packs/dbt"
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

func TestDBTProfilesPortabilityAndDuckLakePersistence(t *testing.T) {
	tmp := t.TempDir()
	pack := dbt.Pack

	// Non-DuckDB profiles (no `path:` field) + top-level `config:` must pass cleanly.
	nonDuckDB := writeFile(t, filepath.Join(tmp, "pg", "profiles.yml"), `
config:
  send_anonymous_usage_stats: false
analytics:
  target: prod
  outputs:
    prod:
      type: postgres
      host: "{{ env_var('PG_HOST') }}"
      port: 5432
      dbname: warehouse
`)
	r := diag.NewReporter()
	if err := pack.CheckFiles([]string{nonDuckDB}, lint.DiffContext{}, r); err != nil || r.HasErrors() {
		t.Fatalf("expected clean non-DuckDB profiles.yml with top-level config, hasErr=%v err=%v out=%q", r.HasErrors(), err, r.String())
	}

	// Clean DuckDB + DuckLake + MotherDuck profile.
	good := writeFile(t, filepath.Join(tmp, "good", "profiles.yml"), `
demo:
  target: lake
  outputs:
    dev:
      type: duckdb
      path: "{{ env_var('DBT_DUCKDB_PATH') }}"
      settings:
        temp_directory: "{{ env_var('TMPDIR', '/tmp') }}"
    lake:
      type: duckdb
      path: ":memory:"
      database: my_lake
      attach:
        - path: "ducklake:{{ env_var('DUCKLAKE_CATALOG') }}"
          alias: my_lake
          options:
            data_path: "{{ env_var('DUCKLAKE_STORAGE_DIR') }}"
    motherduck:
      type: duckdb
      path: "md:{{ env_var('MOTHERDUCK_DB', 'main') }}"
    remote:
      type: duckdb
      path: ":memory:"
      external_root: "s3://my-bucket/scratch/lake"
      settings:
        temp_directory: "https://example.com/home/page"
    nullable_blocks:
      type: duckdb
      path:
      attach:
      settings:
      config_options:
`)
	r = diag.NewReporter()
	if err := pack.CheckFiles([]string{good}, lint.DiffContext{}, r); err != nil || r.HasErrors() {
		t.Fatalf("expected clean profiles.yml, hasErr=%v err=%v out=%q", r.HasErrors(), err, r.String())
	}

	// Each bad variant must fail with CUE findings carrying expected rule IDs and actionable hints.
	badCases := []struct {
		name     string
		yaml     string
		want     string
		wantRule string
	}{
		{
			name:     "host-path-direct",
			yaml:     "demo:\n  target: dev\n  outputs:\n    dev:\n      type: duckdb\n      path: /Users/alice/warehouse.duckdb\n",
			want:     "/Users/alice",
			wantRule: "dbt/portable-path",
		},
		{
			name:     "host-path-in-ducklake-uri",
			yaml:     "demo:\n  target: lake\n  outputs:\n    lake:\n      type: duckdb\n      path: \":memory:\"\n      database: lake\n      attach:\n        - path: \"ducklake:/Users/alice/cat.duckdb\"\n",
			want:     "/Users/alice",
			wantRule: "dbt/portable-path",
		},
		{
			name:     "host-path-in-env-var-default",
			yaml:     "demo:\n  target: dev\n  outputs:\n    dev:\n      type: duckdb\n      path: \"{{ env_var('DBT_DUCKDB_PATH', '/Users/alice/dev.duckdb') }}\"\n",
			want:     "/Users/alice",
			wantRule: "dbt/portable-path",
		},
		{
			name:     "host-path-in-attach-data-path",
			yaml:     "demo:\n  target: lake\n  outputs:\n    lake:\n      type: duckdb\n      path: \":memory:\"\n      database: lake\n      attach:\n        - path: \"ducklake:{{ env_var('CAT') }}\"\n          options:\n            data_path: /Users/alice/storage\n",
			want:     "/Users/alice",
			wantRule: "dbt/portable-path",
		},
		{
			name:     "host-path-in-external-root-and-settings",
			yaml:     "demo:\n  target: dev\n  outputs:\n    dev:\n      type: duckdb\n      path: \":memory:\"\n      external_root: /Volumes/ExternalDisk/ext\n      settings:\n        extension_directory: /home/bob/ext\n",
			want:     "/Volumes/ExternalDisk",
			wantRule: "dbt/portable-path",
		},
		{
			name:     "ducklake-omitted-path-missing-database",
			yaml:     "demo:\n  target: lake\n  outputs:\n    lake:\n      type: duckdb\n      attach:\n        - path: \"ducklake:{{ env_var('CAT') }}\"\n",
			want:     "database",
			wantRule: "dbt/ducklake-database",
		},
		{
			name:     "ducklake-type-field-missing-database",
			yaml:     "demo:\n  target: lake\n  outputs:\n    lake:\n      type: duckdb\n      path: \":memory:\"\n      attach:\n        - path: \"{{ env_var('CAT') }}\"\n          type: ducklake\n",
			want:     "database",
			wantRule: "dbt/ducklake-database",
		},
		{
			name:     "ducklake-is-ducklake-bool-missing-database",
			yaml:     "demo:\n  target: lake\n  outputs:\n    lake:\n      type: duckdb\n      path: \":memory:\"\n      attach:\n        - path: \"{{ env_var('CAT') }}\"\n          is_ducklake: true\n",
			want:     "database",
			wantRule: "dbt/ducklake-database",
		},
		{
			name:     "ducklake-options-type-missing-database",
			yaml:     "demo:\n  target: lake\n  outputs:\n    lake:\n      type: duckdb\n      path: \":memory:\"\n      attach:\n        - path: \"{{ env_var('CAT') }}\"\n          options:\n            type: ducklake\n",
			want:     "database",
			wantRule: "dbt/ducklake-database",
		},
		{
			name:     "ducklake-database-memory-rejected",
			yaml:     "demo:\n  target: lake\n  outputs:\n    lake:\n      type: duckdb\n      path: \":memory:\"\n      database: memory\n      attach:\n        - path: \"ducklake:{{ env_var('CAT') }}\"\n",
			want:     "memory",
			wantRule: "dbt/ducklake-database",
		},
		{
			name:     "ducklake-database-colon-memory-rejected",
			yaml:     "demo:\n  target: lake\n  outputs:\n    lake:\n      type: duckdb\n      path: \":memory:\"\n      database: \":memory:\"\n      attach:\n        - path: \"ducklake:{{ env_var('CAT') }}\"\n",
			want:     ":memory:",
			wantRule: "dbt/ducklake-database",
		},
		{
			name:     "host-path-file-uri-and-sqlite-uri",
			yaml:     "demo:\n  target: lake\n  outputs:\n    lake:\n      type: duckdb\n      path: \"file:///Users/alice/warehouse.duckdb\"\n      attach:\n        - path: \"ducklake:sqlite:///Users/alice/meta.sqlite\"\n",
			want:     "file:///Users/alice",
			wantRule: "dbt/portable-path",
		},
		{
			name:     "host-path-dsn-and-windows-drives",
			yaml:     "demo:\n  target: lake\n  outputs:\n    lake:\n      type: duckdb\n      path: \"C:/data/dev.duckdb\"\n      external_root: 'D:\\data\\ext'\n      config_options:\n        extension_directory: \"host=/Users/alice/ext\"\n",
			want:     "C:/data",
			wantRule: "dbt/portable-path",
		},
		{
			name:     "ducklake-uppercase-and-empty-path-missing-database",
			yaml:     "demo:\n  target: lake\n  outputs:\n    lake:\n      type: duckdb\n      path: \"\"\n      attach:\n        - path: \"DUCKLAKE:{{ env_var('CAT') }}\"\n",
			want:     "database",
			wantRule: "dbt/ducklake-database",
		},
		{
			name:     "options-uppercase-data-path",
			yaml:     "demo:\n  target: lake\n  outputs:\n    lake:\n      type: duckdb\n      path: \":memory:\"\n      database: lake\n      attach:\n        - path: \"ducklake:{{ env_var('CAT') }}\"\n          options:\n            DATA_PATH: /Users/alice/storage\n",
			want:     "/Users/alice/storage",
			wantRule: "dbt/portable-path",
		},
		{
			name:     "options-uppercase-type-missing-database",
			yaml:     "demo:\n  target: lake\n  outputs:\n    lake:\n      type: duckdb\n      path: \":memory:\"\n      attach:\n        - path: \"{{ env_var('CAT') }}\"\n          options:\n            TYPE: ducklake\n",
			want:     "database",
			wantRule: "dbt/ducklake-database",
		},
		{
			name:     "settings-secret-directory-host-path",
			yaml:     "demo:\n  target: dev\n  outputs:\n    dev:\n      type: duckdb\n      path: \":memory:\"\n      settings:\n        secret_directory: /Users/alice/secrets\n",
			want:     "/Users/alice/secrets",
			wantRule: "dbt/portable-path",
		},
		{
			name:     "null-path-with-ducklake-missing-database",
			yaml:     "demo:\n  target: lake\n  outputs:\n    lake:\n      type: duckdb\n      path:\n      attach:\n        - path: \"ducklake:{{ env_var('CAT') }}\"\n",
			want:     "database",
			wantRule: "dbt/ducklake-database",
		},
		{
			name:     "empty-target-rejected",
			yaml:     "demo:\n  target: \"\"\n  outputs:\n    dev:\n      type: duckdb\n",
			want:     "target",
			wantRule: "dbt/profile-target",
		},
		{
			name:     "missing-outputs-rejected",
			yaml:     "demo:\n  target: dev\n",
			want:     "outputs",
			wantRule: "dbt/profile-outputs",
		},
		{
			name:     "missing-attach-path-rejected",
			yaml:     "demo:\n  target: lake\n  outputs:\n    lake:\n      type: duckdb\n      path: \"lake.duckdb\"\n      attach:\n        - type: ducklake\n",
			want:     "path",
			wantRule: "dbt/attach-path-required",
		},
	}

	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			p := writeFile(t, filepath.Join(tmp, tc.name, "profiles.yml"), tc.yaml)
			r := diag.NewReporter()
			err := pack.CheckFiles([]string{p}, lint.DiffContext{}, r)
			if err != nil || !r.HasErrors() || !strings.Contains(r.String(), tc.want) {
				t.Fatalf("expected finding containing %q: hasErr=%v err=%v out=%q", tc.want, r.HasErrors(), err, r.String())
			}
			assertRulesAndHints(t, r)
			if !hasRule(r, tc.wantRule) {
				t.Fatalf("expected rule %q, got diagnostics:\n%s", tc.wantRule, r.String())
			}
			for _, d := range r.Diagnostics() {
				if d.RuleID == "dbt/profile-schema" {
					t.Errorf("unexpected generic dbt/profile-schema fallback alongside %s:\n%s", tc.wantRule, r.String())
				}
			}
		})
	}

	// Single host-local path violation emits strictly one dbt/portable-path diagnostic with YAML line > 0.
	single := writeFile(t, filepath.Join(tmp, "single-line-check", "profiles.yml"), "demo:\n  target: dev\n  outputs:\n    dev:\n      type: duckdb\n      path: /Users/alice/warehouse.duckdb\n")
	r = diag.NewReporter()
	if err := pack.CheckFiles([]string{single}, lint.DiffContext{}, r); err != nil || len(r.Diagnostics()) != 1 || r.Diagnostics()[0].RuleID != "dbt/portable-path" || r.Diagnostics()[0].Line != 6 {
		t.Fatalf("expected single line-6 dbt/portable-path diagnostic, got err=%v diags=%+v", err, r.Diagnostics())
	}
}

func TestDBTDiscoveryAndGitignoreInSubdir(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	tmp := t.TempDir()
	if err := exec.Command("git", "init", "-q", tmp).Run(); err != nil {
		t.Fatal(err)
	}
	tx := filepath.Join(tmp, "transform")
	writeFile(t, filepath.Join(tx, "dbt_project.yml"), "name: demo\n")
	// Non-root profiles.yml under .dbt/ must still be discovered and validated.
	writeFile(t, filepath.Join(tmp, ".dbt", "profiles.yml"), "demo:\n  target: dev\n  outputs:\n    dev:\n      type: duckdb\n      path: /Users/alice/dev.duckdb\n")

	pack := dbt.Pack
	r := diag.NewReporter()
	err := pack.RunTargets([]string{tmp}, lint.DirOptions{}, r)
	if err != nil || !r.HasErrors() || !strings.Contains(r.String(), "/Users/alice") || !strings.Contains(r.String(), "target/") {
		t.Fatalf("expected .dbt/profiles.yml + gitignore findings: hasErr=%v err=%v out=%q", r.HasErrors(), err, r.String())
	}
	assertRulesAndHints(t, r)
	if !hasRule(r, "dbt/portable-path") || !hasRule(r, "dbt/artifacts-gitignore") {
		t.Fatalf("expected dbt/portable-path and dbt/artifacts-gitignore, got:\n%s", r.String())
	}

	// Fix profiles.yml and gitignore properly.
	writeFile(t, filepath.Join(tmp, ".dbt", "profiles.yml"), "demo:\n  target: dev\n  outputs:\n    dev:\n      type: duckdb\n      path: \"{{ env_var('DBT_DUCKDB_PATH') }}\"\n")
	writeFile(t, filepath.Join(tmp, ".gitignore"), "/transform/target/\n/transform/logs/\n/transform/dbt_packages/\n")
	r = diag.NewReporter()
	err = pack.RunTargets([]string{tmp}, lint.DirOptions{}, r)
	if err != nil || r.HasErrors() {
		t.Fatalf("expected clean run once artifacts are gitignored: hasErr=%v err=%v out=%q", r.HasErrors(), err, r.String())
	}
}

func TestDBTSecretScanOnFileAndProjectModels(t *testing.T) {
	tmp := t.TempDir()
	fakePAT := "ghp_" + "aB3dE5fG7hI9jK1mN3pQ5rS7tU9vW1xY3zA5"
	prof := writeFile(t, filepath.Join(tmp, "profiles.yml"), "demo:\n  target: dev\n  outputs:\n    dev:\n      type: duckdb\n      path: \"{{ env_var('DBT_DUCKDB_PATH') }}\"\n      token: "+fakePAT+"\n")

	pack := dbt.Pack
	r := diag.NewReporter()
	err := pack.RunTargets([]string{prof}, lint.DirOptions{ScanSecrets: engine.ScanSecrets}, r)
	if err != nil || !r.HasErrors() || !strings.Contains(r.String(), "github-pat") {
		t.Fatalf("single-file dbt run should scan secrets: hasErr=%v err=%v out=%q", r.HasErrors(), err, r.String())
	}
	assertRulesAndHints(t, r)

	proj := t.TempDir()
	writeFile(t, filepath.Join(proj, "dbt_project.yml"), "name: demo\n")
	writeFile(t, filepath.Join(proj, "models", "leak.sql"), "-- token="+fakePAT+"\nSELECT 1\n")
	r = diag.NewReporter()
	err = pack.RunTargets([]string{proj}, lint.DirOptions{ScanSecrets: engine.ScanSecrets}, r)
	if err != nil || !r.HasErrors() || !strings.Contains(r.String(), "github-pat") {
		t.Fatalf("directory dbt run should scan models/ for secrets: hasErr=%v err=%v out=%q", r.HasErrors(), err, r.String())
	}
	assertRulesAndHints(t, r)
}

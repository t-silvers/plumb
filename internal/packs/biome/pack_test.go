package biome_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/t-silvers/plumb/internal/diag"
	"github.com/t-silvers/plumb/internal/lint"
	"github.com/t-silvers/plumb/internal/packs/biome"
)

func writeFile(t *testing.T, dir, rel, content string) string {
	t.Helper()
	p := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func rulesOf(r *diag.Reporter) []string {
	var out []string
	for _, d := range r.Diagnostics() {
		out = append(out, d.RuleID)
	}
	slices.Sort(out)
	return out
}

func TestBiomePack(t *testing.T) {
	pack := biome.Pack

	cases := []struct {
		name      string
		gitInit   bool
		files     map[string]string
		wantRules []string
		wantLines map[string]int
	}{
		{"absent", false, map[string]string{"README.md": "# empty\n"}, nil, nil},
		{"allowlist", false, map[string]string{
			"biome.json": `{"files":{"includes":["Taskfile.yml","biome.json",".github/**/*.yml"]}}`,
		}, nil, nil},
		{"vcs-ignore-and-missing-includes", false, map[string]string{
			"biome.jsonc": "{\n  // comment\n  \"vcs\": {\"useIgnoreFile\": true,},\n}\n",
		}, []string{"biome/includes-required", "biome/no-vcs-ignore"}, map[string]int{"biome/no-vcs-ignore": 3}},
		{"broad-committed-openspec-store", true, map[string]string{
			"openspec/config.yaml": "schema: spec-driven\n",
			"biome.json":           `{"files":{"includes":["**","!!.agents","!!openspec/changes/archive"]}}`,
		}, nil, nil},
		{"broad-missing-contextual-exclusions", true, map[string]string{
			".gitignore":           "openspec/\n",
			"openspec/config.yaml": "schema: spec-driven\n",
			".beads/issues.jsonl":  "",
			"biome.jsonc":          "{\n  /* broad */\n  \"files\": {\"includes\": [\"**\",]},\n}\n",
		}, []string{"biome/exclude-agents", "biome/exclude-beads", "biome/exclude-openspec"}, nil},
		{"broad-with-all-exclusions", true, map[string]string{
			".gitignore":           "openspec/\n",
			"openspec/config.yaml": "schema: spec-driven\n",
			".beads/issues.jsonl":  "",
			"biome.jsonc":          "{\"files\":{\"includes\":[\"**\",\"!!.agents\",\"!!.beads\",\"!!openspec\",]}}\n",
		}, nil, nil},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.gitInit {
				if out, err := exec.Command("git", "-C", dir, "init", "-q", "-b", "main").CombinedOutput(); err != nil {
					t.Fatalf("git init: %v (%s)", err, out)
				}
			}
			for rel, body := range tc.files {
				writeFile(t, dir, rel, body)
			}
			r := diag.NewReporter()
			if err := pack.RunTargets([]string{dir}, lint.DirOptions{}, r); err != nil {
				t.Fatalf("Run: %v", err)
			}
			if got := rulesOf(r); !slices.Equal(got, tc.wantRules) {
				t.Fatalf("got rules %v, want %v\n%s", got, tc.wantRules, r.String())
			}
			for _, d := range r.Diagnostics() {
				if wantLine, ok := tc.wantLines[d.RuleID]; ok && d.Line != wantLine {
					t.Errorf("%s: got line %d, want %d", d.RuleID, d.Line, wantLine)
				}
			}
		})
	}
}

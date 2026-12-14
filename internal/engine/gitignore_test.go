package engine_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/t-silvers/plumb/internal/engine"
)

func TestCheckGitignoredRejectsNegatedGlobalAndHandlesNonASCII(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	tmp := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", tmp}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, out)
		}
	}
	runGit("init", "-q")

	// Global excludesfile must NOT satisfy repo .gitignore requirement.
	globalIgnore := filepath.Join(t.TempDir(), ".gitignore")
	if err := os.WriteFile(globalIgnore, []byte("target/\nlogs/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit("config", "core.excludesfile", globalIgnore)

	missing, checked := engine.CheckGitignored(tmp, []string{"target/manifest.json", "logs/dbt.log"})
	if !checked || len(missing) != 2 {
		t.Fatalf("global excludesfile should not satisfy repo ignore: checked=%v missing=%v", checked, missing)
	}

	// Negated pattern must NOT be treated as ignored (git requires `target/*`
	// rather than `target/` before `!target/manifest.json` takes effect).
	if err := os.WriteFile(filepath.Join(tmp, ".gitignore"), []byte("target/*\n!target/manifest.json\nlogs/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	missing, checked = engine.CheckGitignored(tmp, []string{"target/manifest.json", "logs/dbt.log"})
	if !checked || len(missing) != 1 || missing[0] != "target/manifest.json" {
		t.Fatalf("negated rule should remain missing: checked=%v missing=%v", checked, missing)
	}

	// Proper repo .gitignore satisfies both.
	if err := os.WriteFile(filepath.Join(tmp, ".gitignore"), []byte("target/\nlogs/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	missing, checked = engine.CheckGitignored(tmp, []string{"target/manifest.json", "logs/dbt.log"})
	if !checked || len(missing) != 0 {
		t.Fatalf("expected all probes ignored: checked=%v missing=%v", checked, missing)
	}

	// Non-ASCII subdirectory .gitignore must not break under git core.quotepath=true.
	cafeSub := filepath.Join(tmp, "café", "dbt")
	if err := os.MkdirAll(cafeSub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "café", ".gitignore"), []byte("dbt_packages/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	missing, checked = engine.CheckGitignored(cafeSub, []string{"dbt_packages/pkg"})
	if !checked || len(missing) != 0 {
		t.Fatalf("non-ASCII subdir .gitignore should satisfy probe: checked=%v missing=%v", checked, missing)
	}
}

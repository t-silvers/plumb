package lint

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestRepoRelativeDirSegmentsSymlinkFallback(t *testing.T) {
	base := t.TempDir()
	realRepo := filepath.Join(base, ".outer", "real-repo")
	lockFile := filepath.Join(realRepo, ".mise", "locks", "tool", "pyproject.toml")
	rootFile := filepath.Join(realRepo, "pyproject.toml")
	outsideFile := filepath.Join(base, "other", "pyproject.toml")
	for _, p := range []string{lockFile, rootFile, outsideFile} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(""), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	linkRepo := filepath.Join(base, "repo-link")
	if err := os.Symlink(realRepo, linkRepo); err != nil {
		t.Fatal(err)
	}

	// Pair symlinked repoRoot with canonical paths (different lexical prefixes)
	// to exercise the canonicalPath fallback in repoRelativeDirSegments.
	got := repoRelativeDirSegments(linkRepo, []string{lockFile, rootFile, outsideFile})
	want := [][]string{
		{".mise", "locks", "tool"},
		nil,
		nil,
	}
	for i := range want {
		if !slices.Equal(got[i], want[i]) {
			t.Errorf("index %d: got %v, want %v", i, got[i], want[i])
		}
	}
}

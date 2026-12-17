package engine_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/t-silvers/plumb/internal/engine"
)

func TestWalkFilesPreservesEntriesAndErrors(t *testing.T) {
	root := filepath.Join(t.TempDir(), ".hidden")
	for _, file := range []string{"a", "b/c", "b/vendor/d", ".skip/e"} {
		path := filepath.Join(root, file)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink("b", link); err != nil {
		t.Fatal(err)
	}
	var got []string
	visit := func(path string, d fs.DirEntry) error {
		if d.IsDir() || (path == link && d.Type()&fs.ModeSymlink == 0) {
			t.Fatalf("unexpected entry: %v", d)
		}
		got = append(got, d.Name())
		return nil
	}
	if err := engine.WalkFiles(root, engine.HiddenOrGenerated, visit); err != nil || !slices.Equal(got, []string{"a", "c", "link"}) {
		t.Fatalf("walk: %v, %v", got, err)
	}
	if err := engine.WalkFiles(filepath.Join(root, "absent"), engine.HiddenOrGenerated, visit); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing root: %v", err)
	}
	stop := errors.New("visitor stopped")
	if err := engine.WalkFiles(root, engine.HiddenOrGenerated, func(string, fs.DirEntry) error { return stop }); err != stop {
		t.Fatalf("visitor error: %v", err)
	}
}

package engine

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// WalkFiles visits non-directory entries in lexical order. The caller chooses
// which subdirectories to prune. An explicitly targeted root is always visited.
func WalkFiles(root string, skip func(string) bool, visit func(string, fs.DirEntry) error) error {
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			return visit(path, d)
		}
		if path != root && skip(d.Name()) {
			return fs.SkipDir
		}
		return nil
	})
}

func HiddenOrGenerated(name string) bool {
	return strings.HasPrefix(name, ".") || IsSkippedDir(name)
}

func DirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func FileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// CanonicalPath resolves symlinks for identity comparisons, falling back to
// lexical cleanup when a path cannot be resolved.
func CanonicalPath(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return filepath.Clean(path)
}

// IsSkippedDir reports non-dot vendored or generated directories that pack walkers
// should skip so third-party packages and build outputs never cause false positives.
func IsSkippedDir(name string) bool {
	switch name {
	case "apm_modules", "node_modules", "vendor", "dist", "build", "__pycache__":
		return true
	}
	return false
}

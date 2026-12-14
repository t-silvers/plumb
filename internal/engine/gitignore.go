package engine

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// GitRepoRoot walks up from start to find the enclosing git root, or returns start.
func GitRepoRoot(start string) string {
	for dir := start; ; {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return start
		}
		dir = parent
	}
}

// IsWithinDir reports whether path equals root or lies beneath it.
func IsWithinDir(path, root string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && filepath.IsLocal(rel)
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

// CheckGitignored verifies that each probe path is ignored by a committed repo
// .gitignore (excluding negated rules and global user core.excludesfile).
// Returns (nil, false) when git is unavailable or dir is outside a git repo.
func CheckGitignored(dir string, probes []string) ([]string, bool) {
	if _, err := exec.LookPath("git"); err != nil {
		return nil, false
	}
	// -z with --stdin disables C-quoting of non-ASCII/space paths and emits 4
	// NUL-delimited fields per match: <source>\0<linenum>\0<pattern>\0<pathname>\0.
	cmd := exec.Command("git", "-C", dir, "check-ignore", "-z", "-v", "--no-index", "--stdin")
	cmd.Stdin = strings.NewReader(strings.Join(probes, "\x00") + "\x00")
	out, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); !ok || exitErr.ExitCode() != 1 {
			return nil, false // outside a git repository
		}
	}
	ignored := map[string]bool{}
	fields := bytes.Split(out, []byte{0})
	for i := 0; i+3 < len(fields); i += 4 {
		sourceFile := string(fields[i])
		pattern := string(fields[i+2])
		path := string(fields[i+3])
		// Repo .gitignore entries are relative paths; global core.excludesfile
		// emits an absolute path (or ~/...). Negated patterns (!...) un-ignore.
		if isRepoGitignore(sourceFile) && !strings.HasPrefix(pattern, "!") {
			ignored[path] = true
		}
	}
	var missing []string
	for _, p := range probes {
		if !ignored[p] {
			missing = append(missing, p)
		}
	}
	return missing, true
}

func isRepoGitignore(sourceFile string) bool {
	if sourceFile == "" || filepath.IsAbs(sourceFile) || strings.HasPrefix(sourceFile, "~") {
		return false
	}
	// Windows drive-letter paths (e.g. C:/... or C:\...) are also global.
	if len(sourceFile) >= 2 && sourceFile[1] == ':' {
		return false
	}
	return filepath.Base(sourceFile) == ".gitignore"
}

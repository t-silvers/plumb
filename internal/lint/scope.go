package lint

import (
	"bytes"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
)

func gitTopLevel(dir string) (string, error) {
	args := []string{"rev-parse", "--show-toplevel"}
	if dir != "" {
		args = append([]string{"-C", dir}, args...)
	}
	out, err := exec.Command("git", args...).Output()
	if err != nil {
		return "", fmt.Errorf("not inside a git repository")
	}
	return strings.TrimSpace(string(out)), nil
}

// branchFiles returns files added/copied/modified since the merge-base with baseRef
// along with the resolved DiffContext. Fails closed if baseRef cannot be resolved.
func branchFiles(baseRef string) ([]string, DiffContext, error) {
	top, err := gitTopLevel("")
	if err != nil {
		return nil, DiffContext{}, err
	}
	mb, err := exec.Command("git", "-C", top, "merge-base", "HEAD", baseRef).Output()
	if err != nil {
		return nil, DiffContext{}, fmt.Errorf("cannot resolve merge-base with %q", baseRef)
	}
	base := strings.TrimSpace(string(mb))
	files, err := gitNullPaths(top, "diff", "--name-only", "--diff-filter=ACM", "-z", base)
	if err != nil {
		return nil, DiffContext{}, err
	}
	return files, DiffContext{RepoRoot: top, BaseRef: base}, nil
}

// changedFiles returns uncommitted tracked modifications plus untracked non-ignored files in cwd.
func changedFiles() ([]string, DiffContext, error) {
	return changedFilesIn("")
}

// changedFilesIn returns uncommitted tracked modifications plus untracked non-ignored files in dir.
func changedFilesIn(dir string) ([]string, DiffContext, error) {
	top, err := gitTopLevel(dir)
	if err != nil {
		return nil, DiffContext{}, err
	}
	baseRef := "HEAD"
	tracked, err := gitNullPaths(top, "diff", "--name-only", "--diff-filter=ACM", "-z", "HEAD")
	if err != nil {
		// Unborn HEAD (no commits yet): fall back to staged files with no baseline ref.
		baseRef = ""
		tracked, err = gitNullPaths(top, "diff", "--cached", "--name-only", "--diff-filter=ACM", "-z")
		if err != nil {
			return nil, DiffContext{}, err
		}
	}
	untracked, err := gitNullPaths(top, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, DiffContext{}, err
	}
	seen := make(map[string]bool, len(tracked)+len(untracked))
	var out []string
	for _, p := range append(tracked, untracked...) {
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out, DiffContext{RepoRoot: top, BaseRef: baseRef}, nil
}

func gitNullPaths(top string, gitArgs ...string) ([]string, error) {
	args := append([]string{"-C", top}, gitArgs...)
	out, err := exec.Command("git", args...).Output()
	if err != nil {
		return nil, err
	}
	var paths []string
	for entry := range bytes.SplitSeq(out, []byte{0}) {
		if len(entry) > 0 {
			paths = append(paths, filepath.Join(top, string(entry)))
		}
	}
	return paths, nil
}

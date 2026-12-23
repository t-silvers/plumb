package lint

import (
	"fmt"
	"os"

	"github.com/t-silvers/plumb/internal/diag"
)

// ToolCheck describes an external CLI tool verified by `plumb doctor`.
type ToolCheck struct {
	Name        string
	VersionArg  string
	InstallHint string
	Optional    bool
}

// DiffContext holds the git baseline for diff-scoped runs (hook stop, --changed, --branch).
// Empty BaseRef means full-file mode (or unborn HEAD).
type DiffContext struct {
	RepoRoot string
	BaseRef  string
}

// Pack describes a framework's CLI surface and its two checking operations.
// File checks receive a whole batch so external tools can run once per ruleset.
// When SkipDir is set, diff-scoped file runs (hook stop, --changed, --branch)
// drop paths beneath matching repo-relative ancestor directories to stay aligned
// with CheckDir walks while leaving explicit file arguments unfiltered.
type Pack struct {
	Name, Summary string
	Tools         []ToolCheck
	Multiple      bool
	Secrets       bool
	SkipDir       func(string) bool
	CheckDir      func(string, DirOptions, *diag.Reporter) error
	CheckFiles    FileCheck
}

type FileCheck func([]string, DiffContext, *diag.Reporter) error

// EachFile adapts a validator that checks files independently, in caller order.
func EachFile(check func(string, *diag.Reporter) error) FileCheck {
	return func(paths []string, _ DiffContext, r *diag.Reporter) error {
		for _, path := range paths {
			if err := check(path, r); err != nil {
				return err
			}
		}
		return nil
	}
}

// Audit skips absent frameworks and leaves secrets to a single central pass.
// Direct commands can scan at a pack-specific point in directory validation.
type DirOptions struct {
	Audit                bool
	ScanSecrets          SecretScanner
	PipelinesDir, DuckDB string
}

// RunTargets processes direct pack arguments in order. Unlike check, a direct
// command accepts directories and treats a missing path as an invocation error.
func (p Pack) RunTargets(targets []string, opts DirOptions, r *diag.Reporter) error {
	if !p.Multiple && len(targets) > 1 {
		return fmt.Errorf("expected at most one target path (pass flags before the path): %v", targets)
	}
	if len(targets) == 0 {
		targets = []string{"."}
	}
	for _, path := range targets {
		info, err := os.Stat(path)
		if err != nil {
			return fmt.Errorf("path not found: %s", path)
		}
		if info.IsDir() {
			if err := p.CheckDir(path, opts, r); err != nil {
				return err
			}
			continue
		}
		if err := p.CheckFiles([]string{path}, DiffContext{}, r); err != nil {
			return err
		}
		if opts.ScanSecrets != nil {
			if err := opts.ScanSecrets(path, r); err != nil {
				return err
			}
		}
	}
	return nil
}

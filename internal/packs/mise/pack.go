package mise

import (
	_ "embed"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"

	"github.com/t-silvers/plumb/internal/diag"
	"github.com/t-silvers/plumb/internal/engine"
	"github.com/t-silvers/plumb/internal/lint"
)

//go:embed cue/config.cue
var configCUE string

var configRules = engine.NewCUESchema("mise-config.cue", configCUE)

var Pack = lint.Pack{
	Name:       "mise",
	Summary:    "Check committed mise*.toml configs",
	Multiple:   true,
	SkipDir:    engine.HiddenOrGenerated,
	CheckDir:   checkDir,
	CheckFiles: lint.EachFile(checkFile),
}

func checkDir(target string, opts lint.DirOptions, r *diag.Reporter) error {
	files, err := committedMiseFiles(target)
	if err != nil {
		return err
	}
	// Audit interleaves ignore findings with validation. Direct runs report them last.
	seen := map[string]bool{}
	var dirs []string
	for _, f := range files {
		if err := configRules.Validate(f, r); err != nil {
			return err
		}
		dir := filepath.Dir(f)
		if !seen[dir] {
			seen[dir] = true
			if opts.Audit {
				checkLocalGitignore(dir, r)
			} else {
				dirs = append(dirs, dir)
			}
		}
	}
	for _, dir := range dirs {
		checkLocalGitignore(dir, r)
	}
	return nil
}

func checkFile(path string, r *diag.Reporter) error {
	if !isCommittedMiseFile(filepath.Base(path)) {
		return nil
	}
	return configRules.Validate(path, r)
}

func checkLocalGitignore(root string, r *diag.Reporter) {
	probes := []string{
		"mise.local.toml",
		"mise.dev.local.toml",
		"mise.prod.local.toml",
		"mise.inspect.local.toml",
	}
	missing, checked := engine.CheckGitignored(root, probes)
	if !checked || len(missing) == 0 {
		return
	}
	r.Emit(diag.Diagnostic{
		Path:    root,
		RuleID:  "mise/local-gitignore",
		Message: fmt.Sprintf("committed .gitignore does not ignore %s", strings.Join(missing, ", ")),
		Hint:    "Add 'mise.local.toml' and 'mise.*.local.toml' to the repository's committed .gitignore so local/dev/prod/inspect overrides are never committed.",
	})
}

func isCommittedMiseFile(name string) bool {
	if !strings.HasSuffix(name, ".toml") || strings.HasSuffix(name, ".local.toml") {
		return false
	}
	return strings.HasPrefix(name, "mise") || strings.HasPrefix(name, ".mise")
}

func committedMiseFiles(root string) ([]string, error) {
	var out []string
	err := engine.WalkFiles(root, engine.HiddenOrGenerated, func(p string, d fs.DirEntry) error {
		if isCommittedMiseFile(d.Name()) {
			out = append(out, p)
		}
		return nil
	})
	return out, err
}

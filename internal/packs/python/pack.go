package python

import (
	"embed"
	"io/fs"
	"path/filepath"
	"strings"

	"github.com/t-silvers/plumb/internal/diag"
	"github.com/t-silvers/plumb/internal/engine"
	"github.com/t-silvers/plumb/internal/lint"
)

//go:embed ast/*.yml
var astRulesFS embed.FS

//go:embed cue/habit_hooks.cue
var habitHooksCUE string

//go:embed cue/jscpd.cue
var jscpdCUE string

var (
	astRules        = engine.JoinEmbeddedYAML(astRulesFS, "ast")
	habitHooksRules = engine.NewCUESchema("python-habit-hooks.cue", habitHooksCUE)
	jscpdRules      = engine.NewCUESchema("python-jscpd.cue", jscpdCUE)
)

var Pack = lint.Pack{
	Name:    "python",
	Summary: "Check Python pyproject Ruff/ty hygiene, Habit Hooks/jscpd scoping, and AST footguns",
	Secrets: true,
	Tools: []lint.ToolCheck{
		{Name: "ast-grep", VersionArg: "--version", InstallHint: "mise use -g ast-grep"},
	},
	SkipDir:    skipDir,
	CheckDir:   checkDir,
	CheckFiles: checkFiles,
}

func checkFiles(paths []string, diff lint.DiffContext, r *diag.Reporter) error {
	var pyFiles []string
	for _, path := range paths {
		abs, err := filepath.Abs(path)
		if err != nil {
			return err
		}
		if filepath.Ext(abs) == ".py" {
			pyFiles = append(pyFiles, path)
		} else if err := checkConfig(path, abs, diff, r); err != nil {
			return err
		}
	}
	return engine.RunASTGrep(astRules, r, pyFiles...)
}

// Explicit paths match against their absolute location. Directory discovery
// uses the walker's path. Both keep the original spelling in diagnostics.
func checkConfig(path, matchPath string, diff lint.DiffContext, r *diag.Reporter) error {
	switch filepath.Base(matchPath) {
	case "pyproject.toml":
		abs, err := filepath.Abs(matchPath)
		if err != nil {
			return err
		}
		return checkPyprojectWithDiff(path, abs, diff, r)
	case "config.toml":
		if filepath.Base(filepath.Dir(matchPath)) == ".habit-hooks" {
			return habitHooksRules.Validate(path, r)
		}
	case ".jscpd.json":
		return jscpdRules.Validate(path, r)
	}
	return nil
}

func skipDir(name string) bool {
	return engine.IsSkippedDir(name) || name == "openspec" || (strings.HasPrefix(name, ".") && name != ".habit-hooks")
}

func checkDir(target string, opts lint.DirOptions, r *diag.Reporter) error {
	hasProject := false
	hasPy := false
	err := engine.WalkFiles(target, skipDir, func(p string, d fs.DirEntry) error {
		hasProject = hasProject || d.Name() == "pyproject.toml"
		hasPy = hasPy || filepath.Ext(d.Name()) == ".py"
		return checkConfig(p, p, lint.DiffContext{}, r)
	})
	if err != nil {
		return err
	}
	if opts.Audit && !hasPy {
		return nil
	}
	if !opts.Audit && !hasProject {
		r.Emit(diag.Diagnostic{
			Path:    target,
			RuleID:  "python/missing-pyproject",
			Message: "no pyproject.toml found",
			Hint:    "Run 'plumb python' against a directory containing at least one pyproject.toml.",
		})
		return nil
	}
	if err := engine.RunASTGrep(astRules, r, target); err != nil {
		return err
	}
	if opts.ScanSecrets != nil {
		return opts.ScanSecrets(target, r)
	}
	return nil
}

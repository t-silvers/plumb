package python

import (
	"embed"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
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

type Pack struct{}

func New() Pack { return Pack{} }

func (Pack) Name() string { return "python" }
func (Pack) Summary() string {
	return "Check Python pyproject Ruff/ty hygiene, Habit Hooks/jscpd scoping, and AST footguns"
}

func (Pack) Tools() []lint.ToolCheck {
	return []lint.ToolCheck{
		{Name: "ast-grep", VersionArg: "--version", InstallHint: "mise use -g ast-grep"},
	}
}

var (
	_ lint.DiffPack  = Pack{}
	_ lint.AuditPack = Pack{}
)

func (Pack) AuditDir(dir string, r *diag.Reporter) (bool, error) {
	configs := 0
	hasPy := false
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			name := d.Name()
			if p != dir && (engine.IsSkippedDir(name) || name == "openspec" || (strings.HasPrefix(name, ".") && name != ".habit-hooks")) {
				return filepath.SkipDir
			}
			return nil
		}
		switch {
		case d.Name() == "pyproject.toml":
			configs++
			abs, err := filepath.Abs(p)
			if err != nil {
				return err
			}
			return checkPyprojectWithDiff(p, abs, lint.DiffContext{}, r)
		case d.Name() == "config.toml" && filepath.Base(filepath.Dir(p)) == ".habit-hooks":
			configs++
			return habitHooksRules.Validate(p, r)
		case d.Name() == ".jscpd.json":
			configs++
			return jscpdRules.Validate(p, r)
		case filepath.Ext(d.Name()) == ".py":
			hasPy = true
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	if configs == 0 && !hasPy {
		return false, nil
	}
	if hasPy {
		if err := engine.RunASTGrep(astRules, r, dir); err != nil {
			return true, err
		}
	}
	return true, nil
}

func (Pack) CheckFile(path string, r *diag.Reporter) error {
	return (Pack{}).CheckFilesWithDiff([]string{path}, lint.DiffContext{}, r)
}

func (Pack) CheckFilesWithDiff(paths []string, diff lint.DiffContext, r *diag.Reporter) error {
	var pyFiles []string
	for _, path := range paths {
		abs, err := filepath.Abs(path)
		if err != nil {
			return err
		}
		base := filepath.Base(abs)
		switch {
		case base == "pyproject.toml":
			if err := checkPyprojectWithDiff(path, abs, diff, r); err != nil {
				return err
			}
		case base == "config.toml" && filepath.Base(filepath.Dir(abs)) == ".habit-hooks":
			if err := habitHooksRules.Validate(path, r); err != nil {
				return err
			}
		case base == ".jscpd.json":
			if err := jscpdRules.Validate(path, r); err != nil {
				return err
			}
		case filepath.Ext(abs) == ".py":
			pyFiles = append(pyFiles, path)
		}
	}
	if len(pyFiles) > 0 {
		return engine.RunASTGrep(astRules, r, pyFiles...)
	}
	return nil
}

func (Pack) Run(args []string, r *diag.Reporter, errOut io.Writer) error {
	flags := flag.NewFlagSet("plumb python", flag.ContinueOnError)
	noSecrets := flags.Bool("no-secrets", false, "skip Betterleaks secret scan")
	if err := lint.ParseFlags(flags, args, errOut); err != nil {
		return err
	}
	if flags.NArg() > 1 {
		return fmt.Errorf("expected at most one target path (pass flags before the path): %v", flags.Args())
	}

	target := "."
	if flags.NArg() == 1 {
		target = flags.Arg(0)
	}
	info, err := os.Stat(target)
	if err != nil {
		return fmt.Errorf("path not found: %s", target)
	}
	if !info.IsDir() {
		if err := (Pack{}).CheckFile(target, r); err != nil {
			return err
		}
		if !*noSecrets {
			return engine.ScanSecrets(target, r)
		}
		return nil
	}

	pyprojects, err := validatePythonConfigs(target, r)
	if err != nil {
		return err
	}
	if pyprojects == 0 {
		r.Emit(diag.Diagnostic{
			Path:     target,
			RuleID:   "python/missing-pyproject",
			Severity: diag.SeverityError,
			Message:  "no pyproject.toml found",
			Hint:     "Run 'plumb python' against a directory containing at least one pyproject.toml.",
		})
		return nil
	}
	if err := engine.RunASTGrep(astRules, r, target); err != nil {
		return err
	}
	if !*noSecrets {
		return engine.ScanSecrets(target, r)
	}
	return nil
}

func validatePythonConfigs(target string, r *diag.Reporter) (int, error) {
	pyprojects := 0
	err := filepath.WalkDir(target, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			name := d.Name()
			if p != target && (engine.IsSkippedDir(name) || name == "openspec" || (strings.HasPrefix(name, ".") && name != ".habit-hooks")) {
				return filepath.SkipDir
			}
			return nil
		}
		switch {
		case d.Name() == "pyproject.toml":
			pyprojects++
			abs, err := filepath.Abs(p)
			if err != nil {
				return err
			}
			return checkPyprojectWithDiff(p, abs, lint.DiffContext{}, r)
		case d.Name() == "config.toml" && filepath.Base(filepath.Dir(p)) == ".habit-hooks":
			return habitHooksRules.Validate(p, r)
		case d.Name() == ".jscpd.json":
			return jscpdRules.Validate(p, r)
		}
		return nil
	})
	return pyprojects, err
}

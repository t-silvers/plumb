package openspec

import (
	_ "embed"
	"os"
	"path/filepath"

	"github.com/t-silvers/plumb/internal/diag"
	"github.com/t-silvers/plumb/internal/engine"
	"github.com/t-silvers/plumb/internal/lint"
)

//go:embed cue/config.cue
var configCUE string

//go:embed cue/taskfile.cue
var taskfileCUE string

var (
	configRules   = engine.NewCUESchema("openspec-config.cue", configCUE)
	taskfileRules = engine.NewCUESchema("openspec-taskfile.cue", taskfileCUE)
)

var Pack = lint.Pack{
	Name:       "openspec",
	Summary:    "Check OpenSpec project config and Taskfile strict-validation wiring",
	Multiple:   true,
	SkipDir:    engine.HiddenOrGenerated,
	CheckDir:   checkDir,
	CheckFiles: lint.EachFile(checkFile),
}

func checkDir(dir string, _ lint.DirOptions, r *diag.Reporter) error {
	specDir := filepath.Join(dir, "openspec")
	if !engine.DirExists(specDir) || engine.IsOpenSpecGitignored(dir) {
		return nil
	}
	cfg := filepath.Join(specDir, "config.yaml")
	if _, err := os.Stat(cfg); err == nil {
		if err := configRules.Validate(cfg, r); err != nil {
			return err
		}
	} else {
		r.Emit(diag.Diagnostic{
			Path:    dir,
			RuleID:  "openspec/missing-config",
			Message: "missing openspec/config.yaml",
			Hint:    "Create openspec/config.yaml with 'schema: spec-driven' and project-specific 'context:' or 'rules:'.",
		})
	}
	tf := filepath.Join(dir, "Taskfile.yml")
	if _, err := os.Stat(tf); err == nil {
		return taskfileRules.Validate(tf, r)
	}
	return nil
}

func checkFile(path string, r *diag.Reporter) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	if filepath.Base(abs) == "config.yaml" && filepath.Base(filepath.Dir(abs)) == "openspec" {
		repoDir := filepath.Dir(filepath.Dir(abs))
		if engine.IsOpenSpecGitignored(repoDir) {
			return nil
		}
		return configRules.Validate(path, r)
	}
	if filepath.Base(abs) == "Taskfile.yml" {
		repoDir := filepath.Dir(abs)
		if engine.DirExists(filepath.Join(repoDir, "openspec")) && !engine.IsOpenSpecGitignored(repoDir) {
			return taskfileRules.Validate(path, r)
		}
	}
	return nil
}

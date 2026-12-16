package openspec

import (
	_ "embed"
	"flag"
	"fmt"
	"io"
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

type Pack struct{}

func New() Pack { return Pack{} }

func (Pack) Name() string { return "openspec" }
func (Pack) Summary() string {
	return "Check OpenSpec project config and Taskfile strict-validation wiring"
}
func (Pack) Tools() []lint.ToolCheck { return nil }

var _ lint.AuditPack = Pack{}

func (Pack) AuditDir(dir string, r *diag.Reporter) (bool, error) {
	specDir := filepath.Join(dir, "openspec")
	if sinfo, err := os.Stat(specDir); err != nil || !sinfo.IsDir() {
		return false, nil
	}
	if isOpenSpecGitignored(dir) {
		return false, nil
	}
	cfg := filepath.Join(specDir, "config.yaml")
	if _, err := os.Stat(cfg); err == nil {
		if err := configRules.Validate(cfg, r); err != nil {
			return true, err
		}
	} else {
		r.Emit(diag.Diagnostic{
			Path:     dir,
			RuleID:   "openspec/missing-config",
			Severity: diag.SeverityError,
			Message:  "missing openspec/config.yaml",
			Hint:     "Create openspec/config.yaml with 'schema: spec-driven' and project-specific 'context:' or 'rules:'.",
		})
	}
	tf := filepath.Join(dir, "Taskfile.yml")
	if _, err := os.Stat(tf); err == nil {
		if err := taskfileRules.Validate(tf, r); err != nil {
			return true, err
		}
	}
	return true, nil
}

func (Pack) CheckFile(path string, r *diag.Reporter) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	if filepath.Base(abs) == "config.yaml" && filepath.Base(filepath.Dir(abs)) == "openspec" {
		repoDir := filepath.Dir(filepath.Dir(abs))
		if isOpenSpecGitignored(repoDir) {
			return nil
		}
		return configRules.Validate(path, r)
	}
	if filepath.Base(abs) == "Taskfile.yml" {
		repoDir := filepath.Dir(abs)
		if info, err := os.Stat(filepath.Join(repoDir, "openspec")); err == nil && info.IsDir() {
			if isOpenSpecGitignored(repoDir) {
				return nil
			}
			return taskfileRules.Validate(path, r)
		}
	}
	return nil
}

func isOpenSpecGitignored(repoDir string) bool {
	missing, checked := engine.CheckGitignored(repoDir, []string{"openspec/config.yaml"})
	return checked && len(missing) == 0
}

func (Pack) Run(args []string, r *diag.Reporter, errOut io.Writer) error {
	flags := flag.NewFlagSet("plumb openspec", flag.ContinueOnError)
	if err := lint.ParseFlags(flags, args, errOut); err != nil {
		return err
	}
	targets := flags.Args()
	if len(targets) == 0 {
		targets = []string{"."}
	}

	for _, t := range targets {
		info, err := os.Stat(t)
		if err != nil {
			return fmt.Errorf("path not found: %s", t)
		}
		if !info.IsDir() {
			if err := (Pack{}).CheckFile(t, r); err != nil {
				return err
			}
			continue
		}
		specDir := filepath.Join(t, "openspec")
		if sinfo, err := os.Stat(specDir); err != nil || !sinfo.IsDir() {
			continue
		}
		if isOpenSpecGitignored(t) {
			continue
		}
		cfg := filepath.Join(specDir, "config.yaml")
		if _, err := os.Stat(cfg); err == nil {
			if err := configRules.Validate(cfg, r); err != nil {
				return err
			}
		} else {
			r.Emit(diag.Diagnostic{
				Path:     t,
				RuleID:   "openspec/missing-config",
				Severity: diag.SeverityError,
				Message:  "missing openspec/config.yaml",
				Hint:     "Create openspec/config.yaml with 'schema: spec-driven' and project-specific 'context:' or 'rules:'.",
			})
		}
		tf := filepath.Join(t, "Taskfile.yml")
		if _, err := os.Stat(tf); err == nil {
			if err := taskfileRules.Validate(tf, r); err != nil {
				return err
			}
		}
	}
	return nil
}

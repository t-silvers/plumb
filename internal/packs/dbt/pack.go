package dbt

import (
	_ "embed"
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

//go:embed cue/profiles.cue
var profilesCUE string

var profilesRules = engine.NewCUESchema("dbt-profiles.cue", profilesCUE)

type Pack struct{}

func New() Pack { return Pack{} }

func (Pack) Name() string { return "dbt" }
func (Pack) Summary() string {
	return "Check dbt profiles.yml portability, DuckLake persistence, secrets, and artifact gitignore"
}
func (Pack) Tools() []lint.ToolCheck { return nil }

var _ lint.AuditPack = Pack{}

func (Pack) AuditDir(dir string, r *diag.Reporter) (bool, error) {
	projects, profiles, err := discoverDBT(dir)
	if err != nil || (len(projects) == 0 && len(profiles) == 0) {
		return false, err
	}
	for _, prof := range profiles {
		if err := profilesRules.Validate(prof, r); err != nil {
			return true, err
		}
	}
	for _, projDir := range projects {
		checkArtifactsGitignore(projDir, r)
	}
	return true, nil
}

func (Pack) CheckFile(path string, r *diag.Reporter) error {
	if filepath.Base(path) != "profiles.yml" {
		return nil
	}
	return profilesRules.Validate(path, r)
}

func (Pack) Run(args []string, r *diag.Reporter, errOut io.Writer) error {
	flags := flag.NewFlagSet("plumb dbt", flag.ContinueOnError)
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
			if err := engine.ScanSecrets(target, r); err != nil {
				return err
			}
		}
		return nil
	}

	projects, profiles, err := discoverDBT(target)
	if err != nil {
		return err
	}
	if len(projects) == 0 && len(profiles) == 0 {
		r.Emit(diag.Diagnostic{
			Path:     target,
			RuleID:   "dbt/missing-project",
			Severity: diag.SeverityError,
			Message:  "no dbt_project.yml or profiles.yml found",
			Hint:     "Run 'plumb dbt' against a directory containing dbt_project.yml or profiles.yml.",
		})
		return nil
	}

	for _, prof := range profiles {
		if err := profilesRules.Validate(prof, r); err != nil {
			return err
		}
	}
	if !*noSecrets {
		if err := engine.ScanSecrets(target, r); err != nil {
			return err
		}
	}
	for _, projDir := range projects {
		checkArtifactsGitignore(projDir, r)
	}
	return nil
}

func discoverDBT(root string) (projects []string, profiles []string, err error) {
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			name := d.Name()
			if p != root && (name == "target" || name == "dbt_packages" || name == "logs" || engine.IsSkippedDir(name) || (strings.HasPrefix(name, ".") && name != ".dbt")) {
				return filepath.SkipDir
			}
			return nil
		}
		switch d.Name() {
		case "dbt_project.yml":
			projects = append(projects, filepath.Dir(p))
		case "profiles.yml":
			profiles = append(profiles, p)
		}
		return nil
	})
	return projects, profiles, err
}

func checkArtifactsGitignore(projDir string, r *diag.Reporter) {
	probes := []string{"target/manifest.json", "logs/dbt.log", "dbt_packages/pkg"}
	missingProbes, checked := engine.CheckGitignored(projDir, probes)
	if !checked || len(missingProbes) == 0 {
		return
	}
	missing := make([]string, 0, len(missingProbes))
	for _, p := range missingProbes {
		missing = append(missing, filepath.Dir(p)+"/")
	}
	r.Emit(diag.Diagnostic{
		Path:     projDir,
		RuleID:   "dbt/artifacts-gitignore",
		Severity: diag.SeverityError,
		Message:  fmt.Sprintf("committed .gitignore does not ignore %s", strings.Join(missing, ", ")),
		Hint:     "Add target/, logs/, and dbt_packages/ to the repository's committed .gitignore.",
	})
}

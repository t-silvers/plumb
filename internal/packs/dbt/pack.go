package dbt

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

//go:embed cue/profiles.cue
var profilesCUE string

var profilesRules = engine.NewCUESchema("dbt-profiles.cue", profilesCUE)

var Pack = lint.Pack{
	Name:       "dbt",
	Summary:    "Check dbt profiles.yml portability, DuckLake persistence, secrets, and artifact gitignore",
	Secrets:    true,
	SkipDir:    skipDir,
	CheckDir:   checkDir,
	CheckFiles: lint.EachFile(checkFile),
}

func checkFile(path string, r *diag.Reporter) error {
	if filepath.Base(path) != "profiles.yml" {
		return nil
	}
	return profilesRules.Validate(path, r)
}

func checkDir(target string, opts lint.DirOptions, r *diag.Reporter) error {
	projects, profiles, err := discoverDBT(target)
	if err != nil {
		return err
	}
	if len(projects) == 0 && len(profiles) == 0 {
		if opts.Audit {
			return nil
		}
		r.Emit(diag.Diagnostic{
			Path:    target,
			RuleID:  "dbt/missing-project",
			Message: "no dbt_project.yml or profiles.yml found",
			Hint:    "Run 'plumb dbt' against a directory containing dbt_project.yml or profiles.yml.",
		})
		return nil
	}

	for _, prof := range profiles {
		if err := profilesRules.Validate(prof, r); err != nil {
			return err
		}
	}
	if opts.ScanSecrets != nil {
		if err := opts.ScanSecrets(target, r); err != nil {
			return err
		}
	}
	for _, projDir := range projects {
		checkArtifactsGitignore(projDir, r)
	}
	return nil
}

func skipDir(name string) bool {
	return name == "target" || name == "dbt_packages" || name == "logs" || engine.IsSkippedDir(name) || (strings.HasPrefix(name, ".") && name != ".dbt")
}

func discoverDBT(root string) (projects []string, profiles []string, err error) {
	err = engine.WalkFiles(root, skipDir, func(p string, d fs.DirEntry) error {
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
		Path:    projDir,
		RuleID:  "dbt/artifacts-gitignore",
		Message: fmt.Sprintf("committed .gitignore does not ignore %s", strings.Join(missing, ", ")),
		Hint:    "Add target/, logs/, and dbt_packages/ to the repository's committed .gitignore.",
	})
}

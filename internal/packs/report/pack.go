package report

import (
	"embed"
	"fmt"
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

//go:embed cue/mise.cue
var miseCUE string

//go:embed cue/taskfile.cue
var taskfileCUE string

//go:embed cue/taskfile_notebooks.cue
var taskfileNotebooksCUE string

var (
	astRules               = engine.JoinEmbeddedYAML(astRulesFS, "ast")
	miseRules              = engine.NewCUESchema("report-mise.cue", miseCUE)
	taskfileRules          = engine.NewCUESchema("report-taskfile.cue", taskfileCUE)
	taskfileNotebooksRules = engine.NewCUESchema("report-taskfile-notebooks.cue", taskfileNotebooksCUE)
)

var Pack = lint.Pack{
	Name:    "report",
	Summary: "Check Quarto/TinyTeX report toolchains, Taskfile wiring, Marimo notebooks, and freeze-locks",
	Secrets: true,
	Tools: []lint.ToolCheck{
		{Name: "ast-grep", VersionArg: "--version", InstallHint: "mise use -g ast-grep"},
	},
	SkipDir:    engine.HiddenOrGenerated,
	CheckDir:   checkDir,
	CheckFiles: checkFiles,
}

func checkFiles(paths []string, _ lint.DiffContext, r *diag.Reporter) error {
	var pyFiles []string
	for _, path := range paths {
		abs, err := filepath.Abs(path)
		if err != nil {
			return err
		}
		root := findReportRoot(filepath.Dir(abs))
		if root == "" {
			continue
		}
		base := filepath.Base(abs)
		dir := filepath.Dir(abs)
		switch {
		case dir == root && base == "mise.toml":
			if engine.DirExists(filepath.Join(root, "paper")) {
				if err := miseRules.Validate(path, r); err != nil {
					return err
				}
			}
		case dir == root && base == "Taskfile.yml":
			if err := validateTaskfile(root, path, r); err != nil {
				return err
			}
		case filepath.Ext(abs) == ".py":
			if isUnderDir(abs, filepath.Join(root, "notebooks")) || (dir == root && base == "vignette.py") {
				if err := checkMarimoImports(path, r); err != nil {
					return err
				}
			}
			pyFiles = append(pyFiles, path)
		}
	}
	return engine.RunASTGrep(astRules, r, pyFiles...)
}

func checkDir(target string, opts lint.DirOptions, r *diag.Reporter) error {
	absTarget, err := filepath.Abs(target)
	if err != nil {
		return err
	}
	if !isReportDir(absTarget) {
		if opts.Audit {
			return nil
		}
		r.Emit(diag.Diagnostic{
			Path:    target,
			RuleID:  "report/not-report-project",
			Message: "not a report project (expected paper/ or notebooks/ directory)",
			Hint:    "Run 'plumb report' against a directory containing a paper/ or notebooks/ directory.",
		})
		return nil
	}

	if err := auditReportDir(target, absTarget, r, opts.Audit); err != nil {
		return err
	}

	if opts.ScanSecrets != nil {
		return opts.ScanSecrets(target, r)
	}
	return nil
}

func auditReportDir(target, absTarget string, r *diag.Reporter, skipASTWithoutPy bool) error {
	if engine.DirExists(filepath.Join(absTarget, "paper")) {
		misePath := filepath.Join(absTarget, "mise.toml")
		if engine.FileExists(misePath) {
			if err := miseRules.Validate(misePath, r); err != nil {
				return err
			}
		} else {
			r.Emit(diag.Diagnostic{
				Path:    target,
				RuleID:  "report/missing-mise",
				Message: "missing mise.toml",
				Hint:    "Create mise.toml pinning '\"github:quarto-dev/quarto-cli\"' and 'tinytex' under [tools].",
			})
		}
	}

	taskfilePath := filepath.Join(absTarget, "Taskfile.yml")
	if engine.FileExists(taskfilePath) {
		if err := validateTaskfile(absTarget, taskfilePath, r); err != nil {
			return err
		}
	} else {
		r.Emit(diag.Diagnostic{
			Path:    target,
			RuleID:  "report/missing-taskfile",
			Message: "missing Taskfile.yml",
			Hint:    "Create Taskfile.yml wiring Quarto rendering ('quarto render') and/or Marimo notebook checks ('marimo check').",
		})
	}

	rootVignette := filepath.Join(absTarget, "vignette.py")
	if engine.FileExists(rootVignette) {
		if err := checkMarimoImports(rootVignette, r); err != nil {
			return err
		}
	}

	nbDir := filepath.Join(absTarget, "notebooks")
	if engine.DirExists(nbDir) {
		err := engine.WalkFiles(nbDir, engine.HiddenOrGenerated, func(p string, d fs.DirEntry) error {
			if filepath.Ext(d.Name()) == ".py" {
				return checkMarimoImports(p, r)
			}
			return nil
		})
		if err != nil {
			return err
		}
	}

	if !skipASTWithoutPy || hasAnyPy(absTarget) {
		return engine.RunASTGrep(astRules, r, target)
	}
	return nil
}

// Presence probes tolerate unreadable entries and stop at the first Python file.
func hasAnyPy(root string) bool {
	found := false
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.IsDir() {
			if p != root && engine.HiddenOrGenerated(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if filepath.Ext(d.Name()) == ".py" {
			found = true
			return fs.SkipAll
		}
		return nil
	})
	return found
}

func validateTaskfile(root, taskfilePath string, r *diag.Reporter) error {
	if engine.DirExists(filepath.Join(root, "paper")) {
		if err := taskfileRules.Validate(taskfilePath, r); err != nil {
			return err
		}
	}
	nbDir := filepath.Join(root, "notebooks")
	if (engine.DirExists(nbDir) && hasAnyPy(nbDir)) || engine.FileExists(filepath.Join(root, "vignette.py")) {
		return taskfileNotebooksRules.Validate(taskfilePath, r)
	}
	return nil
}

func checkMarimoImports(path string, r *diag.Reporter) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var topLevel, inCell []int
	for i, raw := range strings.Split(string(data), "\n") {
		trimmed := strings.TrimSpace(raw)
		if !isMarimoImport(trimmed) {
			continue
		}
		if len(raw) > 0 && (raw[0] == ' ' || raw[0] == '\t') {
			inCell = append(inCell, i+1)
		} else {
			topLevel = append(topLevel, i+1)
		}
	}
	if len(topLevel) <= 1 && len(inCell) <= 1 {
		return nil
	}
	line := 1
	if len(inCell) > 1 {
		line = inCell[1]
	} else if len(topLevel) > 1 {
		line = topLevel[1]
	}
	r.Emit(diag.Diagnostic{
		Path:    path,
		Line:    line,
		RuleID:  "report/marimo-duplicate-import",
		Message: fmt.Sprintf("duplicate 'import marimo' (found %d top-level and %d cell imports)", len(topLevel), len(inCell)),
		Hint:    "Keep one top-level 'import marimo' and at most one cell-level 'import marimo as mo' per notebook.",
	})
	return nil
}

func isMarimoImport(trimmed string) bool {
	if trimmed == "import marimo" {
		return true
	}
	return strings.HasPrefix(trimmed, "import marimo ") || strings.HasPrefix(trimmed, "import marimo\t")
}

func findReportRoot(start string) string {
	dir := start
	for {
		if isReportDir(dir) {
			return dir
		}
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return ""
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

func isReportDir(dir string) bool {
	return engine.DirExists(filepath.Join(dir, "paper")) || engine.DirExists(filepath.Join(dir, "notebooks"))
}

func isUnderDir(path, root string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

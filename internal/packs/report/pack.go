package report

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

type Pack struct{}

func New() Pack { return Pack{} }

func (Pack) Name() string { return "report" }
func (Pack) Summary() string {
	return "Check Quarto/TinyTeX report toolchains, Taskfile wiring, Marimo notebooks, and freeze-locks"
}

func (Pack) Tools() []lint.ToolCheck {
	return []lint.ToolCheck{
		{Name: "ast-grep", VersionArg: "--version", InstallHint: "mise use -g ast-grep"},
	}
}

var (
	_ lint.BatchPack = Pack{}
	_ lint.AuditPack = Pack{}
)

func (Pack) AuditDir(dir string, r *diag.Reporter) (bool, error) {
	absTarget, err := filepath.Abs(dir)
	if err != nil {
		return false, err
	}
	if !isReportDir(absTarget) {
		return false, nil
	}
	if err := auditReportDir(dir, absTarget, r, true); err != nil {
		return true, err
	}
	return true, nil
}

func (Pack) CheckFile(path string, r *diag.Reporter) error {
	return (Pack{}).CheckFiles([]string{path}, r)
}

func (Pack) CheckFiles(paths []string, r *diag.Reporter) error {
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
			if dirExists(filepath.Join(root, "paper")) {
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
	if len(pyFiles) > 0 {
		return engine.RunASTGrep(astRules, r, pyFiles...)
	}
	return nil
}

func (Pack) Run(args []string, r *diag.Reporter, errOut io.Writer) error {
	flags := flag.NewFlagSet("plumb report", flag.ContinueOnError)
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

	absTarget, err := filepath.Abs(target)
	if err != nil {
		return err
	}
	if !isReportDir(absTarget) {
		r.Emit(diag.Diagnostic{
			Path:     target,
			RuleID:   "report/not-report-project",
			Severity: diag.SeverityError,
			Message:  "not a report project (expected paper/ or notebooks/ directory)",
			Hint:     "Run 'plumb report' against a directory containing a paper/ or notebooks/ directory.",
		})
		return nil
	}

	if err := auditReportDir(target, absTarget, r, false); err != nil {
		return err
	}

	if !*noSecrets {
		if err := engine.ScanSecrets(target, r); err != nil {
			return err
		}
	}
	return nil
}

func auditReportDir(target, absTarget string, r *diag.Reporter, skipASTWithoutPy bool) error {
	if dirExists(filepath.Join(absTarget, "paper")) {
		misePath := filepath.Join(absTarget, "mise.toml")
		if fileExists(misePath) {
			if err := miseRules.Validate(misePath, r); err != nil {
				return err
			}
		} else {
			r.Emit(diag.Diagnostic{
				Path:     target,
				RuleID:   "report/missing-mise",
				Severity: diag.SeverityError,
				Message:  "missing mise.toml",
				Hint:     "Create mise.toml pinning '\"github:quarto-dev/quarto-cli\"' and 'tinytex' under [tools].",
			})
		}
	}

	taskfilePath := filepath.Join(absTarget, "Taskfile.yml")
	if fileExists(taskfilePath) {
		if err := validateTaskfile(absTarget, taskfilePath, r); err != nil {
			return err
		}
	} else {
		r.Emit(diag.Diagnostic{
			Path:     target,
			RuleID:   "report/missing-taskfile",
			Severity: diag.SeverityError,
			Message:  "missing Taskfile.yml",
			Hint:     "Create Taskfile.yml wiring Quarto rendering ('quarto render') and/or Marimo notebook checks ('marimo check').",
		})
	}

	rootVignette := filepath.Join(absTarget, "vignette.py")
	if fileExists(rootVignette) {
		if err := checkMarimoImports(rootVignette, r); err != nil {
			return err
		}
	}

	nbDir := filepath.Join(absTarget, "notebooks")
	if dirExists(nbDir) {
		err := filepath.WalkDir(nbDir, func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() {
				if p != nbDir && (strings.HasPrefix(d.Name(), ".") || engine.IsSkippedDir(d.Name())) {
					return filepath.SkipDir
				}
				return nil
			}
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
		if err := engine.RunASTGrep(astRules, r, target); err != nil {
			return err
		}
	}
	return nil
}

func hasAnyPy(root string) bool {
	found := false
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.IsDir() {
			if p != root && (strings.HasPrefix(d.Name(), ".") || engine.IsSkippedDir(d.Name())) {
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
	if dirExists(filepath.Join(root, "paper")) {
		if err := taskfileRules.Validate(taskfilePath, r); err != nil {
			return err
		}
	}
	if hasNotebookPy(filepath.Join(root, "notebooks")) || fileExists(filepath.Join(root, "vignette.py")) {
		if err := taskfileNotebooksRules.Validate(taskfilePath, r); err != nil {
			return err
		}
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
		Path:     path,
		Line:     line,
		RuleID:   "report/marimo-duplicate-import",
		Severity: diag.SeverityError,
		Message:  fmt.Sprintf("duplicate 'import marimo' (found %d top-level and %d cell imports)", len(topLevel), len(inCell)),
		Hint:     "Keep one top-level 'import marimo' and at most one cell-level 'import marimo as mo' per notebook.",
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
	return dirExists(filepath.Join(dir, "paper")) || dirExists(filepath.Join(dir, "notebooks"))
}

func isUnderDir(path, root string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func hasNotebookPy(nbDir string) bool {
	if !dirExists(nbDir) {
		return false
	}
	found := false
	_ = filepath.WalkDir(nbDir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.IsDir() {
			if p != nbDir && (strings.HasPrefix(d.Name(), ".") || engine.IsSkippedDir(d.Name())) {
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

func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

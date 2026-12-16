package mise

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

//go:embed cue/config.cue
var configCUE string

var configRules = engine.NewCUESchema("mise-config.cue", configCUE)

type Pack struct{}

func New() Pack { return Pack{} }

func (Pack) Name() string            { return "mise" }
func (Pack) Summary() string         { return "Check committed mise*.toml configs" }
func (Pack) Tools() []lint.ToolCheck { return nil }

var _ lint.AuditPack = Pack{}

func (Pack) AuditDir(dir string, r *diag.Reporter) (bool, error) {
	files, err := committedMiseFiles(dir)
	if err != nil || len(files) == 0 {
		return false, err
	}
	seenDirs := map[string]bool{}
	for _, f := range files {
		if err := configRules.Validate(f, r); err != nil {
			return true, err
		}
		d := filepath.Dir(f)
		if !seenDirs[d] {
			seenDirs[d] = true
			checkLocalGitignore(d, r)
		}
	}
	return true, nil
}

func (Pack) CheckFile(path string, r *diag.Reporter) error {
	if !isCommittedMiseFile(filepath.Base(path)) {
		return nil
	}
	return configRules.Validate(path, r)
}

func (Pack) Run(args []string, r *diag.Reporter, errOut io.Writer) error {
	flags := flag.NewFlagSet("plumb mise", flag.ContinueOnError)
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
		var files []string
		if info.IsDir() {
			files, err = committedMiseFiles(t)
			if err != nil {
				return err
			}
		} else if isCommittedMiseFile(filepath.Base(t)) {
			files = []string{t}
		}
		for _, f := range files {
			if err := configRules.Validate(f, r); err != nil {
				return err
			}
		}
		if info.IsDir() && len(files) > 0 {
			seenDirs := map[string]bool{}
			for _, f := range files {
				dir := filepath.Dir(f)
				if seenDirs[dir] {
					continue
				}
				seenDirs[dir] = true
				checkLocalGitignore(dir, r)
			}
		}
	}
	return nil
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
		Path:     root,
		RuleID:   "mise/local-gitignore",
		Severity: diag.SeverityError,
		Message:  fmt.Sprintf("committed .gitignore does not ignore %s", strings.Join(missing, ", ")),
		Hint:     "Add 'mise.local.toml' and 'mise.*.local.toml' to the repository's committed .gitignore so local/dev/prod/inspect overrides are never committed.",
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
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != root && (strings.HasPrefix(d.Name(), ".") || engine.IsSkippedDir(d.Name())) {
				return filepath.SkipDir
			}
			return nil
		}
		if isCommittedMiseFile(d.Name()) {
			out = append(out, p)
		}
		return nil
	})
	return out, err
}

package lint

import (
	"errors"
	"flag"
	"io"

	"github.com/t-silvers/plumb/internal/diag"
)

// ToolCheck describes an external CLI tool verified by `plumb doctor`.
type ToolCheck struct {
	Name        string
	VersionArg  string
	InstallHint string
	Optional    bool
}

// FlagError wraps a flag.FlagSet.Parse error that was already written to errOut.
type FlagError struct {
	Err error
}

func (e FlagError) Error() string { return e.Err.Error() }
func (e FlagError) Unwrap() error { return e.Err }

type packOutputConfig struct {
	io.Writer
	jsonOut bool
}

// ParseFlags parses pack CLI flags into fs, registering the shared --json flag and
// writing usage and parse errors to errOut. Non-ErrHelp parse failures are wrapped in
// FlagError so CLI dispatch does not double-print them.
func ParseFlags(fs *flag.FlagSet, args []string, errOut io.Writer) error {
	if errOut == nil {
		errOut = io.Discard
	}
	var jsonFlag *bool
	if fs.Lookup("json") == nil {
		jsonFlag = fs.Bool("json", false, "emit diagnostics as JSON")
	}
	fs.SetOutput(errOut)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		return FlagError{Err: err}
	}
	if jsonFlag != nil {
		if cfg, ok := errOut.(*packOutputConfig); ok {
			cfg.jsonOut = *jsonFlag
		}
	}
	return nil
}

// Pack is a self-contained framework rule pack (e.g., dlt, mise).
// CheckFile and Run emit structured diagnostics into r; errOut receives flag help or parse errors.
type Pack interface {
	Name() string
	Summary() string
	CheckFile(path string, r *diag.Reporter) error
	Run(args []string, r *diag.Reporter, errOut io.Writer) error
	Tools() []ToolCheck
}

// BatchPack is an optional interface implemented by packs that can check a batch of
// files more efficiently (for example, grouping ast-grep invocations per ruleset).
type BatchPack interface {
	CheckFiles(paths []string, r *diag.Reporter) error
}

// DiffContext holds the git baseline for diff-scoped runs (hook stop, --changed, --branch).
// Empty BaseRef means full-file mode (or unborn HEAD).
type DiffContext struct {
	RepoRoot string
	BaseRef  string
}

// DiffPack is an optional interface for packs that scope diagnostics against a git baseline.
type DiffPack interface {
	CheckFilesWithDiff(paths []string, diff DiffContext, r *diag.Reporter) error
}

// AuditPack is an optional interface for packs participating in repo-wide `plumb audit`.
// Implementations skip inapplicable directories silently (ran=false, err=nil), never emit
// absent-framework errors, and never perform secret scanning (centralized by `plumb audit`).
type AuditPack interface {
	AuditDir(dir string, r *diag.Reporter) (ran bool, err error)
}

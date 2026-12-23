package lint

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	cobra_usage "github.com/jdx/usage/integrations/cobra"
	"github.com/spf13/cobra"

	"github.com/t-silvers/plumb/internal/diag"
)

const (
	groupCore  = "core"
	groupPacks = "packs"
)

// SecretScanner scans a single file or directory for secrets and emits diagnostics into r.
type SecretScanner func(path string, r *diag.Reporter) error

// App configures an executable plumb CLI invocation for both cmd/plumb and in-process tests.
type App struct {
	Version      string
	Packs        []Pack
	BuiltinTools []string
	ScanSecrets  SecretScanner
	Stdin        io.Reader
	Stdout       io.Writer
	Stderr       io.Writer
}

type exitError struct {
	code int
	err  error
}

func (e *exitError) Error() string {
	if e.err != nil {
		return e.err.Error()
	}
	return ""
}

func (e *exitError) Unwrap() error { return e.err }

// Run executes the plumb CLI and returns an exit code (0 clean/advisory-only, 1 error findings, 2 error).
func Run(args []string, packs []Pack, builtinTools []string, scanSecrets SecretScanner, stdin io.Reader, stdout, stderr io.Writer) int {
	return App{
		Packs:        packs,
		BuiltinTools: builtinTools,
		ScanSecrets:  scanSecrets,
		Stdin:        stdin,
		Stdout:       stdout,
		Stderr:       stderr,
	}.Run(args)
}

// Run executes the configured CLI app against args and returns the process exit code.
func (a App) Run(args []string) int {
	if a.Version == "" {
		a.Version = "dev"
	}
	if a.Stdout == nil {
		a.Stdout = io.Discard
	}
	if a.Stderr == nil {
		a.Stderr = io.Discard
	}

	root := newRootCmd(a)
	if len(args) == 1 && args[0] == "--usage-spec" {
		fmt.Fprint(a.Stdout, cobra_usage.Generate(root))
		return 0
	}

	root.InitDefaultHelpFlag()
	root.InitDefaultVersionFlag()
	if len(args) == 0 {
		fmt.Fprint(a.Stderr, root.UsageString())
		return 2
	}

	root.InitDefaultCompletionCmd(args...)
	root.SetHelpCommand(newHelpCmd(root))
	attachSubcommandGuards(root, a.Stderr)
	root.SetArgs(args)
	err := root.Execute()
	if err == nil {
		return 0
	}
	var exitErr *exitError
	if errors.As(err, &exitErr) {
		if exitErr.err != nil {
			fmt.Fprintf(a.Stderr, "error: %v\n", exitErr.err)
		}
		return exitErr.code
	}
	fmt.Fprintf(a.Stderr, "error: %v\n", err)
	return 2
}

func newRootCmd(app App) *cobra.Command {
	root := &cobra.Command{
		Use:           "plumb",
		Short:         "Fast CLI for project-level config, AST, secret, and runtime invariants",
		Version:       app.Version,
		SilenceUsage:  true,
		SilenceErrors: true,
		CompletionOptions: cobra.CompletionOptions{
			HiddenDefaultCmd: true,
		},
	}
	root.SetOut(app.Stdout)
	root.SetErr(app.Stderr)
	if app.Stdin != nil {
		root.SetIn(app.Stdin)
	}
	root.SetVersionTemplate("plumb {{.Version}}\n")
	root.SetUsageTemplate(strings.Replace(root.UsageTemplate(), "{{if .Runnable}}", "{{if and .Runnable (not .HasAvailableSubCommands)}}", 1))
	root.AddGroup(
		&cobra.Group{ID: groupCore, Title: "Core Commands:"},
		&cobra.Group{ID: groupPacks, Title: "Rule Packs:"},
	)

	root.AddCommand(
		newAuditCmd(app),
		newCheckCmd(app),
		newHookCmd(app),
		newDoctorCmd(app),
		newVersionCmd(app),
	)
	for _, p := range app.Packs {
		root.AddCommand(newPackCmd(p, app))
	}
	return root
}

// attachSubcommandGuards makes non-runnable subcommand containers (such as root,
// `plumb hook`, and `plumb completion`) fail closed with exit 2 on missing or
// unknown subcommands while keeping them non-runnable for cobra_usage (which
// emits subcommand_required=#true).
func attachSubcommandGuards(cmd *cobra.Command, stderr io.Writer) {
	if cmd.HasAvailableSubCommands() && !cmd.Runnable() {
		cmd.RunE = func(c *cobra.Command, args []string) error {
			if len(args) > 0 {
				return fmt.Errorf("unknown command %q for %q", args[0], c.CommandPath())
			}
			fmt.Fprint(stderr, c.UsageString())
			return &exitError{code: 2}
		}
	}
	for _, sub := range cmd.Commands() {
		attachSubcommandGuards(sub, stderr)
	}
}

func newHelpCmd(root *cobra.Command) *cobra.Command {
	return &cobra.Command{
		Use:   "help [command]",
		Short: "Help about any command",
		RunE: func(_ *cobra.Command, args []string) error {
			if len(args) == 0 {
				return root.Help()
			}
			cmd, remaining, err := root.Find(args)
			if err != nil {
				return err
			}
			if len(remaining) > 0 {
				return fmt.Errorf("unknown help topic %q", strings.Join(args, " "))
			}
			cmd.InitDefaultHelpFlag()
			return cmd.Help()
		},
	}
}

func newAuditCmd(app App) *cobra.Command {
	var jsonOut, noSecrets bool
	cmd := &cobra.Command{
		Use:     "audit [dir]",
		Short:   "Auto-detect and run all applicable packs across a directory",
		GroupID: groupCore,
		RunE: func(_ *cobra.Command, args []string) error {
			r := diag.NewReporter()
			scan := app.ScanSecrets
			if noSecrets {
				scan = nil
			}
			if err := runAudit(args, app.Packs, scan, r); err != nil {
				return err
			}
			return finishErr(r, jsonOut, app.Stdout)
		},
	}
	cmd.Flags().BoolVar(&jsonOut, "json", false, "Emit diagnostics as JSON")
	cmd.Flags().BoolVar(&noSecrets, "no-secrets", false, "Skip Betterleaks secret scan")
	return cmd
}

func newCheckCmd(app App) *cobra.Command {
	var jsonOut, secrets, changed bool
	var branch string
	cmd := &cobra.Command{
		Use:     "check [file]...",
		Short:   "Check explicit files, --branch <ref>, or --changed",
		GroupID: groupCore,
		RunE: func(cmd *cobra.Command, args []string) error {
			r := diag.NewReporter()
			var scan SecretScanner
			if secrets {
				scan = app.ScanSecrets
			}
			if err := runCheck(args, branch, cmd.Flags().Changed("branch"), changed, app.Packs, scan, r); err != nil {
				return err
			}
			return finishErr(r, jsonOut, app.Stdout)
		},
	}
	cmd.Flags().BoolVar(&jsonOut, "json", false, "Emit diagnostics as JSON")
	cmd.Flags().BoolVar(&secrets, "secrets", false, "Also scan files for secrets")
	cmd.Flags().StringVar(&branch, "branch", "", "Check files changed since merge-base with base ref")
	cmd.Flags().BoolVar(&changed, "changed", false, "Check uncommitted tracked and untracked files")
	cmd.MarkFlagsMutuallyExclusive("branch", "changed")
	return cmd
}

func newDoctorCmd(app App) *cobra.Command {
	packNames := make([]string, 0, len(app.Packs))
	for _, p := range app.Packs {
		packNames = append(packNames, p.Name)
	}
	return &cobra.Command{
		Use:       "doctor [pack]...",
		Short:     "Check required and optional tools",
		GroupID:   groupCore,
		ValidArgs: packNames,
		RunE: func(_ *cobra.Command, args []string) error {
			return runDoctor(args, app.Packs, app.BuiltinTools, app.Stdout)
		},
	}
}

func newVersionCmd(app App) *cobra.Command {
	return &cobra.Command{
		Use:     "version",
		Short:   "Print plumb version",
		GroupID: groupCore,
		Args:    cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			fmt.Fprintf(app.Stdout, "plumb %s\n", app.Version)
			return nil
		},
	}
}

func newPackCmd(p Pack, app App) *cobra.Command {
	var jsonOut, noSecrets bool
	var opts DirOptions

	use := p.Name + " [path]"
	if p.Multiple {
		use = p.Name + " [path]..."
	}
	cmd := &cobra.Command{
		Use:     use,
		Short:   p.Summary,
		GroupID: groupPacks,
		RunE: func(_ *cobra.Command, args []string) error {
			r := diag.NewReporter()
			runOpts := opts
			if p.Secrets && !noSecrets {
				runOpts.ScanSecrets = app.ScanSecrets
			}
			if err := p.RunTargets(args, runOpts, r); err != nil {
				return err
			}
			return finishErr(r, jsonOut, app.Stdout)
		},
	}
	cmd.Flags().BoolVar(&jsonOut, "json", false, "Emit diagnostics as JSON")
	if p.Secrets {
		cmd.Flags().BoolVar(&noSecrets, "no-secrets", false, "Skip Betterleaks secret scan")
	}
	if p.Name == "dlt" {
		cmd.Flags().StringVar(&opts.PipelinesDir, "pipelines-dir", "", "Live dlt pipelines_dir for schema/state/GC checks")
		cmd.Flags().StringVar(&opts.DuckDB, "duckdb", "", "DuckDB file for timestamped dev_mode schema check")
		_ = cmd.MarkFlagDirname("pipelines-dir")
		_ = cmd.MarkFlagFilename("duckdb", "duckdb")
	}
	return cmd
}

// Render only completed runs. Operational failures suppress partial findings.
func finishErr(r *diag.Reporter, jsonOut bool, stdout io.Writer) error {
	if jsonOut {
		_ = r.WriteJSON(stdout)
	} else {
		_ = r.WriteText(stdout, diag.TextOptions{})
	}
	if r.HasErrors() {
		return &exitError{code: 1}
	}
	return nil
}

func lookupPack(packs []Pack, name string) *Pack {
	for i := range packs {
		if packs[i].Name == name {
			return &packs[i]
		}
	}
	return nil
}

func runAudit(args []string, packs []Pack, scanSecrets SecretScanner, r *diag.Reporter) error {
	if len(args) > 1 {
		return fmt.Errorf("expected at most one target directory: %v", args)
	}
	target := "."
	if len(args) == 1 {
		target = args[0]
	}
	info, err := os.Stat(target)
	if err != nil {
		return fmt.Errorf("path not found: %s", target)
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory (pass a directory to `plumb audit` or use `plumb check <file>`)", target)
	}
	for _, p := range packs {
		if err := p.CheckDir(target, DirOptions{Audit: true}, r); err != nil {
			return fmt.Errorf("(%s): %w", p.Name, err)
		}
	}
	if scanSecrets != nil {
		if err := scanSecrets(target, r); err != nil {
			return fmt.Errorf("(secrets): %w", err)
		}
	}
	return nil
}

func checkFiles(files []string, diff DiffContext, packs []Pack, scanSecrets SecretScanner, r *diag.Reporter) error {
	existing := make([]string, 0, len(files))
	for _, path := range files {
		info, err := os.Stat(path)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue // Ignore deleted paths passed by hooks or diffs.
			}
			return err
		}
		if info.IsDir() {
			return fmt.Errorf("%s is a directory (pass files, --changed, --branch <ref>, or run `plumb audit <dir>` / `plumb <pack> <dir>`)", path)
		}
		existing = append(existing, path)
	}
	if len(existing) == 0 {
		return nil
	}
	var relDirs [][]string
	if diff.RepoRoot != "" {
		relDirs = repoRelativeDirSegments(diff.RepoRoot, existing)
	}
	for _, p := range packs {
		packFiles := existing
		if relDirs != nil && p.SkipDir != nil {
			packFiles = filterSkippedFiles(existing, relDirs, p.SkipDir)
			if len(packFiles) == 0 {
				continue
			}
		}
		if err := p.CheckFiles(packFiles, diff, r); err != nil {
			return fmt.Errorf("(%s): %w", p.Name, err)
		}
	}
	if scanSecrets != nil {
		for _, path := range existing {
			if err := scanSecrets(path, r); err != nil {
				return fmt.Errorf("(secrets): %w", err)
			}
		}
	}
	return nil
}

func repoRelativeDirSegments(repoRoot string, paths []string) [][]string {
	absRoot, err := filepath.Abs(repoRoot)
	if err != nil {
		absRoot = filepath.Clean(repoRoot)
	}
	var canonRoot string
	out := make([][]string, len(paths))
	for i, path := range paths {
		absPath, err := filepath.Abs(path)
		if err != nil {
			continue
		}
		dir := filepath.Dir(absPath)
		rel, err := filepath.Rel(absRoot, dir)
		if err != nil || !filepath.IsLocal(rel) {
			if canonRoot == "" {
				canonRoot = canonicalPath(absRoot)
			}
			rel, err = filepath.Rel(canonRoot, canonicalPath(dir))
			if err != nil || !filepath.IsLocal(rel) {
				continue
			}
		}
		if rel == "." || rel == "" {
			continue
		}
		out[i] = strings.Split(filepath.ToSlash(rel), "/")
	}
	return out
}

func filterSkippedFiles(paths []string, relDirs [][]string, skip func(string) bool) []string {
	var out []string
	for i, path := range paths {
		if slices.ContainsFunc(relDirs[i], skip) {
			continue
		}
		out = append(out, path)
	}
	return out
}

func canonicalPath(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return filepath.Clean(path)
}

func runCheck(files []string, branch string, branchSet, changed bool, packs []Pack, scanSecrets SecretScanner, r *diag.Reporter) error {
	if branchSet && strings.TrimSpace(branch) == "" {
		return errors.New("--branch requires a non-empty base ref")
	}
	modes := 0
	if len(files) > 0 {
		modes++
	}
	if branchSet {
		modes++
	}
	if changed {
		modes++
	}
	if modes == 0 {
		return errors.New("plumb check requires file paths, --branch <ref>, or --changed")
	}
	if modes > 1 {
		return errors.New("file paths, --branch, and --changed are mutually exclusive")
	}
	var diff DiffContext
	var err error
	if branchSet {
		files, diff, err = branchFiles(branch)
	} else if changed {
		files, diff, err = changedFilesIn("")
	}
	if err != nil {
		return err
	}
	return checkFiles(files, diff, packs, scanSecrets, r)
}

func runDoctor(args []string, packs []Pack, builtinTools []string, stdout io.Writer) error {
	selected := packs
	if len(args) > 0 {
		selected = nil
		for _, name := range args {
			p := lookupPack(packs, name)
			if p == nil {
				return fmt.Errorf("unknown pack %q", name)
			}
			selected = append(selected, *p)
		}
	}
	for _, name := range builtinTools {
		fmt.Fprintf(stdout, "%-12s OK (in-process)\n", name)
	}

	checks := map[string]ToolCheck{}
	for _, p := range selected {
		for _, tc := range p.Tools {
			if _, ok := checks[tc.Name]; !ok {
				checks[tc.Name] = tc
			}
		}
	}
	ok := true
	for _, name := range slices.Sorted(maps.Keys(checks)) {
		tc := checks[name]
		bin, err := exec.LookPath(tc.Name)
		if err != nil {
			status := "MISSING"
			if tc.Optional {
				status = "MISSING (optional)"
			} else {
				ok = false
			}
			if tc.InstallHint != "" {
				status += " — install: " + tc.InstallHint
			}
			fmt.Fprintf(stdout, "%-12s %s\n", tc.Name, status)
			continue
		}
		out, _ := exec.Command(bin, tc.VersionArg).CombinedOutput()
		line, _, _ := bytes.Cut(bytes.TrimSpace(out), []byte("\n"))
		ver := strings.TrimSpace(string(line))
		fmt.Fprintf(stdout, "%-12s OK (%s)\n", tc.Name, ver)
	}
	if !ok {
		return &exitError{code: 2}
	}
	return nil
}

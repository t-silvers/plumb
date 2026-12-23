package lint

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/t-silvers/plumb/internal/diag"
)

// SecretScanner scans a single file or directory for secrets and emits diagnostics into r.
type SecretScanner func(path string, r *diag.Reporter) error

// Run executes the plumb CLI and returns an exit code (0 clean/advisory-only, 1 error findings, 2 error).
func Run(args []string, packs []Pack, builtinTools []string, scanSecrets SecretScanner, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		printUsage(stderr, packs)
		if len(args) == 0 {
			return 2
		}
		return 0
	}

	name, args := args[0], args[1:]
	switch name {
	case "hook":
		return runHook(args, packs, scanSecrets, stdin, stdout, stderr)
	case "doctor":
		return runDoctor(args, packs, builtinTools, stdout, stderr)
	}
	p := lookupPack(packs, name)
	if p == nil && name != "check" && name != "audit" {
		fmt.Fprintf(stderr, "error: unknown command %q\n", name)
		printUsage(stderr, packs)
		return 2
	}

	flags := flag.NewFlagSet("plumb "+name, flag.ContinueOnError)
	flags.SetOutput(stderr)
	jsonOut := flags.Bool("json", false, "emit diagnostics as JSON")
	var opts DirOptions
	var branch string
	var changed, secrets, noSecrets bool
	if name == "check" {
		flags.BoolVar(&secrets, "secrets", false, "also scan files for secrets")
		flags.StringVar(&branch, "branch", "", "check files changed since merge-base with base ref")
		flags.BoolVar(&changed, "changed", false, "check uncommitted tracked and untracked files")
	} else if name == "audit" || p.Secrets {
		flags.BoolVar(&noSecrets, "no-secrets", false, "skip Betterleaks secret scan")
	}
	if name == "dlt" {
		flags.StringVar(&opts.PipelinesDir, "pipelines-dir", "", "live dlt pipelines_dir for schema/state/GC checks")
		flags.StringVar(&opts.DuckDB, "duckdb", "", "DuckDB file for timestamped dev_mode schema check")
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	r := diag.NewReporter()
	var err error
	if noSecrets || (name == "check" && !secrets) {
		scanSecrets = nil
	}
	switch name {
	case "audit":
		err = runAudit(flags.Args(), packs, scanSecrets, r)
	case "check":
		err = runCheck(flags.Args(), branch, changed, packs, scanSecrets, r)
	default:
		if p.Secrets {
			opts.ScanSecrets = scanSecrets
		}
		err = p.RunTargets(flags.Args(), opts, r)
	}
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 2
	}
	return finish(r, *jsonOut, stdout)
}

// Render only completed runs. Operational failures suppress partial findings.
func finish(r *diag.Reporter, jsonOut bool, stdout io.Writer) int {
	if jsonOut {
		_ = r.WriteJSON(stdout)
	} else {
		_ = r.WriteText(stdout, diag.TextOptions{})
	}
	if r.HasErrors() {
		return 1
	}
	return 0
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
		return fmt.Errorf("expected at most one target directory (pass flags before the path): %v", args)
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

func runCheck(files []string, branch string, changed bool, packs []Pack, scanSecrets SecretScanner, r *diag.Reporter) error {
	modes := 0
	if len(files) > 0 {
		modes++
	}
	if branch != "" {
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
	if branch != "" {
		files, diff, err = branchFiles(branch)
	} else if changed {
		files, diff, err = changedFilesIn("")
	}
	if err != nil {
		return err
	}
	return checkFiles(files, diff, packs, scanSecrets, r)
}

func runDoctor(args []string, packs []Pack, builtinTools []string, stdout, stderr io.Writer) int {
	selected := packs
	if len(args) > 0 {
		selected = nil
		for _, name := range args {
			p := lookupPack(packs, name)
			if p == nil {
				fmt.Fprintf(stderr, "error: unknown pack %q\n", name)
				return 2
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
		return 2
	}
	return 0
}

func printUsage(w io.Writer, packs []Pack) {
	fmt.Fprintln(w, "Usage: plumb <command> [flags] [args...]")
	fmt.Fprintln(w, "\nCommands:")
	fmt.Fprintln(w, "  audit [dir]       Auto-detect and run all applicable packs across a directory")
	fmt.Fprintln(w, "  check <files...>  Check explicit files, --branch <ref>, or --changed")
	fmt.Fprintln(w, "  hook stop         Agent Stop-hook adapter (--harness codex|antigravity|claude)")
	for _, p := range packs {
		fmt.Fprintf(w, "  %-17s %s\n", p.Name, p.Summary)
	}
	fmt.Fprintln(w, "  doctor [pack...]  Check required and optional tools")
}

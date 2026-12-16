package lint

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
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

	switch args[0] {
	case "audit":
		return runAudit(args[1:], packs, scanSecrets, stdout, stderr)
	case "check":
		return runCheck(args[1:], packs, scanSecrets, stdout, stderr)
	case "hook":
		return runHook(args[1:], packs, scanSecrets, stdin, stdout, stderr)
	case "doctor":
		return runDoctor(args[1:], packs, builtinTools, stdout, stderr)
	default:
		for _, p := range packs {
			if p.Name() == args[0] {
				return runPack(p, args[1:], stdout, stderr)
			}
		}
		fmt.Fprintf(stderr, "error: unknown command %q\n", args[0])
		printUsage(stderr, packs)
		return 2
	}
}

func runAudit(args []string, packs []Pack, scanSecrets SecretScanner, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("plumb audit", flag.ContinueOnError)
	flags.SetOutput(stderr)
	noSecrets := flags.Bool("no-secrets", false, "skip Betterleaks secret scan")
	jsonOut := flags.Bool("json", false, "emit diagnostics as JSON")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() > 1 {
		fmt.Fprintf(stderr, "error: expected at most one target directory (pass flags before the path): %v\n", flags.Args())
		return 2
	}
	target := "."
	if flags.NArg() == 1 {
		target = flags.Arg(0)
	}
	info, err := os.Stat(target)
	if err != nil {
		fmt.Fprintf(stderr, "error: path not found: %s\n", target)
		return 2
	}
	if !info.IsDir() {
		fmt.Fprintf(stderr, "error: %s is not a directory (pass a directory to `plumb audit` or use `plumb check <file>`)\n", target)
		return 2
	}

	r := diag.NewReporter()
	for _, p := range packs {
		ap, ok := p.(AuditPack)
		if !ok {
			continue
		}
		if _, err := ap.AuditDir(target, r); err != nil {
			fmt.Fprintf(stderr, "error: (%s): %v\n", p.Name(), err)
			return 2
		}
	}
	if !*noSecrets && scanSecrets != nil {
		if err := scanSecrets(target, r); err != nil {
			fmt.Fprintf(stderr, "error: (secrets): %v\n", err)
			return 2
		}
	}
	if *jsonOut {
		_ = r.WriteJSON(stdout)
	} else {
		_ = r.WriteText(stdout, false)
	}
	if r.HasErrors() {
		return 1
	}
	return 0
}

func runCheck(args []string, packs []Pack, scanSecrets SecretScanner, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("plumb check", flag.ContinueOnError)
	flags.SetOutput(stderr)
	secrets := flags.Bool("secrets", false, "also scan files for secrets")
	branch := flags.String("branch", "", "check files changed since merge-base with base ref")
	changed := flags.Bool("changed", false, "check uncommitted tracked and untracked files")
	jsonOut := flags.Bool("json", false, "emit diagnostics as JSON")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	files, diff, err := resolveCheckFiles(flags.Args(), *branch, *changed)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 2
	}

	r := diag.NewReporter()
	if err := checkFiles(files, diff, packs, *secrets, scanSecrets, r); err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 2
	}
	if *jsonOut {
		_ = r.WriteJSON(stdout)
	} else {
		_ = r.WriteText(stdout, false)
	}
	if r.HasErrors() {
		return 1
	}
	return 0
}

func checkFiles(files []string, diff DiffContext, packs []Pack, secrets bool, scanSecrets SecretScanner, r *diag.Reporter) error {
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
	for _, p := range packs {
		if dp, ok := p.(DiffPack); ok {
			if err := dp.CheckFilesWithDiff(existing, diff, r); err != nil {
				return fmt.Errorf("(%s): %w", p.Name(), err)
			}
			continue
		}
		if bp, ok := p.(BatchPack); ok {
			if err := bp.CheckFiles(existing, r); err != nil {
				return fmt.Errorf("(%s): %w", p.Name(), err)
			}
			continue
		}
		for _, path := range existing {
			if err := p.CheckFile(path, r); err != nil {
				return fmt.Errorf("(%s): %w", p.Name(), err)
			}
		}
	}
	if secrets {
		for _, path := range existing {
			if err := scanSecrets(path, r); err != nil {
				return fmt.Errorf("(secrets): %w", err)
			}
		}
	}
	return nil
}

func resolveCheckFiles(positional []string, branch string, changed bool) ([]string, DiffContext, error) {
	modes := 0
	if len(positional) > 0 {
		modes++
	}
	if branch != "" {
		modes++
	}
	if changed {
		modes++
	}
	if modes == 0 {
		return nil, DiffContext{}, errors.New("plumb check requires file paths, --branch <ref>, or --changed")
	}
	if modes > 1 {
		return nil, DiffContext{}, errors.New("file paths, --branch, and --changed are mutually exclusive")
	}
	if branch != "" {
		return branchFiles(branch)
	}
	if changed {
		return changedFiles()
	}
	return positional, DiffContext{}, nil
}

func runPack(p Pack, args []string, stdout, stderr io.Writer) int {
	r := diag.NewReporter()
	errCfg := &packOutputConfig{Writer: stderr}
	if err := p.Run(args, r, errCfg); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		var flagErr FlagError
		if !errors.As(err, &flagErr) {
			fmt.Fprintf(stderr, "error: %v\n", err)
		}
		return 2
	}
	if errCfg.jsonOut {
		_ = r.WriteJSON(stdout)
	} else {
		_ = r.WriteText(stdout, false)
	}
	if r.HasErrors() {
		return 1
	}
	return 0
}

func runDoctor(args []string, packs []Pack, builtinTools []string, stdout, stderr io.Writer) int {
	selected := packs
	if len(args) > 0 {
		selected = nil
		for _, name := range args {
			matched := false
			for _, p := range packs {
				if p.Name() == name {
					selected = append(selected, p)
					matched = true
					break
				}
			}
			if !matched {
				fmt.Fprintf(stderr, "error: unknown pack %q\n", name)
				return 2
			}
		}
	}

	for _, name := range builtinTools {
		fmt.Fprintf(stdout, "%-12s OK (in-process)\n", name)
	}

	seen := map[string]bool{}
	var checks []ToolCheck
	for _, p := range selected {
		for _, tc := range p.Tools() {
			if !seen[tc.Name] {
				seen[tc.Name] = true
				checks = append(checks, tc)
			}
		}
	}
	slices.SortFunc(checks, func(a, b ToolCheck) int {
		return strings.Compare(a.Name, b.Name)
	})

	ok := true
	for _, tc := range checks {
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
		ver := strings.TrimSpace(string(bytes.SplitN(bytes.TrimSpace(out), []byte("\n"), 2)[0]))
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
		fmt.Fprintf(w, "  %-17s %s\n", p.Name(), p.Summary())
	}
	fmt.Fprintln(w, "  doctor [pack...]  Check required and optional tools")
}

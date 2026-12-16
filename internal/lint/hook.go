package lint

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/t-silvers/plumb/internal/diag"
)

type stopHookInput struct {
	CWD                string   `json:"cwd"`
	WorkspacePaths     []string `json:"workspacePaths"`
	StopHookActive     bool     `json:"stop_hook_active"`
	ContinuationActive bool     `json:"continuationActive"`
	TerminationReason  string   `json:"terminationReason"`
}

type stopHookDecision struct {
	Decision string `json:"decision"`
	Reason   string `json:"reason"`
}

func runHook(args []string, packs []Pack, scanSecrets SecretScanner, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "stop" {
		fmt.Fprintln(stderr, "Usage: plumb hook stop --harness <codex|antigravity|claude>")
		return 2
	}

	flags := flag.NewFlagSet("plumb hook stop", flag.ContinueOnError)
	flags.SetOutput(stderr)
	harness := flags.String("harness", "", "target harness protocol (codex, antigravity, claude)")
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	var blockDecision string
	switch *harness {
	case "codex", "claude":
		blockDecision = "block"
	case "antigravity":
		blockDecision = "continue"
	default:
		fmt.Fprintf(stderr, "error: unsupported --harness %q (expected codex, antigravity, or claude)\n", *harness)
		return 2
	}

	if v := strings.TrimSpace(os.Getenv("PLUMB_SKIP_STOP_HOOK")); v == "1" || strings.EqualFold(v, "true") {
		fmt.Fprintln(stdout, "{}")
		return 0
	}

	var in stopHookInput
	if stdin != nil {
		raw, err := io.ReadAll(stdin)
		if err != nil {
			fmt.Fprintf(stderr, "warning: reading hook stdin: %v\n", err)
			fmt.Fprintln(stdout, "{}")
			return 0
		}
		if len(bytes.TrimSpace(raw)) > 0 {
			if err := json.Unmarshal(raw, &in); err != nil {
				fmt.Fprintf(stderr, "warning: invalid hook JSON: %v\n", err)
				fmt.Fprintln(stdout, "{}")
				return 0
			}
		}
	}

	// Never trap the agent in a repeat-stop loop or block abnormal terminations.
	if in.StopHookActive || in.ContinuationActive {
		fmt.Fprintln(stdout, "{}")
		return 0
	}
	if *harness == "antigravity" && in.TerminationReason != "" && in.TerminationReason != "NO_TOOL_CALL" {
		fmt.Fprintln(stdout, "{}")
		return 0
	}

	dir := in.CWD
	if dir == "" && len(in.WorkspacePaths) > 0 {
		dir = in.WorkspacePaths[0]
	}
	files, diff, err := changedFilesIn(dir)
	if err != nil || len(files) == 0 {
		fmt.Fprintln(stdout, "{}")
		return 0
	}

	r := diag.NewReporter()
	if err := checkFiles(files, diff, packs, true, scanSecrets, r); err != nil {
		fmt.Fprintf(stderr, "warning: plumb hook skipped (%v)\n", err)
	}
	fg := runFastGate(diff.RepoRoot, stderr)
	if !r.HasErrors() && !fg.failed {
		fmt.Fprintln(stdout, "{}")
		return 0
	}

	// Strictly emit only SeverityError diagnostics into the stop-hook prompt;
	// advisory findings must never block or leak into blocking reasons.
	var sections []string
	if r.HasErrors() {
		var findings bytes.Buffer
		_ = r.WriteTextWithOptions(&findings, diag.TextOptions{ErrorsOnly: true, DedupHints: true})
		sections = append(sections, "plumb found issues in modified files — fix before finishing:\n"+strings.TrimSpace(findings.String()))
	}
	if fg.failed {
		sections = append(sections, "fast gate 'task check:fast' failed — fix before finishing:\n"+fg.output)
	}
	_ = json.NewEncoder(stdout).Encode(stopHookDecision{
		Decision: blockDecision,
		Reason:   strings.Join(sections, "\n\n"),
	})
	return 0
}

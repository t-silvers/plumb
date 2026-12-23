package lint

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/t-silvers/plumb/internal/diag"
)

const stopHookMtimeSkew = time.Second

type stopHookInput struct {
	CWD                 string   `json:"cwd"`
	WorkspacePaths      []string `json:"workspacePaths"`
	TranscriptPath      string   `json:"transcriptPath"`
	TranscriptPathSnake string   `json:"transcript_path"`
	StopHookActive      bool     `json:"stop_hook_active"`
	ContinuationActive  bool     `json:"continuationActive"`
	TerminationReason   string   `json:"terminationReason"`
}

func (in stopHookInput) transcriptPath() string {
	if in.TranscriptPath != "" {
		return in.TranscriptPath
	}
	return in.TranscriptPathSnake
}

type stopHookDecision struct {
	Decision string `json:"decision,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

func newHookCmd(app App) *cobra.Command {
	hookCmd := &cobra.Command{
		Use:     "hook",
		Short:   "Agent lifecycle hook adapters",
		GroupID: groupCore,
	}

	var harness string
	stopCmd := &cobra.Command{
		Use:   "stop",
		Short: "Run Stop-hook checks on turn-modified files",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			switch harness {
			case "codex", "claude", "antigravity":
			default:
				return fmt.Errorf("unsupported --harness %q (expected codex, antigravity, or claude)", harness)
			}
			decision := stopDecision(harness, app.Packs, app.ScanSecrets, app.Stdin, app.Stderr)
			_ = json.NewEncoder(app.Stdout).Encode(decision)
			return nil
		},
	}
	stopCmd.Flags().StringVar(&harness, "harness", "", "Target harness protocol (codex, antigravity, claude)")
	_ = stopCmd.MarkFlagRequired("harness")
	_ = stopCmd.RegisterFlagCompletionFunc("harness", func(_ *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
		return []string{"codex", "antigravity", "claude"}, cobra.ShellCompDirectiveNoFileComp
	})

	hookCmd.AddCommand(stopCmd)
	return hookCmd
}

func bypassEnabled(name string) bool {
	v := strings.TrimSpace(os.Getenv(name))
	return v == "1" || strings.EqualFold(v, "true")
}

func stopDecision(harness string, packs []Pack, scanSecrets SecretScanner, stdin io.Reader, stderr io.Writer) stopHookDecision {
	if bypassEnabled("PLUMB_SKIP_STOP_HOOK") {
		return stopHookDecision{}
	}

	var in stopHookInput
	if stdin != nil {
		raw, err := io.ReadAll(stdin)
		if err != nil {
			fmt.Fprintf(stderr, "warning: reading hook stdin: %v\n", err)
			return stopHookDecision{}
		}
		if len(bytes.TrimSpace(raw)) > 0 {
			if err := json.Unmarshal(raw, &in); err != nil {
				fmt.Fprintf(stderr, "warning: invalid hook JSON: %v\n", err)
				return stopHookDecision{}
			}
		}
	}

	// Never trap the agent in a repeat-stop loop or block abnormal terminations.
	if in.StopHookActive || in.ContinuationActive {
		return stopHookDecision{}
	}
	if harness == "antigravity" && in.TerminationReason != "" && in.TerminationReason != "NO_TOOL_CALL" {
		return stopHookDecision{}
	}

	dir := in.CWD
	if dir == "" && len(in.WorkspacePaths) > 0 {
		dir = in.WorkspacePaths[0]
	}
	files, diff, err := changedFilesIn(dir)
	if err != nil || len(files) == 0 {
		return stopHookDecision{}
	}
	if turnStart, ok := lastTurnStart(in.transcriptPath(), harness); ok {
		files = filterModifiedSince(files, turnStart.Add(-stopHookMtimeSkew))
		if len(files) == 0 {
			return stopHookDecision{}
		}
	}

	r := diag.NewReporter()
	if err := checkFiles(files, diff, packs, scanSecrets, r); err != nil {
		fmt.Fprintf(stderr, "warning: plumb hook skipped (%v)\n", err)
	}
	fg := runFastGate(diff.RepoRoot, stderr)
	// Strictly emit only SeverityError diagnostics into the stop-hook prompt;
	// advisory findings must never block or leak into blocking reasons.
	var sections []string
	if r.HasErrors() {
		var findings bytes.Buffer
		_ = r.WriteText(&findings, diag.TextOptions{ErrorsOnly: true, DedupHints: true})
		sections = append(sections, "plumb found issues in modified files — fix before finishing:\n"+strings.TrimSpace(findings.String()))
	}
	if fg.failed {
		sections = append(sections, "fast gate 'task check:fast' failed — fix before finishing:\n"+fg.output)
	}
	if len(sections) == 0 {
		return stopHookDecision{}
	}
	decision := "block"
	if harness == "antigravity" {
		decision = "continue"
	}
	return stopHookDecision{Decision: decision, Reason: strings.Join(sections, "\n\n")}
}

func filterModifiedSince(files []string, cutoff time.Time) []string {
	var out []string
	for _, f := range files {
		if info, err := os.Stat(f); err == nil && !info.IsDir() && !info.ModTime().Before(cutoff) {
			out = append(out, f)
		}
	}
	return out
}

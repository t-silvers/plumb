package engine

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/t-silvers/plumb/internal/diag"
)

type astGrepMatch struct {
	File     string `json:"file"`
	RuleID   string `json:"ruleId"`
	Severity string `json:"severity"`
	Message  string `json:"message"`
	Note     string `json:"note"`
	Range    struct {
		Start struct {
			Line   int `json:"line"`
			Column int `json:"column"`
		} `json:"start"`
	} `json:"range"`
}

// JoinEmbeddedYAML concatenates embedded YAML rule files with `---` for `ast-grep --inline-rules`.
// Any basenames in exclude are skipped.
func JoinEmbeddedYAML(rulesFS fs.FS, subdir string, exclude ...string) string {
	entries, err := fs.ReadDir(rulesFS, subdir)
	if err != nil {
		panic(err)
	}
	parts := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || slices.Contains(exclude, e.Name()) {
			continue
		}
		b, err := fs.ReadFile(rulesFS, filepath.ToSlash(filepath.Join(subdir, e.Name())))
		if err != nil {
			panic(err)
		}
		parts = append(parts, strings.TrimSpace(string(b)))
	}
	return strings.Join(parts, "\n---\n")
}

// RunASTGrep runs `ast-grep scan --inline-rules --json=stream` and emits structured diagnostics into r.
// Non-zero exits without valid error diagnostics on stdout (e.g. mise shim trust errors or bad flags)
// fail closed as errors.
func RunASTGrep(inlineRules string, r *diag.Reporter, targets ...string) error {
	// An empty ruleset bucket needs no tool, even when PATH is empty.
	if len(targets) == 0 {
		return nil
	}
	bin, err := exec.LookPath("ast-grep")
	if err != nil {
		return errors.New("ast-grep not found on PATH (run `plumb doctor`)")
	}
	args := append([]string{"scan", "--inline-rules", inlineRules, "--json=stream", "--"}, targets...)
	var stdout, stderr bytes.Buffer
	cmd := exec.Command(bin, args...)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()

	if runErr != nil {
		if exitErr, ok := errors.AsType[*exec.ExitError](runErr); !ok || exitErr.ExitCode() != 1 {
			return astGrepToolError(runErr, stderr.Bytes())
		}
	}

	parsed, errCount, parseErr := parseASTGrepStream(stdout.Bytes())
	if parseErr != nil {
		if runErr != nil {
			return astGrepToolError(runErr, stderr.Bytes())
		}
		return fmt.Errorf("ast-grep produced invalid JSON output: %w", parseErr)
	}
	if runErr != nil && errCount == 0 {
		return astGrepToolError(runErr, stderr.Bytes())
	}
	for _, d := range parsed {
		r.Emit(d)
	}
	return nil
}

func parseASTGrepStream(raw []byte) ([]diag.Diagnostic, int, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, 0, nil
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	var out []diag.Diagnostic
	errCount := 0
	for {
		var m astGrepMatch
		if err := dec.Decode(&m); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, 0, err
		}
		if m.RuleID == "" {
			return nil, 0, fmt.Errorf("missing ruleId in ast-grep JSON match")
		}
		var sev diag.Severity
		switch strings.ToLower(strings.TrimSpace(m.Severity)) {
		case "error":
			sev = diag.SeverityError
			errCount++
		case "warning", "info", "hint":
			sev = diag.SeverityAdvisory
		default:
			return nil, 0, fmt.Errorf("unexpected ast-grep severity %q for rule %q", m.Severity, m.RuleID)
		}
		out = append(out, diag.Diagnostic{
			Path:     m.File,
			Line:     m.Range.Start.Line + 1,
			Col:      m.Range.Start.Column + 1,
			RuleID:   m.RuleID,
			Severity: sev,
			Message:  strings.TrimSpace(m.Message),
			Hint:     strings.TrimSpace(m.Note),
		})
	}
	return out, errCount, nil
}

func astGrepToolError(runErr error, stderr []byte) error {
	if msg := bytes.TrimSpace(stderr); len(msg) > 0 {
		return fmt.Errorf("ast-grep failed: %s", msg)
	}
	return runErr
}

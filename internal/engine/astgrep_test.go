package engine_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/t-silvers/plumb/internal/diag"
	"github.com/t-silvers/plumb/internal/engine"
)

func TestRunASTGrepDistinguishesToolErrorFromFindings(t *testing.T) {
	binDir := t.TempDir()
	fake := filepath.Join(binDir, "ast-grep")
	script := "#!/bin/sh\necho 'mise ERROR Config files are not trusted' >&2\nexit 1\n"
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)

	r := diag.NewReporter()
	err := engine.RunASTGrep("id: dummy\nlanguage: python\nrule: {pattern: x}", r, "dummy.py")
	if err == nil || r.HasErrors() || len(r.Diagnostics()) != 0 {
		t.Fatalf("expected tool error with no diagnostics: err=%v diags=%+v", err, r.Diagnostics())
	}
	if !strings.Contains(err.Error(), "not trusted") {
		t.Fatalf("expected stderr detail in error, got %q", err.Error())
	}

	// Non-zero exit with non-JSON stdout also fails closed.
	badJSON := "#!/bin/sh\necho 'not json at all'\necho 'broken shim' >&2\nexit 1\n"
	if err := os.WriteFile(fake, []byte(badJSON), 0o755); err != nil {
		t.Fatal(err)
	}
	r = diag.NewReporter()
	err = engine.RunASTGrep("id: dummy\nlanguage: python\nrule: {pattern: x}", r, "dummy.py")
	if err == nil || len(r.Diagnostics()) != 0 || !strings.Contains(err.Error(), "broken shim") {
		t.Fatalf("expected fail-closed error on malformed stdout: err=%v diags=%+v", err, r.Diagnostics())
	}

	// Non-zero exit with warning-only JSON (zero error diagnostics) fails closed.
	warnExit1 := "#!/bin/sh\necho '{\"file\":\"a.py\",\"ruleId\":\"w\",\"severity\":\"warning\",\"message\":\"m\",\"range\":{\"start\":{\"line\":0,\"column\":0}}}'\necho 'unexpected exit 1' >&2\nexit 1\n"
	if err := os.WriteFile(fake, []byte(warnExit1), 0o755); err != nil {
		t.Fatal(err)
	}
	r = diag.NewReporter()
	err = engine.RunASTGrep("id: dummy\nlanguage: python\nrule: {pattern: x}", r, "dummy.py")
	if err == nil || len(r.Diagnostics()) != 0 || !strings.Contains(err.Error(), "unexpected exit 1") {
		t.Fatalf("expected fail-closed error on warning-only exit 1: err=%v diags=%+v", err, r.Diagnostics())
	}

	// Unknown or empty severity on exit 0 fails closed instead of silently downgrading.
	unknownSev := "#!/bin/sh\necho '{\"file\":\"a.py\",\"ruleId\":\"u\",\"severity\":\"critical\",\"message\":\"m\",\"range\":{\"start\":{\"line\":0,\"column\":0}}}'\nexit 0\n"
	if err := os.WriteFile(fake, []byte(unknownSev), 0o755); err != nil {
		t.Fatal(err)
	}
	r = diag.NewReporter()
	err = engine.RunASTGrep("id: dummy\nlanguage: python\nrule: {pattern: x}", r, "dummy.py")
	if err == nil || len(r.Diagnostics()) != 0 || !strings.Contains(err.Error(), "unexpected ast-grep severity") {
		t.Fatalf("expected fail-closed error on unknown severity: err=%v diags=%+v", err, r.Diagnostics())
	}
}

func TestRunASTGrepSeparatesErrorAndAdvisorySeverities(t *testing.T) {
	py := filepath.Join(t.TempDir(), "sample.py")
	if err := os.WriteFile(py, []byte("x = 1\ny = 2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	warnRule := `
id: test-warn
language: python
severity: warning
message: "warning on y"
note: "prefer z over y"
rule:
  pattern: y = 2
`
	r := diag.NewReporter()
	if err := engine.RunASTGrep(warnRule, r, py); err != nil {
		t.Fatalf("warning-only scan failed: %v", err)
	}
	if r.HasErrors() {
		t.Fatalf("warning-only ast-grep rule must not flip HasErrors: %+v", r.Diagnostics())
	}
	diags := r.Diagnostics()
	if len(diags) != 1 || diags[0].Severity != diag.SeverityAdvisory || diags[0].RuleID != "test-warn" || diags[0].Hint != "prefer z over y" || diags[0].Line != 2 {
		t.Fatalf("unexpected warning diagnostic: %+v", diags)
	}

	bothRules := warnRule + "\n---\n" + `
id: test-err
language: python
severity: error
message: "error on x"
note: "rename x"
rule:
  pattern: x = 1
`
	r = diag.NewReporter()
	if err := engine.RunASTGrep(bothRules, r, py); err != nil {
		t.Fatalf("mixed severity scan failed: %v", err)
	}
	if !r.HasErrors() {
		t.Fatal("expected HasErrors when error rule matches")
	}
	var errors, advisories []string
	for _, d := range r.Diagnostics() {
		switch d.Severity {
		case diag.SeverityError:
			errors = append(errors, d.RuleID)
		case diag.SeverityAdvisory:
			advisories = append(advisories, d.RuleID)
		}
	}
	if len(r.Diagnostics()) != 2 || len(errors) != 1 || errors[0] != "test-err" || len(advisories) != 1 || advisories[0] != "test-warn" {
		t.Fatalf("expected 1 error + 1 advisory, got all=%+v errors=%+v", r.Diagnostics(), errors)
	}
}

func TestRunASTGrepEmptyBatchNeedsNoTool(t *testing.T) {
	t.Setenv("PATH", "")
	r := diag.NewReporter()
	if err := engine.RunASTGrep("", r); err != nil || len(r.Diagnostics()) != 0 {
		t.Fatalf("empty batch: %v, %v", err, r.Diagnostics())
	}
	if err := engine.RunASTGrep("", r, t.TempDir()); err == nil || !strings.Contains(err.Error(), "ast-grep not found") {
		t.Fatalf("an explicit directory still requires ast-grep: %v", err)
	}
}

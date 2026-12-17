package diag_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/t-silvers/plumb/internal/diag"
)

// errorSnapshot returns only SeverityError diagnostics, in emission order.
func errorSnapshot(r *diag.Reporter) []diag.Diagnostic {
	var out []diag.Diagnostic
	for _, d := range r.Diagnostics() {
		if d.Severity == diag.SeverityError {
			out = append(out, d)
		}
	}
	return out
}

func TestReporterSeveritySeparationAndFormatting(t *testing.T) {
	r := diag.NewReporter()
	if r.HasErrors() {
		t.Fatal("empty reporter should not report errors")
	}

	r.Emit(diag.Diagnostic{
		Path:     "pipeline.py",
		Line:     12,
		Col:      5,
		RuleID:   "dlt-pipeline-overrides-config",
		Severity: diag.SeverityAdvisory,
		Message:  "Hardcoded destination overrides .dlt/config.toml",
		Hint:     "Read destination from .dlt/config.toml.",
	})
	if r.HasErrors() {
		t.Fatal("advisory-only diagnostic must not flip HasErrors")
	}
	if got := len(r.Diagnostics()); got != 1 {
		t.Fatalf("expected 1 diagnostic, got %d", got)
	}
	if got := len(errorSnapshot(r)); got != 0 {
		t.Fatalf("expected 0 errors, got %d", got)
	}

	var hookBuf bytes.Buffer
	if err := r.WriteText(&hookBuf, diag.TextOptions{ErrorsOnly: true}); err != nil {
		t.Fatal(err)
	}
	if hookBuf.Len() != 0 {
		t.Fatalf("errorsOnly must omit advisories, got %q", hookBuf.String())
	}

	r.Emit(diag.Diagnostic{
		Path:    "mise.toml",
		Line:    4,
		RuleID:  "mise/portable-path",
		Message: `env.DATA: invalid value "/Users/alice/data"`,
		Hint:    "Use {{ config_root }} instead of host-local paths.\nSee mise.local.toml for machine overrides.",
	})
	if !r.HasErrors() {
		t.Fatal("default severity error must flip HasErrors")
	}
	if got := len(errorSnapshot(r)); got != 1 {
		t.Fatalf("expected 1 error, got %d", got)
	}

	full := r.String()
	for _, want := range []string{
		"pipeline.py:12:5: advisory [dlt-pipeline-overrides-config]:",
		"  hint: Read destination from .dlt/config.toml.",
		"mise.toml:4: error [mise/portable-path]:",
		"  hint: Use {{ config_root }} instead of host-local paths.",
		"        See mise.local.toml for machine overrides.",
	} {
		if !strings.Contains(full, want) {
			t.Errorf("missing %q in full output:\n%s", want, full)
		}
	}

	hookBuf.Reset()
	if err := r.WriteText(&hookBuf, diag.TextOptions{ErrorsOnly: true}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(hookBuf.String(), "dlt-pipeline-overrides-config") {
		t.Fatalf("errorsOnly leaked advisory when error co-occurred:\n%s", hookBuf.String())
	}
	if !strings.Contains(hookBuf.String(), "mise/portable-path") {
		t.Fatalf("errorsOnly omitted error:\n%s", hookBuf.String())
	}

	// File-level diagnostic omits line/col cleanly.
	fileOnly := diag.Format(diag.Diagnostic{
		Path:    "pyproject.toml",
		RuleID:  "python/missing-ruff",
		Message: "tool.ruff.lint: field is required",
		Hint:    "Add [tool.ruff.lint].",
	})
	if !strings.HasPrefix(fileOnly, "pyproject.toml: error [python/missing-ruff]:") {
		t.Fatalf("unexpected file-level formatting: %q", fileOnly)
	}
}

func TestReporterWriteJSON(t *testing.T) {
	// Empty reporter emits a valid empty JSON array [].
	empty := diag.NewReporter()
	var buf bytes.Buffer
	if err := empty.WriteJSON(&buf); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(buf.String()) != "[]" {
		t.Fatalf("expected empty JSON array [], got %q", buf.String())
	}

	r := diag.NewReporter()
	r.Emit(diag.Diagnostic{
		Path:     "pyproject.toml",
		RuleID:   "python/ruff-config-required",
		Severity: diag.SeverityError,
		Message:  "missing [tool.ruff.lint]",
	})
	r.Emit(diag.Diagnostic{
		Path:     "mise.dev.toml",
		Line:     3,
		Col:      1,
		RuleID:   "dlt/mise-dev-missing-refresh",
		Severity: diag.SeverityAdvisory,
		Message:  "missing PIPELINES__<NAME>__REFRESH",
		Hint:     "Set PIPELINES__<NAME>__REFRESH = 'drop_sources'.",
	})

	buf.Reset()
	if err := r.WriteJSON(&buf); err != nil {
		t.Fatal(err)
	}
	// Ensure angle brackets are not HTML-escaped.
	if strings.Contains(buf.String(), `\u003c`) {
		t.Fatalf("unexpected HTML escaping in JSON output: %s", buf.String())
	}

	var raw []map[string]any
	if err := json.Unmarshal(buf.Bytes(), &raw); err != nil {
		t.Fatalf("invalid JSON output %q: %v", buf.String(), err)
	}
	if len(raw) != 2 {
		t.Fatalf("expected 2 JSON items, got %d: %s", len(raw), buf.String())
	}
	// Optional fields must be omitted when empty/zero.
	for _, om := range []string{"line", "col", "hint"} {
		if _, exists := raw[0][om]; exists {
			t.Errorf("expected %q omitted on file-level diagnostic, got %+v", om, raw[0])
		}
	}
	if raw[1]["line"] != float64(3) || raw[1]["col"] != float64(1) || raw[1]["rule_id"] != "dlt/mise-dev-missing-refresh" || raw[1]["severity"] != "advisory" || raw[1]["hint"] == "" {
		t.Fatalf("unexpected JSON fields on second diagnostic: %+v", raw[1])
	}
}

func TestWriteTextDedupHints(t *testing.T) {
	r := diag.NewReporter()
	for _, d := range []diag.Diagnostic{
		{Path: "mise.toml", Line: 2, RuleID: "mise/portable-path", Message: "A", Hint: "Use {{ config_root }}."},
		{Path: "mise.toml", Line: 3, RuleID: "mise/portable-path", Message: "B", Hint: "  Use {{ config_root }}.  "},
		{Path: "ops.yml", Line: 1, RuleID: "taskfile/leak", Message: "dotenv", Hint: "Move dotenv to root."},
		{Path: "ops.yml", Line: 4, RuleID: "taskfile/leak", Message: "env", Hint: "Move env onto tasks."},
	} {
		r.Emit(d)
	}

	var buf bytes.Buffer
	if err := r.WriteText(&buf, diag.TextOptions{ErrorsOnly: true, DedupHints: true}); err != nil {
		t.Fatal(err)
	}
	got := buf.String()
	for _, want := range []string{"mise.toml:2:", "mise.toml:3:", "ops.yml:1:", "ops.yml:4:", "Move dotenv to root.", "Move env onto tasks."} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if c := strings.Count(got, "Use {{ config_root }}."); c != 1 {
		t.Errorf("expected identical (rule_id, hint) emitted once, got %d:\n%s", c, got)
	}
	// Stored diagnostics remain unmutated for JSON / downstream consumers.
	for i, d := range r.Diagnostics() {
		if strings.TrimSpace(d.Hint) == "" {
			t.Errorf("diagnostic %d hint mutated in Reporter: %+v", i, d)
		}
	}
}

func TestReporterConcurrentSnapshots(t *testing.T) {
	r := diag.NewReporter()
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			for j := range 100 {
				r.Emit(diag.Diagnostic{Line: i*100 + j + 1, RuleID: "original"})
				if !r.HasErrors() {
					t.Error("missing error after Emit")
				}
				snapshot := r.Diagnostics()
				snapshot[0].RuleID = "mutated"
			}
		})
	}
	wg.Wait()
	got := r.Diagnostics()
	if len(got) != 800 {
		t.Fatalf("expected 800 diagnostics, got %d", len(got))
	}
	seen := map[int]bool{}
	for _, d := range got {
		if seen[d.Line] || d.RuleID != "original" {
			t.Fatalf("lost snapshot isolation: %+v", d)
		}
		seen[d.Line] = true
	}
}

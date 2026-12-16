package diag

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"
)

// Severity classifies whether a diagnostic blocks CI/hooks or is purely informational.
type Severity string

const (
	// SeverityError causes a non-zero exit code (1) and blocks agent Stop hooks.
	SeverityError Severity = "error"
	// SeverityAdvisory renders to CLI output with exit code 0 and never blocks or leaks into Stop hooks.
	SeverityAdvisory Severity = "advisory"
)

// Diagnostic is a structured finding emitted by CUE schemas, ast-grep rules, Betterleaks, or Go pack checks.
type Diagnostic struct {
	Path     string   `json:"path"`
	Line     int      `json:"line,omitempty"` // 1-based line number; 0 when unknown or file-level.
	Col      int      `json:"col,omitempty"`  // 1-based column number; 0 when unknown.
	RuleID   string   `json:"rule_id"`        // Stable rule identifier (e.g. "mise/portable-path", "dlt-hardcoded-dev-mode").
	Severity Severity `json:"severity"`       // SeverityError (default) or SeverityAdvisory.
	Message  string   `json:"message"`        // Concise explanation including offending field/value when available.
	Hint     string   `json:"hint,omitempty"` // Actionable remediation guidance.
}

// Reporter collects structured diagnostics from packs and engines. It is safe for concurrent use.
type Reporter struct {
	mu    sync.Mutex
	diags []Diagnostic
}

// NewReporter returns an empty Reporter.
func NewReporter() *Reporter {
	return &Reporter{}
}

// Emit records a diagnostic, defaulting an empty Severity to SeverityError.
func (r *Reporter) Emit(d Diagnostic) {
	if d.Severity == "" {
		d.Severity = SeverityError
	}
	r.mu.Lock()
	r.diags = append(r.diags, d)
	r.mu.Unlock()
}

// HasErrors reports whether at least one SeverityError diagnostic has been recorded.
func (r *Reporter) HasErrors() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, d := range r.diags {
		if d.Severity == SeverityError {
			return true
		}
	}
	return false
}

// Diagnostics returns a snapshot copy of all recorded diagnostics in emission order.
func (r *Reporter) Diagnostics() []Diagnostic {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Diagnostic, len(r.diags))
	copy(out, r.diags)
	return out
}

// Errors returns a snapshot copy of only SeverityError diagnostics.
func (r *Reporter) Errors() []Diagnostic {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []Diagnostic
	for _, d := range r.diags {
		if d.Severity == SeverityError {
			out = append(out, d)
		}
	}
	return out
}

// TextOptions configures edge text rendering of recorded diagnostics.
type TextOptions struct {
	// ErrorsOnly omits SeverityAdvisory diagnostics when true.
	ErrorsOnly bool
	// DedupHints emits each unique (RuleID, trimmed Hint) block at most once
	// while still printing every diagnostic location and message line.
	DedupHints bool
}

// WriteText renders recorded diagnostics in a compact, human- and agent-readable text format.
// When errorsOnly is true, SeverityAdvisory diagnostics are strictly omitted.
func (r *Reporter) WriteText(w io.Writer, errorsOnly bool) error {
	return r.WriteTextWithOptions(w, TextOptions{ErrorsOnly: errorsOnly})
}

// WriteTextWithOptions renders recorded diagnostics using opts.
func (r *Reporter) WriteTextWithOptions(w io.Writer, opts TextOptions) error {
	type hintKey struct{ ruleID, hint string }
	var seen map[hintKey]bool
	if opts.DedupHints {
		seen = map[hintKey]bool{}
	}
	for _, d := range r.Diagnostics() {
		if opts.ErrorsOnly && d.Severity != SeverityError {
			continue
		}
		if opts.DedupHints {
			if h := strings.TrimSpace(d.Hint); h != "" {
				k := hintKey{ruleID: d.RuleID, hint: h}
				if seen[k] {
					d.Hint = ""
				} else {
					seen[k] = true
				}
			}
		}
		if _, err := io.WriteString(w, Format(d)); err != nil {
			return err
		}
	}
	return nil
}

// WriteJSON renders all recorded diagnostics as a single JSON array ([] when empty).
func (r *Reporter) WriteJSON(w io.Writer) error {
	diags := r.Diagnostics()
	if diags == nil {
		diags = []Diagnostic{}
	}
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	return enc.Encode(diags)
}

// String renders all recorded diagnostics (errors and advisories) as text.
func (r *Reporter) String() string {
	var b strings.Builder
	_ = r.WriteText(&b, false)
	return b.String()
}

// Format renders a single Diagnostic with optional hint.
func Format(d Diagnostic) string {
	sev := d.Severity
	if sev == "" {
		sev = SeverityError
	}
	var b strings.Builder
	if loc := formatLoc(d.Path, d.Line, d.Col); loc != "" {
		b.WriteString(loc)
		b.WriteString(": ")
	}
	b.WriteString(string(sev))
	if d.RuleID != "" {
		b.WriteString(" [")
		b.WriteString(d.RuleID)
		b.WriteByte(']')
	}
	if msg := strings.TrimSpace(d.Message); msg != "" {
		b.WriteString(": ")
		b.WriteString(msg)
	}
	b.WriteByte('\n')
	if hint := strings.TrimSpace(d.Hint); hint != "" {
		lines := strings.Split(hint, "\n")
		b.WriteString("  hint: ")
		b.WriteString(strings.TrimSpace(lines[0]))
		b.WriteByte('\n')
		for _, extra := range lines[1:] {
			if t := strings.TrimSpace(extra); t != "" {
				b.WriteString("        ")
				b.WriteString(t)
				b.WriteByte('\n')
			}
		}
	}
	return b.String()
}

func formatLoc(path string, line, col int) string {
	if path == "" {
		return ""
	}
	if line > 0 && col > 0 {
		return fmt.Sprintf("%s:%d:%d", path, line, col)
	}
	if line > 0 {
		return fmt.Sprintf("%s:%d", path, line)
	}
	return path
}

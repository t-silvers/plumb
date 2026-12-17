package python

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/cuecontext"
	"cuelang.org/go/cue/token"

	"github.com/t-silvers/plumb/internal/diag"
	"github.com/t-silvers/plumb/internal/engine"
	"github.com/t-silvers/plumb/internal/lint"
)

type ruffRule struct {
	code     string
	desc     string
	covered  []string // prefixes that satisfy code (e.g. "E402", "E", "ALL")
	severity diag.Severity
}

const ratchetSuffix = "; on existing repos, ratchet legacy files and exclude tests/** via [tool.ruff.lint.per-file-ignores]."

var ruffBaseline = []ruffRule{
	{"E402", "module-level import not at top", []string{"E402", "E", "ALL"}, diag.SeverityError},
	{"B905", "zip without strict=", []string{"B905", "B", "ALL"}, diag.SeverityError},
	{"PERF401", "manual list comprehension", []string{"PERF401", "PERF", "ALL"}, diag.SeverityError},
	{"C901", "cyclomatic complexity", []string{"C901", "C90", "C", "ALL"}, diag.SeverityAdvisory},
	{"PLR0912", "too many branches", []string{"PLR0912", "PLR", "PL", "ALL"}, diag.SeverityAdvisory},
	{"PLR0913", "too many arguments", []string{"PLR0913", "PLR", "PL", "ALL"}, diag.SeverityAdvisory},
	{"PLR0915", "too many statements", []string{"PLR0915", "PLR", "PL", "ALL"}, diag.SeverityAdvisory},
}

var (
	agentsPathRE = regexp.MustCompile(`(^|/)\.agents(/|$)`)
	broadDotRE   = regexp.MustCompile(`^\.(/|/\./?)?$|^(\./)?\*`)
)

func checkPyprojectWithDiff(displayPath, absPath string, diff lint.DiffContext, r *diag.Reporter) error {
	data, err := os.ReadFile(absPath)
	if err != nil {
		return err
	}
	ctx := cuecontext.New()
	doc, err := engine.DecodeTOML(ctx, displayPath, data)
	if err != nil {
		return err
	}

	sub := diag.NewReporter()
	switch {
	case isWorkspaceMember(ctx, absPath):
		checkMemberRuff(doc, displayPath, sub)
	case engine.FileExists(filepath.Join(filepath.Dir(absPath), "dbt_project.yml")) && !engine.Lookup(doc, "tool", "ruff").Exists():
		return nil // SQL-only dbt project with no [tool.ruff]
	default:
		checkRootRuff(doc, displayPath, sub)
		checkTyConfig(doc, displayPath, sub)
	}

	diags := sub.Diagnostics()
	if len(diags) == 0 {
		return nil
	}

	ruffChanged, tyChanged := true, true
	if diff.BaseRef != "" && diff.RepoRoot != "" && sub.HasErrors() {
		ruffChanged, tyChanged = pyprojectSectionChanges(ctx, doc, absPath, diff)
	}
	for _, d := range diags {
		if d.Severity == diag.SeverityError {
			switch {
			case strings.HasPrefix(d.RuleID, "python/ruff-") && !ruffChanged:
				d.Severity = diag.SeverityAdvisory
				d.Hint += " (untouched [tool.ruff] section — advisory in diff mode; run 'plumb python .' for full audit)"
			case strings.HasPrefix(d.RuleID, "python/ty-") && !tyChanged:
				d.Severity = diag.SeverityAdvisory
				d.Hint += " (untouched [tool.ty] section — advisory in diff mode; run 'plumb python .' for full audit)"
			}
		}
		r.Emit(d)
	}
	return nil
}

func checkMemberRuff(doc cue.Value, path string, r *diag.Reporter) {
	sel := engine.Lookup(doc, "tool", "ruff", "lint", "select")
	if !sel.Exists() {
		return
	}
	engine.EmitAt(r, path, valuePos(sel), diag.Diagnostic{
		RuleID:  "python/ruff-no-bare-select",
		Message: "[tool.ruff.lint].select overrides Ruff defaults; use extend-select instead",
		Hint:    "Replace [tool.ruff.lint].select with extend-select in workspace-member pyproject.toml so Ruff default rules stay enabled.",
	})
}

func checkRootRuff(doc cue.Value, path string, r *diag.Reporter) {
	lintVal := engine.Lookup(doc, "tool", "ruff", "lint")
	if !lintVal.Exists() || lintVal.Kind() != cue.StructKind {
		anchor := firstExisting(doc, []string{"tool", "ruff", "lint"}, []string{"tool", "ruff"}, []string{"tool"})
		engine.EmitAt(r, path, valuePos(anchor), diag.Diagnostic{
			RuleID:  "python/ruff-config-required",
			Message: "missing [tool.ruff.lint] table",
			Hint:    "Add [tool.ruff.lint] with extend-select in root pyproject.toml.",
		})
		return
	}

	bareSelect := engine.Lookup(lintVal, "select")
	extendSelect := engine.Lookup(lintVal, "extend-select")

	if bareSelect.Exists() {
		engine.EmitAt(r, path, valuePos(bareSelect), diag.Diagnostic{
			RuleID:  "python/ruff-no-bare-select",
			Message: "[tool.ruff.lint].select overrides Ruff defaults; use extend-select instead",
			Hint:    "Replace [tool.ruff.lint].select with extend-select in pyproject.toml so Ruff default E/F rules stay enabled (and include required codes E402, B905, PERF401).",
		})
	}

	// Single-pass check: inspect extend-select when present, else fall back to bare select.
	anchor := extendSelect
	if !anchor.Exists() {
		anchor = bareSelect
	}
	if !anchor.Exists() {
		engine.EmitAt(r, path, valuePos(lintVal), diag.Diagnostic{
			RuleID:  "python/ruff-extend-select-required",
			Message: "missing [tool.ruff.lint].extend-select",
			Hint:    `Add extend-select = ["E402", "B905", "PERF401"] (and optionally complexity rules ["C901", "PLR0912", "PLR0913", "PLR0915"]) under [tool.ruff.lint] in pyproject.toml.`,
		})
		return
	}

	codes, ok := engine.StringList(anchor)
	if !ok {
		if extendSelect.Exists() {
			engine.EmitAt(r, path, valuePos(extendSelect), diag.Diagnostic{
				RuleID:  "python/ruff-extend-select-required",
				Message: "[tool.ruff.lint].extend-select must be a list of rule codes",
				Hint:    `Configure [tool.ruff.lint].extend-select as a list (at minimum ["E402", "B905", "PERF401"]) in pyproject.toml.`,
			})
		}
		return
	}

	for _, req := range ruffBaseline {
		if hasAnyCode(codes, req.covered) {
			continue
		}
		hint := fmt.Sprintf("Add '%s' (%s) to [tool.ruff.lint].extend-select in pyproject.toml", req.code, req.desc)
		if req.severity == diag.SeverityAdvisory {
			hint += ratchetSuffix
		} else {
			hint += "."
		}
		engine.EmitAt(r, path, valuePos(anchor), diag.Diagnostic{
			RuleID:   "python/ruff-require-" + strings.ToLower(req.code),
			Severity: req.severity,
			Message:  fmt.Sprintf("[tool.ruff.lint].extend-select is missing %q", req.code),
			Hint:     hint,
		})
	}
}

func checkTyConfig(doc cue.Value, path string, r *diag.Reporter) {
	ty := engine.Lookup(doc, "tool", "ty")
	if !ty.Exists() {
		return
	}
	const hint = `Add '.agents' to [tool.ty.src].exclude (or scope [tool.ty.src].include to source directories like ["src", "tests"] without '.' or '.agents') in pyproject.toml.`
	emit := func(v cue.Value, msg string) {
		engine.EmitAt(r, path, valuePos(v), diag.Diagnostic{
			RuleID:  "python/ty-exclude-agents",
			Message: msg,
			Hint:    hint,
		})
	}

	if ty.Kind() != cue.StructKind {
		emit(ty, "[tool.ty] must be a table with [tool.ty.src]")
		return
	}
	src := engine.Lookup(ty, "src")
	if !src.Exists() || src.Kind() != cue.StructKind {
		emit(ty, "missing [tool.ty.src] table")
		return
	}

	var inc, exc []string
	if v := engine.Lookup(src, "include"); v.Exists() {
		var ok bool
		if inc, ok = engine.StringList(v); !ok {
			emit(v, "[tool.ty.src].include must be a list of paths")
			return
		}
	}
	if v := engine.Lookup(src, "exclude"); v.Exists() {
		var ok bool
		if exc, ok = engine.StringList(v); !ok {
			emit(v, "[tool.ty.src].exclude must be a list of paths")
			return
		}
	}

	scopedInclude := len(inc) > 0 && !slices.ContainsFunc(inc, isBroadTyInclude)
	excludesAgents := slices.ContainsFunc(exc, agentsPathRE.MatchString)
	if !scopedInclude && !excludesAgents {
		emit(src, "[tool.ty.src] does not exclude '.agents'")
	}
}

func isBroadTyInclude(p string) bool {
	return strings.TrimSpace(p) == "" || broadDotRE.MatchString(p) || agentsPathRE.MatchString(p)
}

func hasAnyCode(selected, accepted []string) bool {
	return slices.ContainsFunc(selected, func(s string) bool {
		return slices.Contains(accepted, s)
	})
}

func valuePos(v cue.Value) token.Pos {
	pos := v.Pos()
	// Multi-header TOML tables can have NoPos on the merged struct; fall back to first child field.
	if (!pos.IsValid() || pos.Line() <= 0) && v.Kind() == cue.StructKind {
		if it, err := v.Fields(); err == nil && it.Next() {
			return it.Value().Pos()
		}
	}
	return pos
}

func firstExisting(doc cue.Value, paths ...[]string) cue.Value {
	for _, p := range paths {
		if v := engine.Lookup(doc, p...); v.Exists() {
			return v
		}
	}
	return cue.Value{}
}

// pyprojectSectionChanges compares decoded [tool.ruff] and [tool.ty] subtrees against diff.BaseRef.
// Fails closed (both changed) for new/untracked files, paths outside the repo, or invalid TOML.
func pyprojectSectionChanges(ctx *cue.Context, currDoc cue.Value, absPath string, diff lint.DiffContext) (ruffChanged, tyChanged bool) {
	repoRoot := engine.CanonicalPath(diff.RepoRoot)
	resolved := engine.CanonicalPath(absPath)
	rel, err := filepath.Rel(repoRoot, resolved)
	if err != nil || rel == "." || !filepath.IsLocal(rel) {
		return true, true
	}
	gitPath := filepath.ToSlash(rel)
	baseBytes, err := exec.Command("git", "-C", diff.RepoRoot, "show", diff.BaseRef+":"+gitPath).Output()
	if err != nil {
		return true, true
	}
	baseDoc, err := engine.DecodeTOML(ctx, diff.BaseRef+":"+gitPath, baseBytes)
	if err != nil {
		return true, true
	}
	return subtreeChanged(baseDoc, currDoc, "tool", "ruff"), subtreeChanged(baseDoc, currDoc, "tool", "ty")
}

func subtreeChanged(baseDoc, currDoc cue.Value, keys ...string) bool {
	b, c := engine.Lookup(baseDoc, keys...), engine.Lookup(currDoc, keys...)
	if !b.Exists() && !c.Exists() {
		return false
	}
	return b.Exists() != c.Exists() || !b.Equals(c)
}

// isWorkspaceMember reports whether absPyproject sits below a parent pyproject.toml
// in the same repo declaring [tool.uv.workspace].
func isWorkspaceMember(ctx *cue.Context, absPyproject string) bool {
	dir := filepath.Dir(absPyproject)
	bound := engine.GitRepoRoot(dir)
	for {
		parent := filepath.Dir(dir)
		if parent == dir || !engine.IsWithinDir(parent, bound) {
			return false
		}
		if hasUVWorkspace(ctx, filepath.Join(parent, "pyproject.toml")) {
			return true
		}
		dir = parent
	}
}

func hasUVWorkspace(ctx *cue.Context, pyprojectPath string) bool {
	data, err := os.ReadFile(pyprojectPath)
	if err != nil {
		return false
	}
	doc, err := engine.DecodeTOML(ctx, pyprojectPath, data)
	if err != nil {
		return false
	}
	return engine.Lookup(doc, "tool", "uv", "workspace").Exists()
}

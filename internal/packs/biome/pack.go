package biome

import (
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/cuecontext"
	"cuelang.org/go/cue/token"
	cuejson "cuelang.org/go/encoding/json"

	"github.com/t-silvers/plumb/internal/diag"
	"github.com/t-silvers/plumb/internal/engine"
	"github.com/t-silvers/plumb/internal/lint"
)

var (
	broadIncludeRE = regexp.MustCompile(`^(\./)?(\*\*?|\.)(/\*+)*$`)
	exclAgentsRE   = regexp.MustCompile(`^!!(\*\*/)?\.agents(/\*\*)?$`)
	exclBeadsRE    = regexp.MustCompile(`^!!(\*\*/)?\.beads(/\*\*)?$`)
	exclOpenSpecRE = regexp.MustCompile(`^!!(\*\*/)?openspec(/\*\*)?$`)
)

type Pack struct{}

func New() Pack { return Pack{} }

func (Pack) Name() string { return "biome" }
func (Pack) Summary() string {
	return "Check Biome configs (biome.json, biome.jsonc) for VCS ignore, includes, and exclusions"
}
func (Pack) Tools() []lint.ToolCheck { return nil }

var _ lint.AuditPack = Pack{}

func (Pack) AuditDir(dir string, r *diag.Reporter) (bool, error) {
	files, err := findBiomeConfigs(dir)
	if err != nil || len(files) == 0 {
		return false, err
	}
	for _, f := range files {
		if err := checkBiomeFile(f, r); err != nil {
			return true, err
		}
	}
	return true, nil
}

func (Pack) CheckFile(path string, r *diag.Reporter) error {
	if !isBiomeConfigName(filepath.Base(path)) {
		return nil
	}
	return checkBiomeFile(path, r)
}

func (Pack) Run(args []string, r *diag.Reporter, errOut io.Writer) error {
	flags := flag.NewFlagSet("plumb biome", flag.ContinueOnError)
	if err := lint.ParseFlags(flags, args, errOut); err != nil {
		return err
	}
	targets := flags.Args()
	if len(targets) == 0 {
		targets = []string{"."}
	}

	for _, t := range targets {
		info, err := os.Stat(t)
		if err != nil {
			return fmt.Errorf("path not found: %s", t)
		}
		if !info.IsDir() {
			if err := (Pack{}).CheckFile(t, r); err != nil {
				return err
			}
			continue
		}
		files, err := findBiomeConfigs(t)
		if err != nil {
			return err
		}
		for _, f := range files {
			if err := checkBiomeFile(f, r); err != nil {
				return err
			}
		}
	}
	return nil
}

func isBiomeConfigName(base string) bool {
	return base == "biome.json" || base == "biome.jsonc"
}

func findBiomeConfigs(root string) ([]string, error) {
	var out []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			name := d.Name()
			if p != root && (strings.HasPrefix(name, ".") || engine.IsSkippedDir(name) || name == "openspec" || name == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		if isBiomeConfigName(d.Name()) {
			out = append(out, p)
		}
		return nil
	})
	return out, err
}

func checkBiomeFile(displayPath string, r *diag.Reporter) error {
	absPath, err := filepath.Abs(displayPath)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(absPath)
	if err != nil {
		return err
	}
	ctx := cuecontext.New()
	doc, err := decodeBiome(ctx, displayPath, data)
	if err != nil {
		return fmt.Errorf("%s: %w", displayPath, err)
	}

	if useIgnore := lookup(doc, "vcs", "useIgnoreFile"); useIgnore.Exists() {
		if enabled, err := useIgnore.Bool(); err == nil && enabled {
			emitAt(r, displayPath, useIgnore, diag.Diagnostic{
				RuleID:   "biome/no-vcs-ignore",
				Severity: diag.SeverityError,
				Message:  "vcs.useIgnoreFile is enabled (true)",
				Hint:     "Set vcs.useIgnoreFile to false (or omit it) and scope files via files.includes; vcs.useIgnoreFile ignores global core.excludesFile and fails in non-git directories.",
			})
		}
	}

	filesVal := lookup(doc, "files")
	includesVal := lookup(filesVal, "includes")
	if !filesVal.Exists() || !includesVal.Exists() {
		anchor := filesVal
		if !anchor.Exists() {
			anchor = doc
		}
		emitAt(r, displayPath, anchor, diag.Diagnostic{
			RuleID:   "biome/includes-required",
			Severity: diag.SeverityError,
			Message:  "missing files.includes array",
			Hint:     "Configure files.includes in biome.json/biome.jsonc (either an explicit file allowlist or a broad glob excluding '!!.agents').",
		})
		return nil
	}

	includes, ok := stringSlice(includesVal)
	if !ok {
		emitAt(r, displayPath, includesVal, diag.Diagnostic{
			RuleID:   "biome/includes-required",
			Severity: diag.SeverityError,
			Message:  "files.includes must be an array of glob strings",
			Hint:     "Set files.includes to an array of glob patterns in biome.json/biome.jsonc.",
		})
		return nil
	}

	if !slices.ContainsFunc(includes, isBroadInclude) {
		return nil
	}

	if !slices.ContainsFunc(includes, exclAgentsRE.MatchString) {
		emitAt(r, displayPath, includesVal, diag.Diagnostic{
			RuleID:   "biome/exclude-agents",
			Severity: diag.SeverityError,
			Message:  "broad files.includes does not exclude '.agents'",
			Hint:     "Add '!!.agents' to files.includes so installed agent skills and local agent files never break 'biome ci'.",
		})
	}

	configDir := filepath.Dir(absPath)
	if dirExists(filepath.Join(configDir, ".beads")) && !slices.ContainsFunc(includes, exclBeadsRE.MatchString) {
		emitAt(r, displayPath, includesVal, diag.Diagnostic{
			RuleID:   "biome/exclude-beads",
			Severity: diag.SeverityError,
			Message:  "broad files.includes does not exclude '.beads' (directory present)",
			Hint:     "Add '!!.beads' to files.includes so beads metadata never breaks 'biome ci'.",
		})
	}

	if dirExists(filepath.Join(configDir, "openspec")) && isOpenSpecGitignored(configDir) && !slices.ContainsFunc(includes, exclOpenSpecRE.MatchString) {
		emitAt(r, displayPath, includesVal, diag.Diagnostic{
			RuleID:   "biome/exclude-openspec",
			Severity: diag.SeverityError,
			Message:  "broad files.includes does not exclude gitignored 'openspec/'",
			Hint:     "Add '!!openspec' to files.includes so untracked local OpenSpec files never break 'biome ci'.",
		})
	}

	return nil
}

func decodeBiome(ctx *cue.Context, name string, data []byte) (cue.Value, error) {
	if strings.EqualFold(filepath.Ext(name), ".jsonc") {
		return engine.DecodeJSONC(ctx, name, data)
	}
	expr, err := cuejson.Extract(name, data)
	if err != nil {
		return cue.Value{}, err
	}
	v := ctx.BuildExpr(expr)
	return v, v.Err()
}

func isBroadInclude(pattern string) bool {
	p := strings.TrimSpace(pattern)
	if p == "" || strings.HasPrefix(p, "!") {
		return false
	}
	return broadIncludeRE.MatchString(p)
}

func isOpenSpecGitignored(dir string) bool {
	missing, checked := engine.CheckGitignored(dir, []string{"openspec/config.yaml"})
	return checked && len(missing) == 0
}

func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func lookup(v cue.Value, keys ...string) cue.Value {
	if !v.Exists() {
		return cue.Value{}
	}
	sels := make([]cue.Selector, len(keys))
	for i, k := range keys {
		sels[i] = cue.Str(k)
	}
	return v.LookupPath(cue.MakePath(sels...))
}

func stringSlice(v cue.Value) ([]string, bool) {
	if v.Kind() != cue.ListKind {
		return nil, false
	}
	var out []string
	if err := v.Decode(&out); err != nil {
		return nil, false
	}
	return out, true
}

func emitAt(r *diag.Reporter, path string, v cue.Value, d diag.Diagnostic) {
	d.Path = path
	if pos := valuePos(v); pos.IsValid() && pos.Line() > 0 {
		d.Line = pos.Line()
		d.Col = pos.Column()
	}
	r.Emit(d)
}

func valuePos(v cue.Value) token.Pos {
	if !v.Exists() {
		return token.NoPos
	}
	if pos := v.Pos(); pos.IsValid() && pos.Line() > 0 {
		return pos
	}
	return token.NoPos
}

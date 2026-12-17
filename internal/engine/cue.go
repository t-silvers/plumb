package engine

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/cuecontext"
	cueerrors "cuelang.org/go/cue/errors"
	cueparser "cuelang.org/go/cue/parser"
	"cuelang.org/go/cue/token"
	cuejson "cuelang.org/go/encoding/json"
	cuetoml "cuelang.org/go/encoding/toml"
	cueyaml "cuelang.org/go/encoding/yaml"
	"github.com/tidwall/jsonc"

	"github.com/t-silvers/plumb/internal/diag"
)

type cueRule struct {
	ruleID string
	hint   string
	isDef  bool // #Def fallback loses to field-level rules during InputPositions() fallback
}

// CUESchema compiles an embedded CUE schema once and validates TOML, JSON, or YAML files.
// @plumb(...) attributes are indexed by schema line because CUE errors on missing fields,
// hidden checks, comprehensions, and disjunctions report schema line positions rather than
// runtime field attributes.
type CUESchema struct {
	name      string
	src       string
	once      sync.Once
	ctx       *cue.Context
	val       cue.Value
	lineRules map[int]cueRule
	fileRule  *cueRule
}

func NewCUESchema(name, src string) *CUESchema {
	return &CUESchema{name: name, src: src}
}

// DecodeTOML decodes TOML bytes into a CUE value in ctx.
// Isolates CUE's experimental encoding/toml API in one place.
func DecodeTOML(ctx *cue.Context, name string, data []byte) (cue.Value, error) {
	expr, err := cuetoml.NewDecoder(name, bytes.NewReader(data)).Decode()
	if err != nil {
		return cue.Value{}, err
	}
	v := ctx.BuildExpr(expr)
	return v, v.Err()
}

// DecodeJSON decodes strict JSON or, for .jsonc files, JSON with line comments,
// block comments and trailing commas. Both preserve 1-based source positions.
func DecodeJSON(ctx *cue.Context, name string, data []byte) (cue.Value, error) {
	if strings.EqualFold(filepath.Ext(name), ".jsonc") {
		data = stripJSONC(data)
	}
	v, err := buildJSON(ctx, name, data)
	if err != nil {
		return cue.Value{}, err
	}
	return v, v.Err()
}

// Strict JSON schema checks defer BuildExpr errors to unification for rule attribution.
func buildJSON(ctx *cue.Context, name string, data []byte) (cue.Value, error) {
	expr, err := cuejson.Extract(name, data)
	if err != nil {
		return cue.Value{}, err
	}
	return ctx.BuildExpr(expr), nil
}

// Lookup treats every key as a literal field, including names like "extend-select".
func Lookup(v cue.Value, keys ...string) cue.Value {
	if !v.Exists() {
		return cue.Value{}
	}
	sels := make([]cue.Selector, len(keys))
	for i, k := range keys {
		sels[i] = cue.Str(k)
	}
	return v.LookupPath(cue.MakePath(sels...))
}

// StringList distinguishes a valid empty list from missing, null and non-list values.
func StringList(v cue.Value) ([]string, bool) {
	if v.Kind() != cue.ListKind {
		return nil, false
	}
	var out []string
	if err := v.Decode(&out); err != nil {
		return nil, false
	}
	return out, true
}

// EmitAt preserves file-level diagnostics when the source has no usable position.
func EmitAt(r *diag.Reporter, path string, pos token.Pos, d diag.Diagnostic) {
	d.Path = path
	if pos.IsValid() && pos.Line() > 0 {
		d.Line = pos.Line()
		d.Col = pos.Column()
	}
	r.Emit(d)
}

// stripJSONC replaces // line comments, /* ... */ block comments, and trailing commas
// outside JSON strings with ASCII spaces while preserving newlines verbatim so token
// line and column positions match the original source.
func stripJSONC(src []byte) []byte {
	// jsonc v0.3.4 preserves tabs in comments and skips all C0 controls
	// before closing delimiters. Hide tabs as blankable whitespace and
	// protect other non-JSON controls as non-whitespace until after stripping.
	out := make([]byte, len(src), len(src)+3)
	copy(out, src)
	for i, c := range src {
		switch {
		case c == '\t':
			out[i] = '\v'
		case c < ' ' && c != '\r' && c != '\n':
			out[i] = '!'
		}
	}
	// Close unterminated block comments. The space keeps a final slash
	// from opening a new comment with the synthetic terminator.
	out = jsonc.ToJSONInPlace(append(out, " */"...))[:len(src)]
	for i, c := range src {
		if c < ' ' && out[i] != ' ' {
			out[i] = c
		}
	}
	return out
}

func (s *CUESchema) compile() {
	file, err := cueparser.ParseFile(s.name, s.src, cueparser.ParseComments)
	if err != nil {
		panic(fmt.Sprintf("invalid embedded cue schema %s: %v", s.name, err))
	}
	s.ctx = cuecontext.New()
	s.lineRules = map[int]cueRule{}
	s.indexAttributes(file)

	s.val = s.ctx.BuildFile(file)
	if err := s.val.Err(); err != nil {
		panic(fmt.Sprintf("invalid embedded cue schema %s: %v", s.name, err))
	}
}

func (s *CUESchema) indexAttributes(file *ast.File) {
	for _, decl := range file.Decls {
		attr, ok := decl.(*ast.Attribute)
		if !ok {
			continue
		}
		if name, _ := attr.Split(); name == "plumb" {
			r := s.mustParsePlumbAttr(attr)
			s.fileRule = &r
		}
	}

	ast.Walk(file, func(n ast.Node) bool {
		f, ok := n.(*ast.Field)
		if !ok {
			return true
		}
		for _, attr := range f.Attrs {
			if name, _ := attr.Split(); name != "plumb" {
				continue
			}
			r := s.mustParsePlumbAttr(attr)
			if id, ok := f.Label.(*ast.Ident); ok {
				r.isDef = strings.HasPrefix(id.Name, "#") || strings.HasPrefix(id.Name, "_#")
			}
			// Anchor struct fields to their header line so unannotated inner fields don't inherit outer rules.
			start := f.Pos().Line()
			end := start
			if _, isStruct := f.Value.(*ast.StructLit); !isStruct {
				end = max(start, f.End().Line(), attr.Pos().Line())
			}
			for line := start; line <= end; line++ {
				s.lineRules[line] = r
			}
		}
		return true
	}, nil)
}

func (s *CUESchema) mustParsePlumbAttr(attr *ast.Attribute) cueRule {
	r, err := parsePlumbAttr(s.ctx, attr.Text)
	if err != nil {
		panic(fmt.Sprintf("invalid @plumb attribute in %s:%d: %v", s.name, attr.Pos().Line(), err))
	}
	return r
}

type cueFinding struct {
	cuePath      string
	isDisjHeader bool
	fromFileRule bool
	diag         diag.Diagnostic
}

// Validate checks targetPath against the schema and emits diagnostics into r.
func (s *CUESchema) Validate(targetPath string, r *diag.Reporter) error {
	s.once.Do(s.compile)
	data, err := os.ReadFile(targetPath)
	if err != nil {
		return err
	}
	doc, err := s.decodeTarget(targetPath, data)
	if err != nil {
		return err
	}
	err = s.val.Unify(doc).Validate(cue.Concrete(true), cue.All())
	if err == nil {
		return nil
	}

	errs := cueerrors.Errors(cueerrors.Sanitize(cueerrors.Promote(err, "")))
	findings := make([]cueFinding, 0, len(errs))
	for _, e := range errs {
		line, col := targetPos(e, targetPath)
		rule, fromFile := s.lookupRule(e)
		format, _ := e.Msg()
		findings = append(findings, cueFinding{
			cuePath:      strings.Join(e.Path(), "."),
			isDisjHeader: strings.Contains(format, "errors in empty disjunction:"),
			fromFileRule: fromFile,
			diag: diag.Diagnostic{
				Path:    targetPath,
				Line:    line,
				Col:     col,
				RuleID:  rule.ruleID,
				Message: formatCUEError(e),
				Hint:    rule.hint,
			},
		})
	}
	for _, d := range dedupCUEFindings(findings) {
		r.Emit(d)
	}
	return nil
}

// decodeTarget dispatches by extension because CUE's unified decoder is in internal/encoding
// and encoding/{json,yaml}.Validate do not accept a filename for source positions.
func (s *CUESchema) decodeTarget(targetPath string, data []byte) (cue.Value, error) {
	switch strings.ToLower(filepath.Ext(targetPath)) {
	case ".toml":
		return DecodeTOML(s.ctx, targetPath, data)
	case ".json":
		return buildJSON(s.ctx, targetPath, data)
	case ".jsonc":
		return DecodeJSON(s.ctx, targetPath, data)
	case ".yaml", ".yml":
		file, err := cueyaml.Extract(targetPath, data)
		if err != nil {
			return cue.Value{}, err
		}
		return s.ctx.BuildFile(file), nil
	default:
		return cue.Value{}, fmt.Errorf("unsupported cue input: %s", targetPath)
	}
}

// dedupCUEFindings drops wrapper headers ("errors in empty disjunction"), file-level fallbacks
// superseded by a specific rule on the same/child path, and duplicate disjunction-branch hits.
func dedupCUEFindings(items []cueFinding) []diag.Diagnostic {
	type key struct {
		ruleID, cuePath string
		line, col       int
	}
	seen := map[key]bool{}
	out := make([]diag.Diagnostic, 0, len(items))
	for _, item := range items {
		if item.isDisjHeader && slices.ContainsFunc(items, func(o cueFinding) bool {
			return !o.isDisjHeader && pathPrefix(o.cuePath, item.cuePath)
		}) {
			continue
		}
		if item.fromFileRule && item.cuePath != "" && slices.ContainsFunc(items, func(o cueFinding) bool {
			return !o.fromFileRule && !o.isDisjHeader && o.diag.RuleID != "" && pathPrefix(o.cuePath, item.cuePath)
		}) {
			continue
		}
		k := key{item.diag.RuleID, item.cuePath, item.diag.Line, item.diag.Col}
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, item.diag)
	}
	return out
}

func pathPrefix(path, prefix string) bool {
	return prefix == "" || path == prefix || strings.HasPrefix(path, prefix+".")
}

func targetPos(e cueerrors.Error, targetPath string) (int, int) {
	for _, pos := range cueerrors.Positions(e) {
		if posInFile(pos, targetPath) {
			return pos.Line(), pos.Column()
		}
	}
	return 0, 0
}

func posInFile(pos token.Pos, filename string) bool {
	return pos.IsValid() && pos.Filename() == filename && pos.Line() > 0
}

func (s *CUESchema) lookupRule(e cueerrors.Error) (rule cueRule, fromFile bool) {
	if pos := e.Position(); posInFile(pos, s.name) {
		if r, ok := s.lineRules[pos.Line()]; ok {
			return r, false
		}
	}
	var defFallback cueRule
	for _, pos := range e.InputPositions() {
		if !posInFile(pos, s.name) {
			continue
		}
		r, ok := s.lineRules[pos.Line()]
		if !ok {
			continue
		}
		if !r.isDef {
			return r, false
		}
		if defFallback.ruleID == "" {
			defFallback = r
		}
	}
	if defFallback.ruleID != "" {
		return defFallback, false
	}
	if s.fileRule != nil {
		return *s.fileRule, true
	}
	return cueRule{}, false
}

func formatCUEError(e cueerrors.Error) string {
	msg := strings.TrimSpace(e.Error())
	if p := strings.Join(e.Path(), "."); p != "" && !strings.HasPrefix(msg, p+":") {
		return p + ": " + msg
	}
	return msg
}

func parsePlumbAttr(ctx *cue.Context, attrText string) (cueRule, error) {
	a := ctx.CompileString("x: _ " + attrText).LookupPath(cue.MakePath(cue.Str("x"))).Attribute("plumb")
	if err := a.Err(); err != nil {
		return cueRule{}, err
	}
	if a.NumArgs() != 2 {
		return cueRule{}, fmt.Errorf("expected exactly rule and hint in %s", attrText)
	}
	ruleID, ok, err := a.Lookup(0, "rule")
	if err != nil || !ok || strings.TrimSpace(ruleID) == "" {
		return cueRule{}, fmt.Errorf("missing rule=\"...\" in %s", attrText)
	}
	hint, ok, err := a.Lookup(0, "hint")
	if err != nil || !ok || strings.TrimSpace(hint) == "" {
		return cueRule{}, fmt.Errorf("missing hint=\"...\" in %s", attrText)
	}
	return cueRule{ruleID: strings.TrimSpace(ruleID), hint: strings.TrimSpace(hint)}, nil
}

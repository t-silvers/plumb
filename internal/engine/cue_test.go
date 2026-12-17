package engine_test

import (
	"os"
	"path/filepath"
	"testing"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/cuecontext"

	"github.com/t-silvers/plumb/internal/diag"
	"github.com/t-silvers/plumb/internal/engine"
)

func validateCUE(t *testing.T, schema *engine.CUESchema, name, content string) *diag.Reporter {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	r := diag.NewReporter()
	if err := schema.Validate(p, r); err != nil {
		t.Fatalf("Validate(%s): %v", name, err)
	}
	return r
}

func TestCUESchemaAttributeResolution(t *testing.T) {
	t.Run("missing-required-and-hidden-guard", func(t *testing.T) {
		schema := engine.NewCUESchema("hidden.cue", `
files!: [...string] @plumb(rule="test/files", hint="Add files.")
if files != _|_ {
	_has: [for g in files if g == "!tests/**" {1}]
	_req: true & (len(_has) > 0) @plumb(rule="test/exclude", hint="Add '!tests/**'.")
}
...
`)
		if d := validateCUE(t, schema, "a.toml", "other = true\n").Diagnostics(); len(d) != 1 || d[0].RuleID != "test/files" {
			t.Fatalf("missing files!: got %+v", d)
		}
		if d := validateCUE(t, schema, "b.toml", "files = [\"**/*.py\"]\n").Diagnostics(); len(d) != 1 || d[0].RuleID != "test/exclude" {
			t.Fatalf("hidden _req: got %+v", d)
		}
	})

	t.Run("multi-constraint-dynamic-field-and-def-fallback", func(t *testing.T) {
		schema := engine.NewCUESchema("multi.cue", `
#Path: string & !~"^/Users/" @plumb(rule="test/path", hint="No /Users/.")
env?: {
	[string]: _
	for k, v in env if (v & string) != _|_ {
		(k): #Path @plumb(rule="test/path", hint="No /Users/.")
		for ref, _ in env if ref != k {
			(k): !~"\\{\\{\\s*env\\.\(ref)\\s*\\}\\}" @plumb(rule="test/sibling", hint="Use [vars].")
		}
	}
}
vars?: {
	[string]: _
	for k, v in vars if (v & string) != _|_ { (k): #Path }
}
`)
		r := validateCUE(t, schema, "mise.toml", "[env]\nA = \"ok\"\nB = \"/Users/a/{{ env.A }}\"\n[vars]\nX = \"/Users/b/data\"\n")
		type hit struct {
			line int
			rule string
		}
		got := map[hit]bool{}
		for _, d := range r.Diagnostics() {
			got[hit{d.Line, d.RuleID}] = true
		}
		want := []hit{{3, "test/path"}, {3, "test/sibling"}, {5, "test/path"}}
		if len(r.Diagnostics()) != len(want) {
			t.Fatalf("expected %d diagnostics, got %+v", len(want), r.Diagnostics())
		}
		for _, w := range want {
			if !got[w] {
				t.Errorf("missing %+v in %+v", w, r.Diagnostics())
			}
		}
	})

	t.Run("disjunction-and-struct-header-isolation", func(t *testing.T) {
		disj := engine.NewCUESchema("disj.cue", `
@plumb(rule="test/fallback", hint="Set context or rules.")
import "struct"
schema!: string & != "" @plumb(rule="test/schema", hint="Set schema.")
({
	context!: string & != "" @plumb(rule="test/fallback", hint="Set context.")
	...
} | {
	context?: _|_
	rules!: struct.MinFields(1) @plumb(rule="test/fallback", hint="Set rules.")
	...
})
`)
		if d := validateCUE(t, disj, "a.yaml", "schema: s\n").Diagnostics(); len(d) == 0 || d[0].RuleID != "test/fallback" {
			t.Fatalf("disjunction fallback: got %+v", d)
		}
		if d := validateCUE(t, disj, "b.yaml", "context: ok\n").Diagnostics(); len(d) != 1 || d[0].RuleID != "test/schema" {
			t.Fatalf("specific field rule: got %+v", d)
		}

		nested := engine.NewCUESchema("struct.cue", `
@plumb(rule="test/file", hint="Fix schema.")
tool!: {
	cmds?: [...string]
	...
} @plumb(rule="test/tool", hint="Add [tool].")
`)
		if d := validateCUE(t, nested, "c.toml", "[tool]\ncmds = \"bad\"\n").Diagnostics(); len(d) != 1 || d[0].RuleID != "test/file" {
			t.Fatalf("unannotated inner field must fall back to file rule, got %+v", d)
		}
	})

	t.Run("invalid-attr-panics", func(t *testing.T) {
		defer func() {
			if recover() == nil {
				t.Fatal("expected panic on malformed @plumb attribute")
			}
		}()
		_ = validateCUE(t, engine.NewCUESchema("bad.cue", `x: string @plumb(rule="only-rule")`), "x.toml", "x = \"ok\"\n")
	})
}

func TestJSONCDecodingAndPositions(t *testing.T) {
	src := `{
  // Line comment
  "url": "https://example.com//keep/*literal*/\"q\",]",
  /* Multi-line
     block comment */
  "vcs": {
    "useIgnoreFile": true, // line 7, col 22
  },
}
`
	// Direct DecodeJSON preserves quoted strings containing comment/comma tokens.
	doc, err := engine.DecodeJSON(cuecontext.New(), "biome.jsonc", []byte(src))
	if err != nil {
		t.Fatalf("DecodeJSON: %v", err)
	}
	gotURL, err := doc.LookupPath(cue.ParsePath("url")).String()
	if err != nil || gotURL != `https://example.com//keep/*literal*/"q",]` {
		t.Fatalf("string literal mangled: got %q err=%v", gotURL, err)
	}

	// Schema validation on .jsonc preserves exact 1-based line and column.
	schema := engine.NewCUESchema("jsonc.cue", `
vcs?: {
	useIgnoreFile?: false @plumb(rule="test/no-vcs-ignore", hint="Set vcs.useIgnoreFile to false.")
	...
}
...
`)
	diags := validateCUE(t, schema, "biome.jsonc", src).Diagnostics()
	if len(diags) != 1 || diags[0].RuleID != "test/no-vcs-ignore" || diags[0].Line != 7 || diags[0].Col != 22 {
		t.Fatalf("expected 1 diagnostic at 7:22, got %+v", diags)
	}
}

func TestLiteralSelectorsAndListTypes(t *testing.T) {
	doc := cuecontext.New().CompileString(`config: {"extend-select":["E"], empty:[], wrong:[1], scalar:"E", nothing:null}`)
	if err := doc.Err(); err != nil {
		t.Fatal(err)
	}
	if got, ok := engine.StringList(engine.Lookup(doc, "config", "extend-select")); !ok || len(got) != 1 || got[0] != "E" {
		t.Fatalf("literal field: %v %v", got, ok)
	}
	if got, ok := engine.StringList(engine.Lookup(doc, "config", "empty")); !ok || len(got) != 0 {
		t.Fatalf("empty list: %v %v", got, ok)
	}
	for _, key := range []string{"wrong", "scalar", "nothing", "missing"} {
		if got, ok := engine.StringList(engine.Lookup(doc, "config", key)); ok || got != nil {
			t.Fatalf("%s: %v %v", key, got, ok)
		}
	}
	if engine.Lookup(doc, "absent", "child").Exists() {
		t.Fatal("unexpected child of absent field")
	}
	r := diag.NewReporter()
	engine.EmitAt(r, "original", cue.Value{}.Pos(), diag.Diagnostic{RuleID: "test/no-position"})
	if d := r.Diagnostics()[0]; d.Path != "original" || d.Line != 0 || d.Col != 0 {
		t.Fatalf("missing position: %+v", d)
	}
}

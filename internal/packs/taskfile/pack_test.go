package taskfile

import (
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/t-silvers/plumb/internal/diag"
	"github.com/t-silvers/plumb/internal/lint"
)

func copyFixture(t *testing.T, src, dst string) string {
	t.Helper()
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return dst
}

func assertCounts(t *testing.T, r *diag.Reporter, wantErr, wantAdv map[string]int) {
	t.Helper()
	gotErr, gotAdv := map[string]int{}, map[string]int{}
	for _, d := range r.Diagnostics() {
		if d.RuleID == "" || d.Hint == "" || d.Path == "" || d.Line <= 0 {
			t.Errorf("incomplete diagnostic: %+v", d)
		}
		if d.Severity == diag.SeverityError {
			gotErr[d.RuleID]++
		} else {
			gotAdv[d.RuleID]++
		}
	}
	if !maps.Equal(gotErr, wantErr) {
		t.Errorf("errors: got %v, want %v\n%s", gotErr, wantErr, r.String())
	}
	if !maps.Equal(gotAdv, wantAdv) {
		t.Errorf("advisories: got %v, want %v\n%s", gotAdv, wantAdv, r.String())
	}
}

func assertFixtureExpectations(t *testing.T, fixture string, r *diag.Reporter) {
	t.Helper()
	data, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	var want, got []string
	for i, line := range strings.Split(string(data), "\n") {
		if _, after, ok := strings.Cut(line, "# expect:"); ok {
			for item := range strings.SplitSeq(after, ",") {
				want = append(want, fmt.Sprintf("L%d %s", i+1, strings.TrimSpace(item)))
			}
		}
	}
	for _, d := range r.Diagnostics() {
		if d.RuleID == "" || d.Hint == "" || d.Path == "" || d.Line <= 0 {
			t.Errorf("incomplete diagnostic: %+v", d)
		}
		got = append(got, fmt.Sprintf("L%d %s %s", d.Line, d.Severity, d.RuleID))
	}
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("%s diagnostics mismatch:\n got:  %v\n want: %v\nfull:\n%s", fixture, got, want, r.String())
	}
}

func TestRuleFixtures(t *testing.T) {
	pack := New()
	for _, name := range []string{"clean.yml", "errors.yml", "advisories.yml"} {
		src := filepath.Join("testdata", name)
		p := copyFixture(t, src, filepath.Join(t.TempDir(), "Taskfile.yml"))
		r := diag.NewReporter()
		if err := pack.CheckFiles([]string{p}, lint.DiffContext{}, r); err != nil {
			t.Fatalf("CheckFile(%s): %v", name, err)
		}
		assertFixtureExpectations(t, src, r)
	}

	// Empty/comment-only file is clean; malformed YAML returns a parse error.
	empty := filepath.Join(t.TempDir(), "Taskfile.yml")
	if err := os.WriteFile(empty, []byte("# comment\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := diag.NewReporter()
	if err := pack.CheckFiles([]string{empty}, lint.DiffContext{}, r); err != nil {
		t.Fatal(err)
	}
	assertCounts(t, r, map[string]int{}, map[string]int{})

	bad := filepath.Join(t.TempDir(), "Taskfile.yml")
	if err := os.WriteFile(bad, []byte("tasks: [\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := pack.CheckFiles([]string{bad}, lint.DiffContext{}, diag.NewReporter()); err == nil {
		t.Fatal("expected YAML syntax error on malformed Taskfile")
	}
}

func TestShellAndPredicateHelpers(t *testing.T) {
	for _, tc := range []struct {
		src  string
		want bool
	}{
		{"! a | b", true},
		{"! a |& b", true},
		{"if ! a | b; then echo ok; fi", true},
		{"echo $(! a | b)", true},
		{"{{if .F}}! a | b{{end}}", true},
		{"! (a | b)", false},
		{"! { a | b; }", false},
		{"! test -e x", false},
		{`echo "! a | b"`, false},
		{"true # ! a | b", false},
		{"! a && b | c", false},
	} {
		if got, _ := hasNegatedPipeline(parseShell(tc.src)); got != tc.want {
			t.Errorf("hasNegatedPipeline(%q) = %v, want %v", tc.src, got, tc.want)
		}
	}

	for _, tc := range []struct {
		src  string
		want bool
	}{
		{"cmd >/dev/null", true},
		{"cmd 2>/dev/null", true},
		{"cmd &>/dev/null", true},
		{"cmd 1>>/dev/null", true},
		{"cmd 2>/dev/null | grep ok", true},
		{"a | b >/dev/null", true},
		{"tee >(cat >/dev/null)", true},
		{`[ "$(cmd 2>/dev/null)" = x ]`, true},
		{"{{if .Q}}cmd >/dev/null{{end}}", true},
		{"cmd </dev/null", false},
		{"test -e /dev/null", false},
		{"cmd # 2>/dev/null", false},
		{`[ -n "$(setup >/dev/null; emit)" ]`, false},
		{"cmd 2>&1 >/dev/null | grep err", false},
		{"cmd 2>/dev/null |& grep ok", false},
		{"diff <(setup >/dev/null; emit) x", false},
	} {
		if _, _, got := findRedundantDevNull(parseShell(tc.src)); got != tc.want {
			t.Errorf("findRedundantDevNull(%q) = %v, want %v", tc.src, got, tc.want)
		}
	}

	if !hasShellPipeline(parseShell("a |& b")) || !hasShellPipeline(parseShell("git ls-remote {{.R}}{{if .F}} | cut -f1{{end}}")) {
		t.Error("expected shell pipeline detection")
	}
	if hasShellPipeline(parseShell(`echo {{.A | default "b"}}`)) || hasShellPipeline(parseShell("test -f a || echo b")) {
		t.Error("unexpected shell pipeline on non-pipe command")
	}
	if parseShell("{{if .A}}if true; then{{end}} echo hi | cat {{if .A}}fi{{end}}") != nil {
		t.Error("expected split control-flow template to fail open (nil parse)")
	}

	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"*", "sub:*", true},
		{"sub:*", "sub:dev:*", true},
		{"*:*", "app:*", true},
		{"sub:dev:*", "sub:*", false},
		{"a*b", "sub:*", false},
	} {
		if got := globSubsumes(tc.a, tc.b); got != tc.want {
			t.Errorf("globSubsumes(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}

	for _, tc := range []struct {
		expr string
		want bool
	}{
		{".MATCH", true},
		{"index .MATCH 0", true},
		{".MATCHES", false},
		{".RESULT.MATCH", false},
		{`".MATCH"`, false},
		{"/* .MATCH */", false},
	} {
		if got := exprRefsMatch(tc.expr); got != tc.want {
			t.Errorf("exprRefsMatch(%q) = %v, want %v", tc.expr, got, tc.want)
		}
	}

	for _, tc := range []struct {
		inner string
		want  bool
	}{
		{" .X ", true},
		{" .X", true},
		{".X ", true},
		{"- .X ", true},
		{"-  .X  -", true},
		{".X", false},
		{"- .X -", false},
		{"-1", false},
	} {
		if got := hasSpacedTemplateDelims(tc.inner); got != tc.want {
			t.Errorf("hasSpacedTemplateDelims(%q) = %v, want %v", tc.inner, got, tc.want)
		}
	}

	for _, tc := range []struct {
		val           string
		inFlow, isKey bool
		want          bool
	}{
		{"main", false, false, true},
		{"val", true, false, true},
		{"build", false, true, true},
		{"", false, false, false},
		{"1", false, false, false},
		{"yes", false, false, false},
		{"12:30", false, false, false},
		{"{{.X}}", false, false, false},
		{"*", false, true, false},
		{"a,b", true, false, false},
	} {
		n := &yaml.Node{Kind: yaml.ScalarNode, Style: yaml.SingleQuotedStyle, Value: tc.val}
		if got := isUnnecessarySingleQuote(n, tc.inFlow, tc.isKey); got != tc.want {
			t.Errorf("isUnnecessarySingleQuote(%q, flow=%v, key=%v) = %v, want %v", tc.val, tc.inFlow, tc.isKey, got, tc.want)
		}
	}

	// Comments and rune literals inside Go templates do not break template scanning.
	const tmplSrc = `{{/* .MATCH "unclosed */}}echo {{eq .CH '"'}} {{ .SPACED }}`
	var spans []string
	forEachGoTemplate(tmplSrc, func(start, end, _ int) bool {
		spans = append(spans, tmplSrc[start:end])
		return true
	})
	if len(spans) != 3 || !hasSpacedTemplateDelims(spans[2][2:len(spans[2])-2]) {
		t.Errorf("unexpected template spans: %q", spans)
	}
}

func TestWorkspaceIncludesDiscoveryAndSkips(t *testing.T) {
	pack := New()
	ws := t.TempDir()
	if err := os.CopyFS(ws, os.DirFS(filepath.Join("testdata", "workspace"))); err != nil {
		t.Fatal(err)
	}

	// Full directory run finds all included leaks while leaving root Taskfile.yml clean.
	r := diag.NewReporter()
	if err := pack.RunTargets([]string{ws}, lint.DirOptions{}, r); err != nil {
		t.Fatal(err)
	}
	assertCounts(t, r,
		map[string]int{"taskfile/included-file-global-leak": 4},
		map[string]int{"taskfile/included-file-global-leak": 1},
	)

	// Subdirectory targeting and symlinked directories still resolve ancestor root includes.
	symOps := filepath.Join(t.TempDir(), "linked-ops")
	if err := os.Symlink(filepath.Join(ws, "ops"), symOps); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		dir       string
		errs, adv int
	}{
		{filepath.Join(ws, "taskfiles"), 2, 1},
		{filepath.Join(ws, "ops"), 1, 0},
		{filepath.Join(ws, "sub"), 1, 0},
		{symOps, 1, 0},
	} {
		r = diag.NewReporter()
		if err := pack.RunTargets([]string{tc.dir}, lint.DirOptions{}, r); err != nil {
			t.Fatal(err)
		}
		wantAdv := map[string]int{}
		if tc.adv > 0 {
			wantAdv["taskfile/included-file-global-leak"] = tc.adv
		}
		assertCounts(t, r, map[string]int{"taskfile/included-file-global-leak": tc.errs}, wantAdv)
	}

	// Skipped directories and unrelated YAMLs are ignored by both Run and CheckFiles.
	skippedPaths := []string{
		filepath.Join(ws, ".archive", "Taskfile.yml"),
		filepath.Join(ws, "vendor", "Taskfile.yml"),
		filepath.Join(ws, "openspec", "Taskfile.yml"),
		filepath.Join(ws, "testdata", "Taskfile.yml"),
		filepath.Join(ws, "docker-compose.yml"),
	}
	for _, p := range skippedPaths {
		copyFixture(t, filepath.Join("testdata", "errors.yml"), p)
	}
	r = diag.NewReporter()
	if err := pack.RunTargets([]string{ws}, lint.DirOptions{}, r); err != nil {
		t.Fatal(err)
	}
	assertCounts(t, r,
		map[string]int{"taskfile/included-file-global-leak": 4},
		map[string]int{"taskfile/included-file-global-leak": 1},
	)
	if _, err := exec.LookPath("git"); err == nil {
		if err := exec.Command("git", "init", "-q", ws).Run(); err != nil {
			t.Fatal(err)
		}
		r = diag.NewReporter()
		if err := pack.CheckFiles(skippedPaths, lint.DiffContext{}, r); err != nil {
			t.Fatal(err)
		}
		assertCounts(t, r, map[string]int{}, map[string]int{})

		// Git repo nested beneath an ancestor named `taskfiles/` is not misclassified as included.
		nested := filepath.Join(t.TempDir(), "taskfiles", "my-repo")
		copyFixture(t, filepath.Join("testdata", "workspace", "Taskfile.yml"), filepath.Join(nested, "Taskfile.yml"))
		copyFixture(t, filepath.Join("testdata", "errors.yml"), filepath.Join(nested, "docker-compose.yml"))
		if err := exec.Command("git", "init", "-q", nested).Run(); err != nil {
			t.Fatal(err)
		}
		r = diag.NewReporter()
		if err := pack.RunTargets([]string{nested}, lint.DirOptions{}, r); err != nil {
			t.Fatal(err)
		}
		assertCounts(t, r, map[string]int{}, map[string]int{})
	}

	// Standalone non-git directory named `taskfiles/` with its own root Taskfile.yml is not treated as included.
	standalone := copyFixture(t, filepath.Join("testdata", "workspace", "Taskfile.yml"), filepath.Join(t.TempDir(), "taskfiles", "Taskfile.yml"))
	r = diag.NewReporter()
	if err := pack.CheckFiles([]string{standalone}, lint.DiffContext{}, r); err != nil {
		t.Fatal(err)
	}
	assertCounts(t, r, map[string]int{}, map[string]int{})
}

func TestFastGateAdvisories(t *testing.T) {
	pack := New()
	for _, tc := range []struct {
		name    string
		yaml    string
		wantAdv map[string]int
	}{
		{
			"clean",
			"version: '3'\ntasks:\n  check:fast:\n    desc: Fast semantic checks\n    cmds: [go vet ./..., ruff check .]\n",
			map[string]int{},
		},
		{
			"internal-and-formatters",
			"version: '3'\ntasks:\n  check:fast:\n    internal: true\n    cmds: [biome ci, ruff format --check ., gofmt -l ., mise fmt --check, dprint check]\n",
			map[string]int{"taskfile/fast-gate-internal": 1, "taskfile/fast-gate-formatter": 5},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "Taskfile.yml")
			if err := os.WriteFile(p, []byte(tc.yaml), 0o600); err != nil {
				t.Fatal(err)
			}
			r := diag.NewReporter()
			if err := pack.CheckFiles([]string{p}, lint.DiffContext{}, r); err != nil {
				t.Fatal(err)
			}
			assertCounts(t, r, map[string]int{}, tc.wantAdv)
		})
	}
}

func TestScalarRuleOrderAndContext(t *testing.T) {
	path := filepath.Join(t.TempDir(), "Taskfile.yml")
	const src = `tasks:
  build:
    desc: 'Build'
    vars:
      FIRST: &ref {ref: .MATCH}
      SECOND: *ref
      THIRD: {ref: [.MATCH]}
    cmds: ['echo {{ .MATCH }}', 'a,b']
`
	if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	r := diag.NewReporter()
	if err := New().CheckFiles([]string{path}, lint.DiffContext{}, r); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, d := range r.Diagnostics() {
		got = append(got, fmt.Sprintf("%d:%d %s %s", d.Line, d.Col, d.Severity, d.RuleID))
	}
	want := []string{
		"5:25 error taskfile/builtin-var-collision",
		"8:12 error taskfile/builtin-var-collision",
		"3:11 advisory taskfile/unnecessary-single-quotes",
		"8:12 advisory taskfile/spaced-go-template",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("scalar context and order: %v", got)
	}
}

func TestLocalIncludeCycleAndLexicalBase(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "Taskfile.yml")
	child := filepath.Join(dir, "child.yml")
	real := filepath.Join(dir, "real", "include.yml")
	if err := os.Mkdir(filepath.Dir(real), 0o755); err != nil {
		t.Fatal(err)
	}
	for path, body := range map[string]string{
		root:  "includes: {ops: link.yml}\n",
		real:  "includes: {next: child.yml}\n",
		child: "includes: {back: Taskfile.yml}\n",
	} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(real, filepath.Join(dir, "link.yml")); err != nil {
		t.Fatal(err)
	}
	var resolver includeResolver
	got := resolver.includesOf(root)
	for _, p := range []string{real, child} {
		resolved, err := filepath.EvalSymlinks(p)
		if err != nil || !got[resolved] {
			t.Fatalf("missing %s: %v, %v", p, got, err)
		}
	}
	if len(got) != 2 {
		t.Fatalf("cycle should exclude root: %v", got)
	}
}

func TestShellSearchFirstOffset(t *testing.T) {
	if ok, line := hasNegatedPipeline(parseShell("echo ok\n! a |& b\n! c | d")); !ok || line != 1 {
		t.Fatalf("first negated pipe: %v at %d", ok, line)
	}
	if ok, _ := hasNegatedPipeline(nil); ok || hasShellPipeline(nil) {
		t.Fatal("nil shell parse matched a pipeline")
	}
}

package openspec_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/t-silvers/plumb/internal/diag"
	"github.com/t-silvers/plumb/internal/lint"
	"github.com/t-silvers/plumb/internal/packs/openspec"
)

func writeFile(t *testing.T, path, content string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func assertRulesAndHints(t *testing.T, r *diag.Reporter) {
	t.Helper()
	if len(r.Diagnostics()) == 0 {
		t.Fatal("expected at least one diagnostic")
	}
	for _, d := range r.Diagnostics() {
		if d.RuleID == "" {
			t.Errorf("diagnostic missing RuleID: %+v", d)
		}
		if d.Hint == "" {
			t.Errorf("diagnostic missing Hint: %+v", d)
		}
		if d.Path == "" {
			t.Errorf("diagnostic missing Path: %+v", d)
		}
	}
}

func hasRule(r *diag.Reporter, ruleID string) bool {
	for _, d := range r.Diagnostics() {
		if d.RuleID == ruleID {
			return true
		}
	}
	return false
}

func TestOpenSpecPackCleanAndFindings(t *testing.T) {
	clean := t.TempDir()
	writeFile(t, filepath.Join(clean, "openspec", "config.yaml"), "schema: spec-driven\ncontext: |\n  Local pipeline contracts.\n")
	writeFile(t, filepath.Join(clean, "Taskfile.yml"), "version: '3'\ntasks:\n  check:\n    cmds:\n      - openspec validate --all --strict\n")

	pack := openspec.Pack
	r := diag.NewReporter()
	err := pack.RunTargets([]string{clean}, lint.DirOptions{}, r)
	if err != nil || r.HasErrors() || len(r.Diagnostics()) > 0 {
		t.Fatalf("expected clean openspec repo: hasErr=%v err=%v out=%q", r.HasErrors(), err, r.String())
	}

	// Boilerplate config + missing Taskfile wiring.
	bad := t.TempDir()
	writeFile(t, filepath.Join(bad, "openspec", "config.yaml"), "schema: spec-driven\n# context: |\n#   Tech stack\n# rules:\n#   proposal:\n#     - Write all artifacts in Spanish\n")
	writeFile(t, filepath.Join(bad, "Taskfile.yml"), "version: '3'\ntasks:\n  lint:\n    cmds:\n      - pytest\n  check:\n    cmds:\n      - task: lint\n")

	r = diag.NewReporter()
	err = pack.RunTargets([]string{bad}, lint.DirOptions{}, r)
	if err != nil || !r.HasErrors() {
		t.Fatalf("expected openspec findings: hasErr=%v err=%v out=%q", r.HasErrors(), err, r.String())
	}
	assertRulesAndHints(t, r)
	for _, want := range []string{"config.yaml", "context", "_requires_openspec_validate_strict"} {
		if !strings.Contains(r.String(), want) {
			t.Errorf("missing %q in output:\n%s", want, r.String())
		}
	}
	for _, wantRule := range []string{"openspec/context-or-rules", "openspec/taskfile-validate-strict"} {
		if !hasRule(r, wantRule) {
			t.Errorf("missing rule %q in output:\n%s", wantRule, r.String())
		}
	}

	// Missing required schema! and missing Taskfile tasks! emit specific rule IDs and hints.
	missingReq := t.TempDir()
	writeFile(t, filepath.Join(missingReq, "openspec", "config.yaml"), "context: Project rules\n")
	writeFile(t, filepath.Join(missingReq, "Taskfile.yml"), "version: '3'\n")
	r = diag.NewReporter()
	err = pack.RunTargets([]string{missingReq}, lint.DirOptions{}, r)
	if err != nil || !r.HasErrors() {
		t.Fatalf("expected missing schema/tasks findings: hasErr=%v err=%v out=%q", r.HasErrors(), err, r.String())
	}
	assertRulesAndHints(t, r)
	if !hasRule(r, "openspec/schema-required") || !hasRule(r, "openspec/taskfile-tasks-required") {
		t.Fatalf("expected schema-required and taskfile-tasks-required:\n%s", r.String())
	}

	// Non-list cmds inside a declared tasks: section must NOT falsely report missing tasks:.
	badCmds := t.TempDir()
	writeFile(t, filepath.Join(badCmds, "openspec", "config.yaml"), "schema: spec-driven\ncontext: Valid\n")
	writeFile(t, filepath.Join(badCmds, "Taskfile.yml"), "version: '3'\ntasks:\n  check:\n    cmds: openspec validate --all --strict\n")
	r = diag.NewReporter()
	err = pack.RunTargets([]string{badCmds}, lint.DirOptions{}, r)
	if err != nil || !r.HasErrors() || hasRule(r, "openspec/taskfile-tasks-required") {
		t.Fatalf("non-list cmds must not misattribute to openspec/taskfile-tasks-required: err=%v out=%q", err, r.String())
	}
	assertRulesAndHints(t, r)

	// Non-openspec directory passes quietly.
	none := t.TempDir()
	writeFile(t, filepath.Join(none, "Taskfile.yml"), "version: '3'\n")
	r = diag.NewReporter()
	err = pack.RunTargets([]string{none}, lint.DirOptions{}, r)
	if err != nil || r.HasErrors() {
		t.Fatalf("expected non-openspec dir to pass: hasErr=%v err=%v out=%q", r.HasErrors(), err, r.String())
	}
}

func TestOpenSpecTaskfileShorthandTasks(t *testing.T) {
	pack := openspec.Pack

	// String shorthand alongside struct tasks, and string shorthand satisfying strict validation.
	strShorthand := t.TempDir()
	writeFile(t, filepath.Join(strShorthand, "openspec", "config.yaml"), "schema: spec-driven\ncontext: Shorthand tasks\n")
	writeFile(t, filepath.Join(strShorthand, "Taskfile.yml"), `version: '3'
tasks:
  lint:shell: .github/scripts/lint-shell.sh .
  lint:specs: openspec validate --all --strict
`)
	r := diag.NewReporter()
	if err := pack.RunTargets([]string{strShorthand}, lint.DirOptions{}, r); err != nil || r.HasErrors() || len(r.Diagnostics()) > 0 {
		t.Fatalf("string shorthand tasks should pass cleanly: err=%v out=%q", err, r.String())
	}

	// List shorthand tasks (both plain strings and {cmd: ...} items) satisfy strict validation.
	listShorthand := t.TempDir()
	writeFile(t, filepath.Join(listShorthand, "openspec", "config.yaml"), "schema: spec-driven\ncontext: List shorthand\n")
	writeFile(t, filepath.Join(listShorthand, "Taskfile.yml"), `version: '3'
tasks:
  lint:shell: .github/scripts/lint-shell.sh .
  check:
    - echo checking
    - cmd: openspec validate --all --strict
`)
	r = diag.NewReporter()
	if err := pack.RunTargets([]string{listShorthand}, lint.DirOptions{}, r); err != nil || r.HasErrors() || len(r.Diagnostics()) > 0 {
		t.Fatalf("list shorthand tasks should pass cleanly: err=%v out=%q", err, r.String())
	}

	// Singular `cmd:` inside a struct task also satisfies strict validation.
	singularCmd := t.TempDir()
	writeFile(t, filepath.Join(singularCmd, "openspec", "config.yaml"), "schema: spec-driven\ncontext: Singular cmd\n")
	writeFile(t, filepath.Join(singularCmd, "Taskfile.yml"), `version: '3'
tasks:
  lint:shell: .github/scripts/lint-shell.sh .
  check:
    desc: Validate specs
    cmd: openspec validate --all --strict
`)
	r = diag.NewReporter()
	if err := pack.RunTargets([]string{singularCmd}, lint.DirOptions{}, r); err != nil || r.HasErrors() || len(r.Diagnostics()) > 0 {
		t.Fatalf("singular struct cmd should pass cleanly: err=%v out=%q", err, r.String())
	}

	// String shorthand without strict validation still fails with openspec/taskfile-validate-strict.
	missingStrict := t.TempDir()
	writeFile(t, filepath.Join(missingStrict, "openspec", "config.yaml"), "schema: spec-driven\ncontext: Missing strict\n")
	writeFile(t, filepath.Join(missingStrict, "Taskfile.yml"), `version: '3'
tasks:
  lint:shell: .github/scripts/lint-shell.sh .
  check:
    - echo ok
`)
	r = diag.NewReporter()
	if err := pack.RunTargets([]string{missingStrict}, lint.DirOptions{}, r); err != nil || !r.HasErrors() || !hasRule(r, "openspec/taskfile-validate-strict") {
		t.Fatalf("expected openspec/taskfile-validate-strict for shorthand tasks missing validation: err=%v out=%q", err, r.String())
	}
	assertRulesAndHints(t, r)

	// Malformed task value (integer) must NOT misattribute to openspec/taskfile-tasks-required.
	malformed := t.TempDir()
	writeFile(t, filepath.Join(malformed, "openspec", "config.yaml"), "schema: spec-driven\ncontext: Malformed task\n")
	writeFile(t, filepath.Join(malformed, "Taskfile.yml"), "version: '3'\ntasks:\n  bad: 123\n")
	r = diag.NewReporter()
	if err := pack.RunTargets([]string{malformed}, lint.DirOptions{}, r); err != nil || !r.HasErrors() || hasRule(r, "openspec/taskfile-tasks-required") {
		t.Fatalf("malformed task value must not misattribute to openspec/taskfile-tasks-required: err=%v out=%q", err, r.String())
	}
	assertRulesAndHints(t, r)
}

func TestOpenSpecGitignoredSkippedAndTrackedEnforced(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	pack := openspec.Pack

	// Repo where openspec/ is gitignored: both CheckFile and Run skip invalid openspec/ and Taskfile.yml.
	ignoredRepo := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", ignoredRepo).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v (%s)", err, out)
	}
	writeFile(t, filepath.Join(ignoredRepo, ".gitignore"), "openspec/\n")
	ignoredCfg := writeFile(t, filepath.Join(ignoredRepo, "openspec", "config.yaml"), "schema: spec-driven\n")
	ignoredTF := writeFile(t, filepath.Join(ignoredRepo, "Taskfile.yml"), "version: '3'\ntasks:\n  lint: echo ok\n")

	r := diag.NewReporter()
	if err := pack.CheckFiles([]string{ignoredCfg}, lint.DiffContext{}, r); err != nil || r.HasErrors() || len(r.Diagnostics()) > 0 {
		t.Fatalf("CheckFile(openspec/config.yaml) should skip gitignored openspec/: err=%v out=%q", err, r.String())
	}
	r = diag.NewReporter()
	if err := pack.CheckFiles([]string{ignoredTF}, lint.DiffContext{}, r); err != nil || r.HasErrors() || len(r.Diagnostics()) > 0 {
		t.Fatalf("CheckFile(Taskfile.yml) should skip gitignored openspec/: err=%v out=%q", err, r.String())
	}
	r = diag.NewReporter()
	if err := pack.RunTargets([]string{ignoredRepo}, lint.DirOptions{}, r); err != nil || r.HasErrors() || len(r.Diagnostics()) > 0 {
		t.Fatalf("Run(dir) should skip gitignored openspec/: err=%v out=%q", err, r.String())
	}

	// Repo where openspec/ is NOT gitignored: both CheckFile and Run enforce rules.
	trackedRepo := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", trackedRepo).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v (%s)", err, out)
	}
	writeFile(t, filepath.Join(trackedRepo, ".gitignore"), "dist/\n")
	trackedCfg := writeFile(t, filepath.Join(trackedRepo, "openspec", "config.yaml"), "schema: spec-driven\n")
	trackedTF := writeFile(t, filepath.Join(trackedRepo, "Taskfile.yml"), "version: '3'\ntasks:\n  lint: echo ok\n")

	r = diag.NewReporter()
	if err := pack.CheckFiles([]string{trackedCfg}, lint.DiffContext{}, r); err != nil || !r.HasErrors() || !hasRule(r, "openspec/context-or-rules") {
		t.Fatalf("CheckFile(openspec/config.yaml) must enforce tracked openspec/: err=%v out=%q", err, r.String())
	}
	r = diag.NewReporter()
	if err := pack.CheckFiles([]string{trackedTF}, lint.DiffContext{}, r); err != nil || !r.HasErrors() || !hasRule(r, "openspec/taskfile-validate-strict") {
		t.Fatalf("CheckFile(Taskfile.yml) must enforce tracked openspec/: err=%v out=%q", err, r.String())
	}
	r = diag.NewReporter()
	if err := pack.RunTargets([]string{trackedRepo}, lint.DirOptions{}, r); err != nil || !r.HasErrors() || !hasRule(r, "openspec/context-or-rules") || !hasRule(r, "openspec/taskfile-validate-strict") {
		t.Fatalf("Run(dir) must enforce tracked openspec/: err=%v out=%q", err, r.String())
	}
}

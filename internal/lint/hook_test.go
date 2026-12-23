package lint_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/t-silvers/plumb/internal/diag"
	"github.com/t-silvers/plumb/internal/engine"
	"github.com/t-silvers/plumb/internal/lint"
	"github.com/t-silvers/plumb/internal/packs/biome"
	"github.com/t-silvers/plumb/internal/packs/dbt"
	"github.com/t-silvers/plumb/internal/packs/dlt"
	"github.com/t-silvers/plumb/internal/packs/mise"
	"github.com/t-silvers/plumb/internal/packs/openspec"
	"github.com/t-silvers/plumb/internal/packs/python"
	"github.com/t-silvers/plumb/internal/packs/report"
	"github.com/t-silvers/plumb/internal/packs/taskfile"
)

func gitRun(t *testing.T, dir string, args ...string) {
	t.Helper()
	if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v (%s)", args, err, out)
	}
}

func writeHookFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func runStopHook(t *testing.T, packs []lint.Pack, harness, payload string) (int, map[string]any, string) {
	t.Helper()
	var out, errBuf bytes.Buffer
	code := lint.Run([]string{"hook", "stop", "--harness", harness}, packs, []string{"cue", "betterleaks"}, engine.ScanSecrets, strings.NewReader(payload), &out, &errBuf)
	var decoded map[string]any
	if code == 0 {
		if err := json.Unmarshal(out.Bytes(), &decoded); err != nil {
			t.Fatalf("harness=%s invalid JSON stdout %q: %v", harness, out.String(), err)
		}
	}
	return code, decoded, errBuf.String()
}

func initHookRepo(t *testing.T) string {
	t.Helper()
	// A parent agent or Task process may itself be suppressing recursive hooks.
	t.Setenv("PLUMB_SKIP_STOP_HOOK", "")
	t.Setenv("PLUMB_SKIP_FAST_GATE", "")
	t.Setenv("PLUMB_FAST_GATE_TIMEOUT", "")
	tmp := t.TempDir()
	gitRun(t, tmp, "init", "-q", "-b", "main")
	gitRun(t, tmp, "config", "user.email", "test@example.com")
	gitRun(t, tmp, "config", "user.name", "Test")
	writeHookFile(t, filepath.Join(tmp, "mise.toml"), "[vars]\ndata_dir = \"{{ config_root }}/data\"\n")
	gitRun(t, tmp, "add", "mise.toml")
	gitRun(t, tmp, "commit", "-q", "-m", "base")
	return tmp
}

func TestHookStopCodexAndAntigravity(t *testing.T) {
	packs := []lint.Pack{dlt.Pack, mise.Pack}
	repo := initHookRepo(t)
	run := func(harness, payload string) (int, map[string]any, string) {
		t.Helper()
		return runStopHook(t, packs, harness, payload)
	}

	// Clean repo -> empty JSON object {}.
	code, resp, _ := run("codex", `{"cwd":"`+repo+`","stop_hook_active":false}`)
	if code != 0 || len(resp) != 0 {
		t.Fatalf("clean codex stop: code=%d resp=%v", code, resp)
	}

	writeHookFile(t, filepath.Join(repo, "pipe.py"), "import dlt\ndlt.pipeline('x', dev_mode=True)\n")

	// Codex gets strict 2-key {"decision":"block","reason":"..."}.
	code, resp, _ = run("codex", `{"cwd":"`+repo+`","stop_hook_active":false}`)
	if code != 0 || resp["decision"] != "block" || len(resp) != 2 || !strings.Contains(resp["reason"].(string), "dlt-hardcoded-dev-mode") {
		t.Fatalf("expected codex block, got code=%d resp=%v", code, resp)
	}

	// Loop guard: stop_hook_active=true returns {} even with findings present.
	code, resp, _ = run("codex", `{"cwd":"`+repo+`","stop_hook_active":true}`)
	if code != 0 || len(resp) != 0 {
		t.Fatalf("expected loop guard {}, got code=%d resp=%v", code, resp)
	}

	// Orchestrator bypass: PLUMB_SKIP_STOP_HOOK=1 returns {} even with findings present.
	t.Run("skip_env_bypass", func(t *testing.T) {
		t.Setenv("PLUMB_SKIP_STOP_HOOK", "1")
		code, resp, _ := run("codex", `{"cwd":"`+repo+`","stop_hook_active":false}`)
		if code != 0 || len(resp) != 0 {
			t.Fatalf("expected PLUMB_SKIP_STOP_HOOK=1 {}, got code=%d resp=%v", code, resp)
		}
		// Invalid harness still fails closed even when skip env is set.
		code, _, _ = run("unknown", `{}`)
		if code != 2 {
			t.Fatalf("expected exit 2 on unknown harness with PLUMB_SKIP_STOP_HOOK=1, got %d", code)
		}
	})

	// Antigravity reads workspacePaths fallback and returns strict {"decision":"continue","reason":"..."}.
	code, resp, _ = run("antigravity", `{"workspacePaths":["`+repo+`"],"terminationReason":"NO_TOOL_CALL","continuationActive":false}`)
	if code != 0 || resp["decision"] != "continue" || len(resp) != 2 || !strings.Contains(resp["reason"].(string), "dlt-hardcoded-dev-mode") {
		t.Fatalf("expected antigravity continue, got code=%d resp=%v", code, resp)
	}

	// Antigravity guards: continuationActive=true and USER_CANCELED both return {}.
	code, resp, _ = run("antigravity", `{"cwd":"`+repo+`","terminationReason":"NO_TOOL_CALL","continuationActive":true}`)
	if code != 0 || len(resp) != 0 {
		t.Fatalf("expected continuationActive guard {}, got code=%d resp=%v", code, resp)
	}
	code, resp, _ = run("antigravity", `{"cwd":"`+repo+`","terminationReason":"USER_CANCELED"}`)
	if code != 0 || len(resp) != 0 {
		t.Fatalf("expected USER_CANCELED guard {}, got code=%d resp=%v", code, resp)
	}

	// Non-git cwd returns {} silently.
	nonGit := t.TempDir()
	code, resp, _ = run("codex", `{"cwd":"`+nonGit+`"}`)
	if code != 0 || len(resp) != 0 {
		t.Fatalf("expected non-git {}, got code=%d resp=%v", code, resp)
	}

	// Unsupported harness fails closed (exit 2).
	code, _, _ = run("unknown", `{}`)
	if code != 2 {
		t.Fatalf("expected exit 2 on unknown harness, got %d", code)
	}
}

func TestHookStopExcludesAdvisoriesAloneAndWithErrors(t *testing.T) {
	packs := []lint.Pack{dlt.Pack, mise.Pack}
	repo := initHookRepo(t)

	writeHookFile(t, filepath.Join(repo, ".dlt", "config.toml"), "[runtime]\ndlthub_telemetry = false\n[load]\ndelete_completed_jobs = true\n[pipelines.promote]\ndestination_type = 'duckdb'\ndataset_name = 'mart'\n")
	gitRun(t, repo, "add", ".dlt/config.toml")
	gitRun(t, repo, "commit", "-q", "-m", "add dlt config")

	// Advisory-only change must NOT block either codex or antigravity.
	advPy := filepath.Join(repo, "warehouse.py")
	writeHookFile(t, advPy, "import dlt\np = dlt.pipeline('promote', destination='duckdb', dataset_name='mart')\n")
	for _, harness := range []string{"codex", "antigravity"} {
		if code, resp, errStr := runStopHook(t, packs, harness, `{"cwd":"`+repo+`"}`); code != 0 || len(resp) != 0 {
			t.Fatalf("harness=%s advisory-only change must return {}, got code=%d resp=%v err=%q", harness, code, resp, errStr)
		}
	}

	// Co-occurring errors block and strictly exclude the advisory.
	writeHookFile(t, advPy, "import dlt\np = dlt.pipeline('promote', destination='duckdb', dataset_name='mart', dev_mode=True)\n")
	writeHookFile(t, filepath.Join(repo, "mise.toml"), "[env]\nDATA = \"/Users/alice/bad\"\n")
	for _, tc := range []struct {
		harness  string
		decision string
	}{
		{"codex", "block"},
		{"antigravity", "continue"},
	} {
		code, resp, errStr := runStopHook(t, packs, tc.harness, `{"cwd":"`+repo+`"}`)
		if code != 0 || resp["decision"] != tc.decision {
			t.Fatalf("harness=%s expected %s, got code=%d resp=%v err=%q", tc.harness, tc.decision, code, resp, errStr)
		}
		reason, _ := resp["reason"].(string)
		for _, want := range []string{"dlt-hardcoded-dev-mode", "mise/portable-path", "hint:"} {
			if !strings.Contains(reason, want) {
				t.Errorf("harness=%s missing %q in stop-hook reason:\n%s", tc.harness, want, reason)
			}
		}
		for _, forbid := range []string{"dlt-pipeline-overrides-config", "advisory ["} {
			if strings.Contains(reason, forbid) {
				t.Errorf("harness=%s leaked advisory %q into stop-hook reason:\n%s", tc.harness, forbid, reason)
			}
		}
	}
}

func TestHookStopSkipsPureDBTPyproject(t *testing.T) {
	packs := []lint.Pack{python.Pack, mise.Pack}
	repo := initHookRepo(t)

	writeHookFile(t, filepath.Join(repo, "dbt_project.yml"), "name: warehouse\nversion: '1.0.0'\n")
	pyproject := filepath.Join(repo, "pyproject.toml")
	writeHookFile(t, pyproject, "[project]\nname = \"warehouse\"\nversion = \"0.1.0\"\n\n[tool.uv]\npackage = false\n")

	if code, resp, errStr := runStopHook(t, packs, "codex", `{"cwd":"`+repo+`"}`); code != 0 || len(resp) != 0 {
		t.Fatalf("pure-dbt pyproject.toml must not block stop hook: code=%d resp=%v err=%q", code, resp, errStr)
	}

	writeHookFile(t, pyproject, "[project]\nname = \"warehouse\"\n\n[tool.ruff.lint]\nselect = [\"E\", \"F\"]\n")
	if code, resp, errStr := runStopHook(t, packs, "codex", `{"cwd":"`+repo+`"}`); code != 0 || resp["decision"] != "block" || !strings.Contains(resp["reason"].(string), "python/ruff-no-bare-select") {
		t.Fatalf("dbt repo with [tool.ruff] must still block stop hook: code=%d resp=%v err=%q", code, resp, errStr)
	}
}

func TestHookStopPyprojectDiffScoping(t *testing.T) {
	packs := []lint.Pack{python.Pack, mise.Pack}
	repo := initHookRepo(t)
	stop := func(dir string) (map[string]any, string) {
		t.Helper()
		code, resp, errStr := runStopHook(t, packs, "codex", `{"cwd":"`+dir+`"}`)
		if code != 0 {
			t.Fatalf("hook stop exit %d: err=%q", code, errStr)
		}
		reason, _ := resp["reason"].(string)
		return resp, reason
	}

	base := "[project]\nname = \"legacy\"\nversion = \"0.5.0\"\n\n[tool.ruff.lint]\nselect = [\"E\", \"F\"]\n\n[tool.ty.src]\nexclude = [\"openspec\"]\n"
	rootPath := filepath.Join(repo, "pyproject.toml")
	writeHookFile(t, rootPath, base)
	gitRun(t, repo, "add", "pyproject.toml")
	gitRun(t, repo, "commit", "-q", "-m", "legacy pyproject")

	// Version-only bump doesn't block.
	writeHookFile(t, rootPath, strings.Replace(base, "0.5.0", "0.6.0", 1))
	if resp, _ := stop(repo); len(resp) != 0 {
		t.Fatalf("version bump should not block: %v", resp)
	}

	// Editing [tool.ruff.lint] blocks on ruff errors only (no untouched ty, no advisories).
	writeHookFile(t, rootPath, strings.Replace(base, `["E", "F"]`, `["E", "F", "I"]`, 1))
	resp, reason := stop(repo)
	if resp["decision"] != "block" {
		t.Fatalf("ruff edit should block: %v", resp)
	}
	for _, want := range []string{"python/ruff-no-bare-select", "python/ruff-require-b905", "python/ruff-require-perf401"} {
		if !strings.Contains(reason, want) {
			t.Errorf("missing %q:\n%s", want, reason)
		}
	}
	for _, forbid := range []string{"python/ty-exclude-agents", "python/ruff-require-c901", "advisory ["} {
		if strings.Contains(reason, forbid) {
			t.Errorf("unexpected %q:\n%s", forbid, reason)
		}
	}

	// Editing [tool.ty.src] blocks on ty only (untouched ruff downgraded).
	writeHookFile(t, rootPath, strings.Replace(base, `["openspec"]`, `["openspec", "dist"]`, 1))
	resp, reason = stop(repo)
	if resp["decision"] != "block" || !strings.Contains(reason, "python/ty-exclude-agents") || strings.Contains(reason, "python/ruff-") {
		t.Fatalf("ty-only edit should block only on ty: resp=%v", resp)
	}

	// Unborn HEAD (staged pyproject.toml before first commit) enforces full errors.
	unborn := t.TempDir()
	gitRun(t, unborn, "init", "-q", "-b", "main")
	writeHookFile(t, filepath.Join(unborn, "pyproject.toml"), "[project]\nname = \"unborn\"\n")
	gitRun(t, unborn, "add", "pyproject.toml")
	if resp, reason = stop(unborn); resp["decision"] != "block" || !strings.Contains(reason, "python/ruff-config-required") {
		t.Fatalf("unborn HEAD pyproject.toml should block: resp=%v", resp)
	}
}

func installFakeTask(t *testing.T, scriptBody string) string {
	t.Helper()
	binDir := t.TempDir()
	logFile := filepath.Join(t.TempDir(), "task.log")
	script := fmt.Sprintf("#!/bin/sh\necho \"$@\" >> %q\n%s\n", logFile, scriptBody)
	if err := os.WriteFile(filepath.Join(binDir, "task"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return logFile
}

// TestHookStopFastGate covers the real subprocess/OS boundaries of check:fast
// (pure YAML discovery and ANSI/size capping are unit-tested in fastgate_test.go).
func TestHookStopFastGate(t *testing.T) {
	packs := []lint.Pack{mise.Pack}
	const fastTaskfile = "version: '3'\ntasks:\n  check:fast:\n    desc: Fast checks\n    cmds:\n      - echo ok\n"

	t.Run("standalone-and-combined-with-deduped-plumb-and-env", func(t *testing.T) {
		repo := initHookRepo(t)
		writeHookFile(t, filepath.Join(repo, "Taskfile.yml"), fastTaskfile)
		logFile := installFakeTask(t, `printf 'SKIP=%s NOCOLOR=%s\n' "$PLUMB_SKIP_STOP_HOOK" "$NO_COLOR"; exit 1`)

		// Fast gate failing alone blocks without a "plumb found issues" section.
		code, resp, errStr := runStopHook(t, packs, "codex", `{"cwd":"`+repo+`"}`)
		reason, _ := resp["reason"].(string)
		if code != 0 || resp["decision"] != "block" || errStr != "" || strings.Contains(reason, "plumb found issues") || !strings.Contains(reason, "SKIP=1 NOCOLOR=1") {
			t.Fatalf("standalone fast gate mismatch: code=%d resp=%v err=%q", code, resp, errStr)
		}

		// Co-occurring plumb errors (two identical mise/portable-path hits) combine with fast gate
		// in one response and verify Stop-hook hint deduplication end-to-end.
		writeHookFile(t, filepath.Join(repo, "mise.toml"), "[env]\nA = \"/Users/alice/a\"\nB = \"/Users/alice/b\"\n")
		code, resp, errStr = runStopHook(t, packs, "antigravity", `{"cwd":"`+repo+`"}`)
		if code != 0 || resp["decision"] != "continue" || errStr != "" {
			t.Fatalf("expected continue combining plumb + check:fast, got code=%d resp=%v err=%q", code, resp, errStr)
		}
		reason, _ = resp["reason"].(string)
		for _, want := range []string{"[mise/portable-path]", "fast gate 'task check:fast' failed", "SKIP=1 NOCOLOR=1"} {
			if !strings.Contains(reason, want) {
				t.Errorf("missing %q in:\n%s", want, reason)
			}
		}
		if c := strings.Count(reason, "Use {{ config_root }} or relative paths"); c != 1 {
			t.Errorf("expected deduplicated hint once in stop-hook prompt, got %d:\n%s", c, reason)
		}
		if logged, err := os.ReadFile(logFile); err != nil || !strings.Contains(string(logged), "-t ") || !strings.Contains(string(logged), "-d ") || !strings.Contains(string(logged), "check:fast") {
			t.Fatalf("unexpected task invocation log=%q err=%v", string(logged), err)
		}
	})

	t.Run("no-subprocess-when-absent-skipped-or-internal", func(t *testing.T) {
		for _, tc := range []struct {
			name, tf, skipEnv, wantWarn string
		}{
			{"absent", "version: '3'\ntasks:\n  lint: echo ok\n", "", ""},
			{"skip-env", fastTaskfile, "1", ""},
			{"internal", "version: '3'\ntasks:\n  check:fast:\n    internal: true\n    cmds: [exit 1]\n", "", "internal: true"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				repo := initHookRepo(t)
				writeHookFile(t, filepath.Join(repo, "Taskfile.yml"), tc.tf)
				logFile := installFakeTask(t, "exit 1")
				if tc.skipEnv != "" {
					t.Setenv("PLUMB_SKIP_FAST_GATE", tc.skipEnv)
				}
				code, resp, errStr := runStopHook(t, packs, "codex", `{"cwd":"`+repo+`"}`)
				if code != 0 || len(resp) != 0 || (tc.wantWarn != "" && !strings.Contains(errStr, tc.wantWarn)) {
					t.Fatalf("got code=%d resp=%v err=%q", code, resp, errStr)
				}
				if _, err := os.Stat(logFile); !os.IsNotExist(err) {
					t.Fatalf("task must not be spawned for %s", tc.name)
				}
			})
		}
	})

	t.Run("timeout-kills-grandchild-pgroup-and-fails-open", func(t *testing.T) {
		repo := initHookRepo(t)
		writeHookFile(t, filepath.Join(repo, "Taskfile.yml"), fastTaskfile)
		installFakeTask(t, "sleep 30 &\nwait")
		t.Setenv("PLUMB_FAST_GATE_TIMEOUT", "150ms")

		start := time.Now()
		code, resp, errStr := runStopHook(t, packs, "codex", `{"cwd":"`+repo+`"}`)
		if code != 0 || len(resp) != 0 || !strings.Contains(errStr, "timed out") || time.Since(start) > 3*time.Second {
			t.Fatalf("timeout cleanup failed: elapsed=%s code=%d resp=%v err=%q", time.Since(start), code, resp, errStr)
		}
	})

	t.Run("missing-task-warns-and-keeps-plumb-errors", func(t *testing.T) {
		repo := initHookRepo(t)
		writeHookFile(t, filepath.Join(repo, "Taskfile.yml"), fastTaskfile)
		writeHookFile(t, filepath.Join(repo, "mise.toml"), "[env]\nBAD = \"/Users/alice/bad\"\n")
		gitBin, err := exec.LookPath("git")
		if err != nil {
			t.Fatal(err)
		}
		gitOnlyDir := t.TempDir()
		if err := os.Symlink(gitBin, filepath.Join(gitOnlyDir, "git")); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", gitOnlyDir)

		code, resp, errStr := runStopHook(t, packs, "codex", `{"cwd":"`+repo+`"}`)
		if code != 0 || resp["decision"] != "block" || !strings.Contains(errStr, "not found on PATH") {
			t.Fatalf("missing task should fail open with warning and keep plumb errors: code=%d resp=%v err=%q", code, resp, errStr)
		}
	})
}

func TestStopInputAndBypass(t *testing.T) {
	repo := initHookRepo(t)
	writeHookFile(t, filepath.Join(repo, "mise.toml"), "[env]\nBAD = \"/Users/alice/bad\"\n")
	t.Chdir(repo)
	packs := []lint.Pack{mise.Pack}
	for _, tc := range []struct{ skip, input, decision, warning string }{
		{"", " \t\n", "block", ""},
		{"", "{} {}", "", "invalid hook JSON"},
		{"", "{", "", "invalid hook JSON"},
		{" TrUe ", "{", "", ""},
		{"yes", "{}", "block", ""},
		{"t", "{}", "block", ""},
		{"", `{"cwd":"` + repo + `","workspacePaths":["/missing"],"terminationReason":"USER_CANCELED"}`, "block", ""},
	} {
		t.Setenv("PLUMB_SKIP_STOP_HOOK", tc.skip)
		code, resp, stderr := runStopHook(t, packs, "claude", tc.input)
		decision, _ := resp["decision"].(string)
		if code != 0 || decision != tc.decision || (decision == "" && len(resp) != 0) || (tc.warning == "" && stderr != "") || !strings.Contains(stderr, tc.warning) {
			t.Fatalf("%+v: %d %v %q", tc, code, resp, stderr)
		}
	}
	t.Setenv("PLUMB_SKIP_STOP_HOOK", "1")
	in := strings.NewReader("unconsumed")
	var out, stderr bytes.Buffer
	code := lint.Run([]string{"hook", "stop", "--harness", "codex"}, packs, nil, nil, in, &out, &stderr)
	if code != 0 || in.Len() != len("unconsumed") || out.String() != "{}\n" || stderr.Len() != 0 {
		t.Fatalf("bypass read input or changed output: %d %d %q %q", code, in.Len(), out.String(), stderr.String())
	}
}

func TestStopRetainsFindingsAndGateAfterOperationalError(t *testing.T) {
	repo := initHookRepo(t)
	writeHookFile(t, filepath.Join(repo, "Taskfile.yml"), "tasks: {check:fast: echo ok}\n")
	writeHookFile(t, filepath.Join(repo, "mise.toml"), "[env]\nBAD = \"/Users/alice/bad\"\n")
	installFakeTask(t, "echo gate-output; exit 1")
	scan := func(string, *diag.Reporter) error { return fmt.Errorf("scanner unavailable") }
	var out, stderr bytes.Buffer
	code := lint.Run([]string{"hook", "stop", "--harness", "codex"}, []lint.Pack{mise.Pack}, nil, scan, strings.NewReader(`{"cwd":"`+repo+`"}`), &out, &stderr)
	if code != 0 || !strings.Contains(stderr.String(), "warning: plumb hook skipped ((secrets): scanner unavailable)") || !strings.Contains(out.String(), "[mise/portable-path]") || !strings.Contains(out.String(), "gate-output") {
		t.Fatalf("partial findings and gate: %d %q %q", code, out.String(), stderr.String())
	}
}

func TestHookStopTurnStartMtimeScoping(t *testing.T) {
	packs := []lint.Pack{dlt.Pack, mise.Pack}
	const fastTaskfile = "version: '3'\ntasks:\n  check:fast:\n    desc: Fast checks\n    cmds:\n      - echo ok\n"
	writeTP := func(lines ...string) string {
		t.Helper()
		p := filepath.Join(t.TempDir(), "transcript.jsonl")
		writeHookFile(t, p, strings.Join(lines, "\n")+"\n")
		return p
	}
	payload := func(fields map[string]any) string {
		t.Helper()
		b, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	t.Run("pre-existing dirty files are excluded and skip check:fast across all harnesses", func(t *testing.T) {
		repo := initHookRepo(t)
		tfPath := filepath.Join(repo, "Taskfile.yml")
		badPath := filepath.Join(repo, "mise.toml")
		writeHookFile(t, tfPath, fastTaskfile)
		writeHookFile(t, badPath, "[env]\nBAD = \"/Users/alice/bad\"\n")
		turnStart := time.Now().UTC().Truncate(time.Second)
		old := turnStart.Add(-30 * time.Second)
		for _, p := range []string{tfPath, badPath} {
			if err := os.Chtimes(p, old, old); err != nil {
				t.Fatal(err)
			}
		}
		logFile := installFakeTask(t, "echo should-not-run; exit 1")
		ts := turnStart.Format(time.RFC3339)

		for _, tc := range []struct {
			harness, key string
			lines        []string
		}{
			{"antigravity", "transcriptPath", []string{
				`{"source":"USER_EXPLICIT","type":"USER_INPUT","created_at":"` + ts + `"}`,
				`{"source":"MODEL","type":"PLANNER_RESPONSE","thinking":"` + strings.Repeat("a", 128<<10) + `"}`,
			}},
			{"codex", "transcript_path", []string{
				`{"timestamp":"` + ts + `","type":"event_msg","payload":{"type":"task_started","turn_id":"t1"}}`,
			}},
			{"claude", "transcript_path", []string{
				`{"type":"user","timestamp":"` + ts + `","message":{"role":"user","content":"explain"}}`,
			}},
		} {
			code, resp, errStr := runStopHook(t, packs, tc.harness, payload(map[string]any{
				"cwd": repo, tc.key: writeTP(tc.lines...), "terminationReason": "NO_TOOL_CALL",
			}))
			if code != 0 || len(resp) != 0 || errStr != "" {
				t.Fatalf("harness=%s old dirty files must return {}, got code=%d resp=%v err=%q", tc.harness, code, resp, errStr)
			}
		}
		if _, err := os.Stat(logFile); !os.IsNotExist(err) {
			t.Fatal("check:fast must not spawn when all dirty files predate turnStart")
		}
	})

	t.Run("fresh edits block while unrelated pre-existing dirty files are ignored", func(t *testing.T) {
		repo := initHookRepo(t)
		badOld := filepath.Join(repo, "mise.toml")
		goodNew := filepath.Join(repo, "clean.py")
		writeHookFile(t, badOld, "[env]\nBAD = \"/Users/alice/bad\"\n")
		writeHookFile(t, goodNew, "x = 1\n")

		turnStart := time.Now().UTC().Truncate(time.Second)
		old, fresh := turnStart.Add(-30*time.Second), turnStart.Add(2*time.Second)
		if err := os.Chtimes(badOld, old, old); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(goodNew, fresh, fresh); err != nil {
			t.Fatal(err)
		}
		tp := writeTP(`{"source":"USER_EXPLICIT","type":"USER_INPUT","created_at":"` + turnStart.Format(time.RFC3339) + `"}`)

		// Only clean.py was modified this turn -> {} without blaming pre-existing mise.toml.
		code, resp, _ := runStopHook(t, packs, "antigravity", payload(map[string]any{
			"cwd": repo, "transcriptPath": tp, "terminationReason": "NO_TOOL_CALL",
		}))
		if code != 0 || len(resp) != 0 {
			t.Fatalf("clean fresh edit must not blame old dirty mise.toml: code=%d resp=%v", code, resp)
		}

		// Touching a failing file in this turn blocks normally.
		badNew := filepath.Join(repo, "pipe.py")
		writeHookFile(t, badNew, "import dlt\ndlt.pipeline('x', dev_mode=True)\n")
		if err := os.Chtimes(badNew, fresh, fresh); err != nil {
			t.Fatal(err)
		}
		code, resp, _ = runStopHook(t, packs, "antigravity", payload(map[string]any{
			"cwd": repo, "transcriptPath": tp, "terminationReason": "NO_TOOL_CALL",
		}))
		reason, _ := resp["reason"].(string)
		if code != 0 || resp["decision"] != "continue" || !strings.Contains(reason, "dlt-hardcoded-dev-mode") || strings.Contains(reason, "mise/portable-path") {
			t.Fatalf("expected continue for fresh pipe.py only, got code=%d resp=%v", code, resp)
		}
	})

	t.Run("missing, malformed, or unrecognized transcripts fall back to changedFilesIn", func(t *testing.T) {
		repo := initHookRepo(t)
		badPath := filepath.Join(repo, "mise.toml")
		writeHookFile(t, badPath, "[env]\nBAD = \"/Users/alice/bad\"\n")
		old := time.Now().Add(-time.Hour)
		if err := os.Chtimes(badPath, old, old); err != nil {
			t.Fatal(err)
		}
		for _, tp := range []string{
			filepath.Join(t.TempDir(), "missing.jsonl"),
			writeTP(`{"source":"USER_EXPLICIT","type":"USER_INPUT","created_at":"2026-12-22T16:30:00Z"}`, `{broken`),
			writeTP(`{"unrelated":true}`),
			writeTP(`{"source":"USER_EXPLICIT","type":"USER_INPUT"}`),
		} {
			code, resp, _ := runStopHook(t, packs, "antigravity", payload(map[string]any{
				"cwd": repo, "transcriptPath": tp, "terminationReason": "NO_TOOL_CALL",
			}))
			if code != 0 || resp["decision"] != "continue" || !strings.Contains(resp["reason"].(string), "mise/portable-path") {
				t.Fatalf("fallback failed for %s: code=%d resp=%v", tp, code, resp)
			}
		}
	})
}

func TestHookStopRespectsPackSkipDir(t *testing.T) {
	packs := []lint.Pack{
		biome.Pack, dbt.Pack, dlt.Pack, mise.Pack,
		openspec.Pack, python.Pack, report.Pack, taskfile.New(),
	}

	t.Run("ignores mise lock sidecar pyproject while still scanning secrets in .github", func(t *testing.T) {
		repo := initHookRepo(t)
		lockDir := filepath.Join(repo, ".mise", "locks", "pypi-check-jsonschema", "0.40.0")
		writeHookFile(t, filepath.Join(lockDir, "pyproject.toml"), "[project]\nname = \"mise-lock\"\nversion = \"0.1.0\"\ndependencies = [\"check-jsonschema==0.40.0\"]\n")
		writeHookFile(t, filepath.Join(lockDir, "uv.lock"), "version = 1\nrevision = 3\n")

		for _, harness := range []string{"antigravity", "codex"} {
			if code, resp, errStr := runStopHook(t, packs, harness, `{"cwd":"`+repo+`"}`); code != 0 || len(resp) != 0 || errStr != "" {
				t.Fatalf("harness=%s .mise/locks pyproject.toml must not block: code=%d resp=%v err=%q", harness, code, resp, errStr)
			}
		}

		// Secret scanning in git-scoped mode still catches secrets inside tracked/untracked hidden dirs like .github/.
		fakePAT := "ghp_" + "aB3dE5fG7hI9jK1mN3pQ5rS7tU9vW1xY3zA5"
		writeHookFile(t, filepath.Join(repo, ".github", "workflows", "ci.yml"), "env:\n  GITHUB_TOKEN: "+fakePAT+"\n")
		code, resp, errStr := runStopHook(t, packs, "antigravity", `{"cwd":"`+repo+`"}`)
		reason, _ := resp["reason"].(string)
		if code != 0 || resp["decision"] != "continue" || !strings.Contains(reason, "secrets/github-pat") || errStr != "" {
			t.Fatalf("expected secret in .github/workflows/ci.yml to block: code=%d resp=%v err=%q", code, resp, errStr)
		}
	})

	t.Run("checks root files and dotfiles even when repo lives inside a hidden outer directory", func(t *testing.T) {
		t.Setenv("PLUMB_SKIP_STOP_HOOK", "")
		t.Setenv("PLUMB_SKIP_FAST_GATE", "")
		repo := filepath.Join(t.TempDir(), ".outer", "repo")
		if err := os.MkdirAll(repo, 0o755); err != nil {
			t.Fatal(err)
		}
		gitRun(t, repo, "init", "-q", "-b", "main")
		gitRun(t, repo, "config", "user.email", "test@example.com")
		gitRun(t, repo, "config", "user.name", "Test")
		writeHookFile(t, filepath.Join(repo, "mise.toml"), "[vars]\ndata_dir = \"{{ config_root }}/data\"\n")
		gitRun(t, repo, "add", "mise.toml")
		gitRun(t, repo, "commit", "-q", "-m", "base")

		// .mise/locks sidecar inside hidden outer repo is still skipped.
		writeHookFile(t, filepath.Join(repo, ".mise", "locks", "pypi-tool", "1.0.0", "pyproject.toml"), "[project]\nname = \"mise-lock\"\n")
		if code, resp, errStr := runStopHook(t, packs, "antigravity", `{"cwd":"`+repo+`"}`); code != 0 || len(resp) != 0 || errStr != "" {
			t.Fatalf("expected .mise/locks sidecar to pass in hidden outer dir: code=%d resp=%v err=%q", code, resp, errStr)
		}

		// Broken root pyproject.toml and root dotfile .mise.toml are still checked.
		writeHookFile(t, filepath.Join(repo, "pyproject.toml"), "[project]\nname = \"demo\"\n")
		writeHookFile(t, filepath.Join(repo, ".mise.toml"), "[env]\nDATA = \"/Users/alice/bad\"\n")
		code, resp, errStr := runStopHook(t, packs, "antigravity", `{"cwd":"`+repo+`"}`)
		reason, _ := resp["reason"].(string)
		if code != 0 || resp["decision"] != "continue" || errStr != "" {
			t.Fatalf("expected broken root files in hidden outer repo to block: code=%d resp=%v err=%q", code, resp, errStr)
		}
		for _, want := range []string{"python/ruff-config-required", "mise/portable-path"} {
			if !strings.Contains(reason, want) {
				t.Errorf("missing %q in stop-hook reason:\n%s", want, reason)
			}
		}
	})

	t.Run("preserves pack dot-dir allowlists and skips nested hidden ancestors", func(t *testing.T) {
		repo := initHookRepo(t)

		// Nested .habit-hooks under .mise is skipped because .mise is skipped.
		writeHookFile(t, filepath.Join(repo, ".mise", ".habit-hooks", "config.toml"), "plugins = [\"python\"]\n")
		if code, resp, errStr := runStopHook(t, packs, "codex", `{"cwd":"`+repo+`"}`); code != 0 || len(resp) != 0 || errStr != "" {
			t.Fatalf("expected nested .mise/.habit-hooks/config.toml to be skipped: code=%d resp=%v err=%q", code, resp, errStr)
		}

		// Direct pack-allowed dot-dirs still block when invalid.
		for _, tc := range []struct {
			relPath, body, wantRule string
		}{
			{filepath.Join(".habit-hooks", "config.toml"), "plugins = [\"python\"]\n", "python/habit-hooks-files-required"},
			{filepath.Join(".dlt", "config.toml"), "[runtime]\ndlthub_telemetry = true\n", "dlt/telemetry-disabled"},
			{filepath.Join(".dbt", "profiles.yml"), "demo:\n  target: dev\n  outputs:\n    dev:\n      type: duckdb\n      path: /Users/alice/db.duckdb\n", "dbt/portable-path"},
		} {
			p := filepath.Join(repo, tc.relPath)
			writeHookFile(t, p, tc.body)
			code, resp, errStr := runStopHook(t, packs, "codex", `{"cwd":"`+repo+`"}`)
			reason, _ := resp["reason"].(string)
			if code != 0 || resp["decision"] != "block" || !strings.Contains(reason, tc.wantRule) || errStr != "" {
				t.Fatalf("%s expected %s, got code=%d resp=%v err=%q", tc.relPath, tc.wantRule, code, resp, errStr)
			}
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
		}
	})
}

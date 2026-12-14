package lint_test

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/t-silvers/plumb/internal/engine"
	"github.com/t-silvers/plumb/internal/lint"
	"github.com/t-silvers/plumb/internal/packs/dlt"
	"github.com/t-silvers/plumb/internal/packs/mise"
	"github.com/t-silvers/plumb/internal/packs/python"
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
	packs := []lint.Pack{dlt.New(), mise.New()}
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
	packs := []lint.Pack{dlt.New(), mise.New()}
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
	packs := []lint.Pack{python.New(), mise.New()}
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
	packs := []lint.Pack{python.New(), mise.New()}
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

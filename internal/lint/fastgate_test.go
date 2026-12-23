package lint

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestFindFastGateTask(t *testing.T) {
	write := func(dir, rel, content string) {
		t.Helper()
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	cases := []struct {
		name         string
		files        map[string]string
		wantFound    bool
		wantInternal bool
	}{
		{"absent", map[string]string{"Taskfile.yml": "version: '3'\ntasks:\n  lint: echo ok\n"}, false, false},
		{"public-root", map[string]string{"Taskfile.yml": "version: '3'\ntasks:\n  check:fast:\n    desc: Fast\n    cmds: [echo ok]\n"}, true, false},
		{"internal-root", map[string]string{"Taskfile.yml": "version: '3'\ntasks:\n  check:fast:\n    internal: true\n    cmds: [echo ok]\n"}, true, true},
		{"include-check-ns", map[string]string{
			"Taskfile.yml":        "version: '3'\nincludes:\n  check: ./taskfiles/check.yml\n",
			"taskfiles/check.yml": "version: '3'\ntasks:\n  fast:\n    desc: Fast\n    cmds: [echo ok]\n",
		}, true, false},
		{"include-flatten", map[string]string{
			"Taskfile.yml":         "version: '3'\nincludes:\n  shared:\n    taskfile: ./taskfiles/shared.yml\n    flatten: true\n",
			"taskfiles/shared.yml": "version: '3'\ntasks:\n  check:fast:\n    desc: Fast\n    cmds: [echo ok]\n",
		}, true, false},
		{"empty-task", map[string]string{"Taskfile.yml": "tasks:\n  check:fast:\n"}, true, false},
		{"first-declaration", map[string]string{"Taskfile.yml": "tasks:\n  check:fast: echo ok\n  check:fast: {internal: true}\n"}, true, false},
		{"alias-and-trimmed-bool", map[string]string{"Taskfile.yml": "base: &base {internal: ' tRuE '}\ntasks: {check:fast: *base}\n"}, true, true},
		{"first-filename", map[string]string{"Taskfile.yml": "tasks: {}\n", "Taskfile.yaml": "tasks: {check:fast: echo ok}\n"}, false, false},
		{"malformed-primary", map[string]string{"Taskfile.yml": "tasks: [", "taskfile.yaml": "tasks: {check:fast: echo ok}\n"}, false, false},
		{"internal-directory-include", map[string]string{
			"Taskfile.yml":      "def: &local {taskfile: ./ops, internal: true}\nincludes: {check: *local}\n",
			"ops/taskfile.yaml": "tasks: {fast: echo ok}\n",
		}, true, true},
		{"no-recursion", map[string]string{
			"Taskfile.yml": "includes: {check: one.yml}\n",
			"one.yml":      "includes: {nested: {taskfile: two.yml, flatten: true}}\n",
			"two.yml":      "tasks: {fast: echo ok}\n",
		}, false, false},
		{"unrelated-namespace", map[string]string{
			"Taskfile.yml": "includes: {other: one.yml}\n",
			"one.yml":      "tasks: {check:fast: echo ok}\n",
		}, false, false},
		{"bad-include", map[string]string{
			"Taskfile.yml": "includes: {check: one.yml}\n",
			"one.yml":      "tasks: [",
		}, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			for rel, body := range tc.files {
				write(root, rel, body)
			}
			_, found, internal := findFastGateTask(root)
			if found != tc.wantFound || internal != tc.wantInternal {
				t.Fatalf("got found=%v internal=%v, want %v/%v", found, internal, tc.wantFound, tc.wantInternal)
			}
		})
	}

	// Never climbs above repoRoot to an ancestor Taskfile.
	parent := t.TempDir()
	write(parent, "Taskfile.yml", "version: '3'\ntasks:\n  check:fast: echo ok\n")
	child := filepath.Join(parent, "subrepo")
	if err := os.MkdirAll(child, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := findFastGateTask(child); found {
		t.Fatal("findFastGateTask must not climb above repoRoot")
	}
}

func TestCapFastGateOutput(t *testing.T) {
	// Empty output emits actionable fallback.
	if got := capFastGateOutput([]byte("\x1b[31m   \n\x1b[0m"), false); !strings.Contains(got, "no output") {
		t.Fatalf("unexpected empty fallback: %q", got)
	}

	// Strips ANSI and truncates past 40 lines.
	var lines strings.Builder
	for i := 1; i <= 50; i++ {
		fmt.Fprintf(&lines, "\x1b[31mline %d\x1b[0m\n", i)
	}
	got := capFastGateOutput([]byte(lines.String()), false)
	if strings.Contains(got, "\x1b[") || !strings.Contains(got, "line 40") || strings.Contains(got, "line 41") || !strings.Contains(got, "run 'task check:fast'") {
		t.Fatalf("line-cap/ANSI mismatch:\n%s", got)
	}

	// Truncates past 4 KiB on a valid UTF-8 boundary (3-byte rune '€' straddling 4096).
	longUTF8 := strings.Repeat("a", fastGateMaxSurfacedBytes-1) + "€€€"
	got = capFastGateOutput([]byte(longUTF8), false)
	body, footer, hasFooter := strings.Cut(got, "\n... (truncated")
	if !hasFooter || !strings.Contains(footer, "task check:fast") || len(body) > fastGateMaxSurfacedBytes || !utf8.ValidString(body) {
		t.Fatalf("UTF-8 4 KiB cap failed: hasFooter=%v len=%d validUTF8=%v", hasFooter, len(body), utf8.ValidString(body))
	}

	// limitedBuffer discards bytes past cap without returning a short-write error to os/exec,
	// and propagates readTruncated into the surfaced truncation footer.
	lb := &limitedBuffer{max: 8}
	if n, err := lb.Write([]byte("12345")); err != nil || n != 5 {
		t.Fatalf("first Write: n=%d err=%v", n, err)
	}
	if n, err := lb.Write([]byte("67890abcde")); err != nil || n != 10 {
		t.Fatalf("overflow Write must return full len(p), nil: n=%d err=%v", n, err)
	}
	raw, readTrunc := lb.buf.Bytes(), lb.truncated
	if string(raw) != "12345678" || !readTrunc || !strings.Contains(capFastGateOutput(raw, readTrunc), "truncated") {
		t.Fatalf("limitedBuffer mismatch: raw=%q readTrunc=%v", string(raw), readTrunc)
	}
}

func TestLimitedBufferAtCapacity(t *testing.T) {
	b := &limitedBuffer{max: 8}
	for i, s := range []string{"12345678", "", "more", "still draining"} {
		n, err := b.Write([]byte(s))
		if n != len(s) || err != nil || b.buf.String() != "12345678" || b.truncated != (i >= 2) {
			t.Fatalf("write %d: n=%d err=%v retained=%q truncated=%v", i, n, err, b.buf.String(), b.truncated)
		}
	}
}

func TestLimitedBufferSharedCommandStreams(t *testing.T) {
	b := &limitedBuffer{max: fastGateReadCapBytes}
	cmd := exec.Command("sh", "-c", `
  (i=0; while [ "$i" -lt 1000 ]; do printf o; i=$((i+1)); done) &
  (i=0; while [ "$i" -lt 1000 ]; do printf e >&2; i=$((i+1)); done) &
  wait
 `)
	cmd.Stdout, cmd.Stderr = b, b
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	got := b.buf.String()
	if b.truncated || len(got) != 2000 || strings.Count(got, "o") != 1000 || strings.Count(got, "e") != 1000 {
		t.Fatalf("combined streams: %d bytes, truncated=%v", len(got), b.truncated)
	}
}

func TestInvalidFastGateTimeout(t *testing.T) {
	for _, value := range []string{"bad", "0s", "-1ms"} {
		t.Setenv("PLUMB_FAST_GATE_TIMEOUT", value)
		var stderr strings.Builder
		if got := resolveFastGateTimeout(&stderr); got != 15*time.Second || !strings.Contains(stderr.String(), "ignoring invalid PLUMB_FAST_GATE_TIMEOUT") {
			t.Fatalf("%q: timeout=%s stderr=%q", value, got, stderr.String())
		}
	}
}

func TestBuildFastGateEnvXDGTaskRCFallback(t *testing.T) {
	writeFile := func(path string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("remote:\n  trusted-hosts: [raw.githubusercontent.com]\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	getXDG := func(env []string) (vals []string) {
		for _, kv := range env {
			if val, ok := strings.CutPrefix(kv, "XDG_CONFIG_HOME="); ok {
				vals = append(vals, val)
			}
		}
		return vals
	}

	t.Run("injects-when-unset-and-xdg-taskrc-yml-present", func(t *testing.T) {
		home := t.TempDir()
		nativeCfg := filepath.Join(home, "Library", "Application Support")
		xdgCfg := filepath.Join(home, ".config")
		writeFile(filepath.Join(xdgCfg, "task", "taskrc.yml"))

		got := buildFastGateEnv([]string{"HOME=" + home, "PATH=/usr/bin"}, nativeCfg, home)
		vals := getXDG(got)
		if len(vals) != 1 || vals[0] != xdgCfg {
			t.Fatalf("XDG_CONFIG_HOME=%v, want [%q]", vals, xdgCfg)
		}
	})

	t.Run("injects-and-replaces-blank-xdg-for-taskrc-yaml", func(t *testing.T) {
		home := t.TempDir()
		nativeCfg := filepath.Join(home, "Library", "Application Support")
		xdgCfg := filepath.Join(home, ".config")
		writeFile(filepath.Join(xdgCfg, "task", "taskrc.yaml"))

		got := buildFastGateEnv([]string{"HOME=" + home, "XDG_CONFIG_HOME=   "}, nativeCfg, home)
		vals := getXDG(got)
		if len(vals) != 1 || vals[0] != xdgCfg {
			t.Fatalf("XDG_CONFIG_HOME=%v, want single [%q]", vals, xdgCfg)
		}
	})

	t.Run("preserves-explicit-xdg", func(t *testing.T) {
		home := t.TempDir()
		nativeCfg := filepath.Join(home, "Library", "Application Support")
		xdgCfg := filepath.Join(home, ".config")
		writeFile(filepath.Join(xdgCfg, "task", "taskrc.yml"))

		got := buildFastGateEnv([]string{"XDG_CONFIG_HOME=/custom/cfg"}, nativeCfg, home)
		vals := getXDG(got)
		if len(vals) != 1 || vals[0] != "/custom/cfg" {
			t.Fatalf("XDG_CONFIG_HOME=%v, want [\"/custom/cfg\"]", vals)
		}
	})

	t.Run("skips-when-native-user-config-has-taskrc", func(t *testing.T) {
		home := t.TempDir()
		nativeCfg := filepath.Join(home, "Library", "Application Support")
		xdgCfg := filepath.Join(home, ".config")
		writeFile(filepath.Join(xdgCfg, "task", "taskrc.yml"))
		writeFile(filepath.Join(nativeCfg, "task", "taskrc.yml"))

		got := buildFastGateEnv([]string{"HOME=" + home}, nativeCfg, home)
		if vals := getXDG(got); len(vals) != 0 {
			t.Fatalf("must not shadow native taskrc; got XDG_CONFIG_HOME=%v", vals)
		}
	})

	t.Run("skips-when-xdg-equals-user-config-dir", func(t *testing.T) {
		home := t.TempDir()
		xdgCfg := filepath.Join(home, ".config")
		writeFile(filepath.Join(xdgCfg, "task", "taskrc.yml"))

		got := buildFastGateEnv([]string{"HOME=" + home}, xdgCfg, home)
		if vals := getXDG(got); len(vals) != 0 {
			t.Fatalf("unnecessary injection when UserConfigDir already equals ~/.config; got %v", vals)
		}
	})

	t.Run("skips-when-no-xdg-taskrc-exists", func(t *testing.T) {
		home := t.TempDir()
		nativeCfg := filepath.Join(home, "Library", "Application Support")

		got := buildFastGateEnv([]string{"HOME=" + home}, nativeCfg, home)
		if vals := getXDG(got); len(vals) != 0 {
			t.Fatalf("must not inject without ~/.config/task/taskrc.{yml,yaml}; got %v", vals)
		}
	})
}

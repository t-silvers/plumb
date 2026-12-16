package lint

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
	raw, readTrunc := lb.snapshot()
	if string(raw) != "12345678" || !readTrunc || !strings.Contains(capFastGateOutput(raw, readTrunc), "truncated") {
		t.Fatalf("limitedBuffer snapshot mismatch: raw=%q readTrunc=%v", string(raw), readTrunc)
	}
}

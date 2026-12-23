package lint

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"github.com/t-silvers/plumb/internal/taskyaml"
)

const (
	fastGateTaskName         = "check:fast"
	defaultFastGateTimeout   = 15 * time.Second
	fastGateReadCapBytes     = 64 << 10 // 64 KiB in-memory cap
	fastGateMaxSurfacedLines = 40
	fastGateMaxSurfacedBytes = 4 << 10 // 4 KiB prompt cap
)

var ansiEscapeRE = regexp.MustCompile(`\x1b(?:\[[0-9;?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\)|[@-Z\\-_])`)

type fastGateResult struct {
	failed bool
	output string
}

type limitedBuffer struct {
	max       int
	buf       bytes.Buffer
	truncated bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	// Keep draining both pipes after the capture cap, without a short write.
	n := min(len(p), b.max-b.buf.Len())
	_, _ = b.buf.Write(p[:n])
	b.truncated = b.truncated || n < len(p)
	return len(p), nil
}

// runFastGate checks whether repoRoot's root Taskfile declares a public `check:fast` task
// and executes it under a bounded timeout and output cap. Non-opting repos, missing `task`,
// `internal: true` definitions, and timeouts fail open with a stderr warning.
func runFastGate(repoRoot string, stderr io.Writer) fastGateResult {
	if repoRoot == "" || bypassEnabled("PLUMB_SKIP_FAST_GATE") {
		return fastGateResult{}
	}

	taskfilePath, found, isInternal := findFastGateTask(repoRoot)
	if !found {
		return fastGateResult{}
	}
	if isInternal {
		fmt.Fprintf(stderr, "warning: fast gate %q in %s is marked internal: true; skipping\n", fastGateTaskName, taskfilePath)
		return fastGateResult{}
	}

	taskBin, err := exec.LookPath("task")
	if err != nil {
		fmt.Fprintf(stderr, "warning: fast gate %q skipped ('task' binary not found on PATH)\n", fastGateTaskName)
		return fastGateResult{}
	}

	timeout := resolveFastGateTimeout(stderr)
	outBuf := &limitedBuffer{max: fastGateReadCapBytes}

	cmd := exec.Command(taskBin, "-t", taskfilePath, "-d", repoRoot, fastGateTaskName)
	// os/exec serializes writes to the same comparable writer. Read it only
	// after Wait completes, never on the timeout path.
	cmd.Stdout, cmd.Stderr = outBuf, outBuf
	userConfigDir, _ := os.UserConfigDir()
	homeDir, _ := os.UserHomeDir()
	cmd.Env = buildFastGateEnv(os.Environ(), userConfigDir, homeDir)
	configureFastGateProcessGroup(cmd)

	if err := cmd.Start(); err != nil {
		fmt.Fprintf(stderr, "warning: fast gate %q failed to start (%v); continuing\n", fastGateTaskName, err)
		return fastGateResult{}
	}

	waitCh := make(chan error, 1)
	go func() {
		waitCh <- cmd.Wait()
	}()

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case err := <-waitCh:
		if err == nil {
			return fastGateResult{}
		}
		return fastGateResult{
			failed: true,
			output: capFastGateOutput(outBuf.buf.Bytes(), outBuf.truncated),
		}
	case <-timer.C:
		killFastGateProcessGroup(cmd)
		select {
		case <-waitCh:
		case <-time.After(2 * time.Second):
		}
		fmt.Fprintf(stderr, "warning: fast gate %q timed out after %s; continuing\n", fastGateTaskName, timeout)
		return fastGateResult{}
	}
}

// buildFastGateEnv normalizes subprocess environment variables for `task check:fast`.
// On macOS GUI hooks where XDG_CONFIG_HOME is unset, Go Task checks os.UserConfigDir()
// (~/Library/Application Support) instead of ~/.config, missing ~/.config/task/taskrc.yml
// (and its trusted-hosts). Default XDG_CONFIG_HOME to <homeDir>/.config only when unset,
// ~/.config/task/taskrc.{yml,yaml} exists, and no native taskrc exists under userConfigDir.
func buildFastGateEnv(base []string, userConfigDir, homeDir string) []string {
	injectXDG := ""
	if !envHasNonEmpty(base, "XDG_CONFIG_HOME") && homeDir != "" {
		xdgConfig := filepath.Join(homeDir, ".config")
		if (userConfigDir == "" || filepath.Clean(xdgConfig) != filepath.Clean(userConfigDir)) &&
			hasTaskRC(xdgConfig) &&
			!hasTaskRC(userConfigDir) {
			injectXDG = xdgConfig
		}
	}

	env := make([]string, 0, len(base)+5)
	for _, kv := range base {
		if injectXDG != "" && strings.HasPrefix(kv, "XDG_CONFIG_HOME=") {
			continue
		}
		env = append(env, kv)
	}
	if injectXDG != "" {
		env = append(env, "XDG_CONFIG_HOME="+injectXDG)
	}
	return append(env,
		"NO_COLOR=1",
		"CLICOLOR=0",
		"FORCE_COLOR=0",
		"PLUMB_SKIP_STOP_HOOK=1",
	)
}

func envHasNonEmpty(env []string, key string) bool {
	prefix := key + "="
	found := false
	for _, kv := range env {
		if val, ok := strings.CutPrefix(kv, prefix); ok {
			found = strings.TrimSpace(val) != ""
		}
	}
	return found
}

func hasTaskRC(configRoot string) bool {
	if configRoot == "" {
		return false
	}
	for _, name := range []string{"taskrc.yml", "taskrc.yaml"} {
		info, err := os.Stat(filepath.Join(configRoot, "task", name))
		if err == nil && !info.IsDir() {
			return true
		}
	}
	return false
}

func resolveFastGateTimeout(stderr io.Writer) time.Duration {
	raw := strings.TrimSpace(os.Getenv("PLUMB_FAST_GATE_TIMEOUT"))
	if raw == "" {
		return defaultFastGateTimeout
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		fmt.Fprintf(stderr, "warning: ignoring invalid PLUMB_FAST_GATE_TIMEOUT=%q (using %s)\n", raw, defaultFastGateTimeout)
		return defaultFastGateTimeout
	}
	return d
}

func capFastGateOutput(raw []byte, readTruncated bool) string {
	clean := ansiEscapeRE.ReplaceAllString(string(raw), "")
	clean = strings.ReplaceAll(clean, "\r\n", "\n")
	clean = strings.TrimRight(clean, " \t\n\r")
	if clean == "" {
		return "(exited non-zero with no output; run 'task check:fast')"
	}

	truncated := readTruncated
	lines := strings.Split(clean, "\n")
	if len(lines) > fastGateMaxSurfacedLines {
		lines = lines[:fastGateMaxSurfacedLines]
		truncated = true
	}
	joined := strings.Join(lines, "\n")
	if len(joined) > fastGateMaxSurfacedBytes {
		joined = truncateUTF8(joined, fastGateMaxSurfacedBytes)
		joined = strings.TrimRight(joined, " \t\n")
		truncated = true
	}
	if truncated {
		return joined + "\n... (truncated; run 'task check:fast' for full output)"
	}
	return joined
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	n := maxBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// findFastGateTask inspects only repoRoot's primary root Taskfile (never climbing upward)
// for a top-level `check:fast` task or a narrow local include exposing it.
func findFastGateTask(repoRoot string) (rootTaskfile string, found bool, isInternal bool) {
	rootTaskfile = taskyaml.Primary(repoRoot)
	if rootTaskfile == "" {
		return "", false, false
	}
	root, _ := taskyaml.Read(rootTaskfile, rootTaskfile)
	if task := taskyaml.Lookup(taskyaml.Lookup(root, "tasks"), fastGateTaskName); task != nil {
		return rootTaskfile, true, yamlNodeBool(taskyaml.Lookup(task, "internal"))
	}

	// Narrow local-include fallback: `includes.check` containing task `fast`, or `flatten: true` include containing `check:fast`.
	for name, value := range taskyaml.Pairs(taskyaml.Lookup(root, "includes")) {
		inc := taskyaml.Deref(value)
		var target string
		switch {
		case name.Value == "check":
			target = "fast"
		case yamlNodeBool(taskyaml.Lookup(inc, "flatten")):
			target = fastGateTaskName
		default:
			continue
		}
		path := taskyaml.LocalInclude(rootTaskfile, inc)
		if path == "" {
			continue
		}
		child, _ := taskyaml.Read(path, path)
		if task := taskyaml.Lookup(taskyaml.Lookup(child, "tasks"), target); task != nil {
			internal := yamlNodeBool(taskyaml.Lookup(inc, "internal")) || yamlNodeBool(taskyaml.Lookup(task, "internal"))
			return rootTaskfile, true, internal
		}
	}
	return "", false, false
}

func yamlNodeBool(n *yaml.Node) bool {
	if n = taskyaml.Deref(n); n == nil || n.Kind != yaml.ScalarNode {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(n.Value), "true")
}

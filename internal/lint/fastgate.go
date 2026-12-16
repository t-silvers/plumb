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
	"sync"
	"time"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

const (
	fastGateTaskName         = "check:fast"
	defaultFastGateTimeout   = 15 * time.Second
	fastGateReadCapBytes     = 64 << 10 // 64 KiB in-memory cap
	fastGateMaxSurfacedLines = 40
	fastGateMaxSurfacedBytes = 4 << 10 // 4 KiB prompt cap
)

var (
	primaryRootTaskfiles = []string{"Taskfile.yml", "Taskfile.yaml", "taskfile.yml", "taskfile.yaml"}
	ansiEscapeRE         = regexp.MustCompile(`\x1b(?:\[[0-9;?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\)|[@-Z\\-_])`)
)

type fastGateResult struct {
	failed bool
	output string
}

type limitedBuffer struct {
	mu        sync.Mutex
	max       int
	buf       bytes.Buffer
	truncated bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	rem := b.max - b.buf.Len()
	if rem > 0 {
		if len(p) <= rem {
			_, _ = b.buf.Write(p)
		} else {
			_, _ = b.buf.Write(p[:rem])
			b.truncated = true
		}
	} else if len(p) > 0 {
		b.truncated = true
	}
	return len(p), nil
}

func (b *limitedBuffer) snapshot() ([]byte, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]byte, b.buf.Len())
	copy(out, b.buf.Bytes())
	return out, b.truncated
}

// runFastGate checks whether repoRoot's root Taskfile declares a public `check:fast` task
// and executes it under a bounded timeout and output cap. Non-opting repos, missing `task`,
// `internal: true` definitions, and timeouts fail open with a stderr warning.
func runFastGate(repoRoot string, stderr io.Writer) fastGateResult {
	if repoRoot == "" {
		return fastGateResult{}
	}
	if v := strings.TrimSpace(os.Getenv("PLUMB_SKIP_FAST_GATE")); v == "1" || strings.EqualFold(v, "true") {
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
	cmd.Stdin = nil
	cmd.Stdout = outBuf
	cmd.Stderr = outBuf
	cmd.Env = append(os.Environ(),
		"NO_COLOR=1",
		"CLICOLOR=0",
		"FORCE_COLOR=0",
		"PLUMB_SKIP_STOP_HOOK=1",
	)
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
		raw, readTruncated := outBuf.snapshot()
		return fastGateResult{
			failed: true,
			output: capFastGateOutput(raw, readTruncated),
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
	for _, name := range primaryRootTaskfiles {
		cand := filepath.Join(repoRoot, name)
		info, err := os.Stat(cand)
		if err == nil && !info.IsDir() {
			rootTaskfile = cand
			break
		}
	}
	if rootTaskfile == "" {
		return "", false, false
	}

	rootMap := parseYAMLMapping(rootTaskfile)
	if rootMap == nil {
		return "", false, false
	}
	if taskVal, ok := yamlMapLookup(yamlMapLookupNode(rootMap, "tasks"), fastGateTaskName); ok {
		return rootTaskfile, true, yamlNodeBool(yamlMapLookupNode(taskVal, "internal"))
	}

	// Narrow local-include fallback: `includes.check` containing task `fast`, or `flatten: true` include containing `check:fast`.
	incMap := yamlMapLookupNode(rootMap, "includes")
	if incMap == nil || incMap.Kind != yaml.MappingNode {
		return "", false, false
	}
	baseDir := filepath.Dir(rootTaskfile)
	for i := 0; i+1 < len(incMap.Content); i += 2 {
		incName := incMap.Content[i].Value
		incVal := yamlDeref(incMap.Content[i+1])
		if incVal == nil {
			continue
		}
		var targetTask string
		incInternal := false
		if incName == "check" {
			targetTask = "fast"
		} else if incVal.Kind == yaml.MappingNode && yamlNodeBool(yamlMapLookupNode(incVal, "flatten")) {
			targetTask = fastGateTaskName
		} else {
			continue
		}
		if incVal.Kind == yaml.MappingNode {
			incInternal = yamlNodeBool(yamlMapLookupNode(incVal, "internal"))
		}
		incPath := resolveLocalIncludeFile(baseDir, incVal)
		if incPath == "" {
			continue
		}
		incRoot := parseYAMLMapping(incPath)
		if incRoot == nil {
			continue
		}
		if taskVal, ok := yamlMapLookup(yamlMapLookupNode(incRoot, "tasks"), targetTask); ok {
			return rootTaskfile, true, incInternal || yamlNodeBool(yamlMapLookupNode(taskVal, "internal"))
		}
	}
	return "", false, false
}

func resolveLocalIncludeFile(baseDir string, incVal *yaml.Node) string {
	v := incVal
	if v.Kind == yaml.MappingNode {
		v = yamlMapLookupNode(v, "taskfile")
	}
	if v == nil || v.Kind != yaml.ScalarNode {
		return ""
	}
	raw := strings.TrimSpace(v.Value)
	if raw == "" || strings.Contains(raw, "://") || strings.HasPrefix(raw, "git::") || strings.HasPrefix(raw, "git@") || strings.Contains(raw, "{{") {
		return ""
	}
	if !filepath.IsAbs(raw) {
		raw = filepath.Join(baseDir, raw)
	}
	info, err := os.Stat(raw)
	if err != nil {
		return ""
	}
	if !info.IsDir() {
		return raw
	}
	for _, name := range primaryRootTaskfiles {
		cand := filepath.Join(raw, name)
		if fi, err := os.Stat(cand); err == nil && !fi.IsDir() {
			return cand
		}
	}
	return ""
}

func parseYAMLMapping(path string) *yaml.Node {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil
	}
	n := &doc
	if n.Kind == yaml.DocumentNode && len(n.Content) > 0 {
		n = n.Content[0]
	}
	if n = yamlDeref(n); n != nil && n.Kind == yaml.MappingNode {
		return n
	}
	return nil
}

func yamlDeref(n *yaml.Node) *yaml.Node {
	for seen := 0; n != nil && n.Kind == yaml.AliasNode && n.Alias != nil && seen < 16; seen++ {
		n = n.Alias
	}
	return n
}

func yamlMapLookup(m *yaml.Node, key string) (*yaml.Node, bool) {
	if m = yamlDeref(m); m == nil || m.Kind != yaml.MappingNode {
		return nil, false
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return yamlDeref(m.Content[i+1]), true
		}
	}
	return nil, false
}

func yamlMapLookupNode(m *yaml.Node, key string) *yaml.Node {
	v, _ := yamlMapLookup(m, key)
	return v
}

func yamlNodeBool(n *yaml.Node) bool {
	if n = yamlDeref(n); n == nil || n.Kind != yaml.ScalarNode {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(n.Value), "true")
}

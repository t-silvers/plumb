package taskfile

import (
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/t-silvers/plumb/internal/diag"
	"github.com/t-silvers/plumb/internal/engine"
	"github.com/t-silvers/plumb/internal/lint"
)

type Pack struct{}

func New() Pack                      { return Pack{} }
func (Pack) Name() string            { return "taskfile" }
func (Pack) Tools() []lint.ToolCheck { return nil }
func (Pack) Summary() string {
	return "Check Go Task Taskfiles for semantic traps, included-file leakage, and style"
}

var (
	_ lint.BatchPack = Pack{}
	_ lint.AuditPack = Pack{}
)

func (Pack) AuditDir(dir string, r *diag.Reporter) (bool, error) {
	var resolver includeResolver
	files, err := findTaskfiles(dir, &resolver)
	if err != nil || len(files) == 0 {
		return false, err
	}
	for _, f := range files {
		if err := checkTaskfile(f.display, f.abs, f.isIncluded, r); err != nil {
			return true, err
		}
	}
	return true, nil
}

func (Pack) CheckFile(path string, r *diag.Reporter) error {
	return (Pack{}).CheckFiles([]string{path}, r)
}

func (Pack) CheckFiles(paths []string, r *diag.Reporter) error {
	var resolver includeResolver
	for _, path := range paths {
		if err := checkSinglePath(path, &resolver, r); err != nil {
			return err
		}
	}
	return nil
}

func (Pack) Run(args []string, r *diag.Reporter, errOut io.Writer) error {
	flags := flag.NewFlagSet("plumb taskfile", flag.ContinueOnError)
	if err := lint.ParseFlags(flags, args, errOut); err != nil {
		return err
	}
	targets := flags.Args()
	if len(targets) == 0 {
		targets = []string{"."}
	}
	var resolver includeResolver
	for _, t := range targets {
		info, err := os.Stat(t)
		if err != nil {
			return fmt.Errorf("path not found: %s", t)
		}
		if !info.IsDir() {
			if err := checkSinglePath(t, &resolver, r); err != nil {
				return err
			}
			continue
		}
		files, err := findTaskfiles(t, &resolver)
		if err != nil {
			return err
		}
		for _, f := range files {
			if err := checkTaskfile(f.display, f.abs, f.isIncluded, r); err != nil {
				return err
			}
		}
	}
	return nil
}

func checkSinglePath(path string, resolver *includeResolver, r *diag.Reporter) error {
	abs, err := filepath.Abs(path)
	if err != nil || !isYAMLExt(abs) {
		return err
	}
	bound := repoBound(filepath.Dir(abs))
	if hasSkippedSegment(path, abs, bound) {
		return nil
	}
	if matched, isIncluded := resolver.classify(abs, bound); matched {
		return checkTaskfile(path, abs, isIncluded, r)
	}
	return nil
}

func checkTaskfile(displayPath, absPath string, isIncluded bool, r *diag.Reporter) error {
	data, err := os.ReadFile(absPath)
	if err != nil {
		return err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return fmt.Errorf("%s: %w", displayPath, err)
	}
	if root := documentMapping(&doc); root != nil {
		analyzeTaskfile(displayPath, root, isIncluded, r)
	}
	return nil
}

type discoveredFile struct {
	display, abs string
	isIncluded   bool
}

func findTaskfiles(root string, resolver *includeResolver) ([]discoveredFile, error) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	resolvedRoot := evalSymlinksOrClean(absRoot)
	bound := repoBound(resolvedRoot)

	var out []discoveredFile
	rootTaskfiles := ancestorRootTaskfiles(resolvedRoot, bound)
	seen := map[string]bool{}

	// Walk resolvedRoot so symlinked directory targets are traversed while keeping root as display prefix.
	err = filepath.WalkDir(resolvedRoot, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if p != resolvedRoot && isSkippedDirName(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !isYAMLExt(d.Name()) {
			return nil
		}
		rel, err := filepath.Rel(resolvedRoot, p)
		if err != nil {
			return err
		}
		display := filepath.Join(root, rel)
		underTaskfiles := isUnderTaskfilesDir(p, bound)
		if !isTaskfileBaseName(d.Name()) && !underTaskfiles {
			return nil
		}
		if resolved := evalSymlinksOrClean(p); !seen[resolved] {
			seen[resolved] = true
			out = append(out, discoveredFile{display, p, underTaskfiles})
			if isPrimaryRootName(d.Name()) && !underTaskfiles {
				rootTaskfiles = append(rootTaskfiles, p)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	includedSet := map[string]bool{}
	for _, rtf := range rootTaskfiles {
		for inc := range resolver.includesOf(rtf) {
			includedSet[inc] = true
		}
	}
	for i := range out {
		if includedSet[evalSymlinksOrClean(out[i].abs)] {
			out[i].isIncluded = true
		}
	}

	var extra []string
	for inc := range includedSet {
		if seen[inc] || !isYAMLExt(inc) || !engine.IsWithinDir(inc, resolvedRoot) {
			continue
		}
		if rel, err := filepath.Rel(resolvedRoot, inc); err == nil && !hasRelDir(rel, isSkippedDirName) && fileExists(inc) {
			extra = append(extra, inc)
		}
	}
	slices.Sort(extra)
	for _, inc := range extra {
		rel, _ := filepath.Rel(resolvedRoot, inc)
		out = append(out, discoveredFile{filepath.Join(root, rel), inc, true})
	}
	return out, nil
}

var primaryRootNames = []string{"Taskfile.yml", "Taskfile.yaml", "taskfile.yml", "taskfile.yaml"}

func isYAMLExt(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	return ext == ".yml" || ext == ".yaml"
}

func isPrimaryRootName(base string) bool {
	return slices.Contains(primaryRootNames, base)
}

func isTaskfileBaseName(base string) bool {
	return isPrimaryRootName(base) || ((strings.HasPrefix(base, "Taskfile.") || strings.HasPrefix(base, "taskfile.")) && isYAMLExt(base))
}

func isSkippedDirName(name string) bool {
	return strings.HasPrefix(name, ".") || engine.IsSkippedDir(name) || name == "openspec" || name == "testdata"
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func evalSymlinksOrClean(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return filepath.Clean(path)
}

func hasRelDir(relPath string, match func(string) bool) bool {
	dir := filepath.Dir(filepath.Clean(relPath))
	if dir == "." || dir == "" {
		return false
	}
	for seg := range strings.SplitSeq(filepath.ToSlash(dir), "/") {
		if seg != "" && seg != "." && seg != ".." && match(seg) {
			return true
		}
	}
	return false
}

func repoBound(dir string) string {
	if root := engine.GitRepoRoot(dir); root != "" {
		if _, err := os.Stat(filepath.Join(root, ".git")); err == nil {
			return root
		}
	}
	return ""
}

func hasSkippedSegment(displayPath, absPath, bound string) bool {
	if bound != "" {
		if rel, err := filepath.Rel(evalSymlinksOrClean(bound), evalSymlinksOrClean(absPath)); err == nil && filepath.IsLocal(rel) {
			return hasRelDir(rel, isSkippedDirName)
		}
	}
	return !filepath.IsAbs(displayPath) && hasRelDir(displayPath, isSkippedDirName)
}

// includeResolver caches local `includes:` targets parsed from primary root Taskfiles.
type includeResolver struct {
	cache map[string]map[string]bool
}

func (ir *includeResolver) classify(absPath, bound string) (matched, isIncluded bool) {
	if isUnderTaskfilesDir(absPath, bound) || ir.isTargetedByAncestorRoot(absPath, bound) {
		return true, true
	}
	return isTaskfileBaseName(filepath.Base(absPath)), false
}

func isUnderTaskfilesDir(absPath, bound string) bool {
	isTaskfiles := func(s string) bool { return s == "taskfiles" }
	resolved := evalSymlinksOrClean(absPath)
	if bound != "" {
		rel, err := filepath.Rel(evalSymlinksOrClean(bound), resolved)
		return err == nil && filepath.IsLocal(rel) && hasRelDir(rel, isTaskfiles)
	}
	base := filepath.Base(resolved)
	for cur, depth := filepath.Dir(resolved), 0; depth < 8; depth++ {
		if filepath.Base(cur) == "taskfiles" {
			if depth == 0 && isPrimaryRootName(base) {
				return hasPrimaryRootTaskfile(filepath.Dir(cur))
			}
			return true
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return false
}

func hasPrimaryRootTaskfile(dir string) bool {
	for _, name := range primaryRootNames {
		if fileExists(filepath.Join(dir, name)) {
			return true
		}
	}
	return false
}

// ancestorRootTaskfiles returns primary root Taskfiles in strictly enclosing parent directories up to bound.
func ancestorRootTaskfiles(startDir, bound string) []string {
	resolvedBound := ""
	if bound != "" {
		resolvedBound = evalSymlinksOrClean(bound)
	}
	var out []string
	cur := evalSymlinksOrClean(startDir)
	for depth := 0; depth < 12; depth++ {
		if resolvedBound != "" && cur == resolvedBound {
			break
		}
		parent := filepath.Dir(cur)
		if parent == cur || (resolvedBound != "" && !engine.IsWithinDir(parent, resolvedBound)) {
			break
		}
		for _, name := range primaryRootNames {
			if cand := filepath.Join(parent, name); fileExists(cand) {
				out = append(out, cand)
			}
		}
		cur = parent
	}
	return out
}

func (ir *includeResolver) isTargetedByAncestorRoot(absPath, bound string) bool {
	resolved := evalSymlinksOrClean(absPath)
	resolvedBound := ""
	if bound != "" {
		resolvedBound = evalSymlinksOrClean(bound)
	}
	for dir, depth := filepath.Dir(absPath), 0; depth < 12; depth++ {
		for _, name := range primaryRootNames {
			cand := filepath.Join(dir, name)
			if evalSymlinksOrClean(cand) != resolved && fileExists(cand) && ir.includesOf(cand)[resolved] {
				return true
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir || (resolvedBound != "" && (evalSymlinksOrClean(dir) == resolvedBound || !engine.IsWithinDir(evalSymlinksOrClean(parent), resolvedBound))) {
			break
		}
		dir = parent
	}
	return false
}

func (ir *includeResolver) includesOf(rootTaskfile string) map[string]bool {
	resolvedRoot := evalSymlinksOrClean(rootTaskfile)
	if ir.cache == nil {
		ir.cache = map[string]map[string]bool{}
	}
	if cached, ok := ir.cache[resolvedRoot]; ok {
		return cached
	}
	out := map[string]bool{}
	collectLocalIncludes(rootTaskfile, map[string]bool{resolvedRoot: true}, out)
	delete(out, resolvedRoot)
	ir.cache[resolvedRoot] = out
	return out
}

func collectLocalIncludes(taskfilePath string, visited, out map[string]bool) {
	data, err := os.ReadFile(taskfilePath)
	if err != nil {
		return
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return
	}
	baseDir := filepath.Dir(taskfilePath)
	for _, p := range orderedMapPairs(mapVal(documentMapping(&doc), "includes")) {
		v := derefAlias(p.val)
		if v != nil && v.Kind == yaml.MappingNode {
			v = mapVal(v, "taskfile")
		}
		if v == nil || v.Kind != yaml.ScalarNode {
			continue
		}
		raw := strings.TrimSpace(v.Value)
		if raw == "" || strings.Contains(raw, "://") || strings.HasPrefix(raw, "git::") || strings.HasPrefix(raw, "git@") || strings.Contains(raw, "{{") {
			continue
		}
		if !filepath.IsAbs(raw) {
			raw = filepath.Join(baseDir, raw)
		}
		targetFile := resolveIncludePath(raw)
		if targetFile == "" {
			continue
		}
		resolved := evalSymlinksOrClean(targetFile)
		out[resolved] = true
		if !visited[resolved] {
			visited[resolved] = true
			collectLocalIncludes(targetFile, visited, out)
		}
	}
}

func resolveIncludePath(target string) string {
	info, err := os.Stat(target)
	if err != nil {
		return ""
	}
	if !info.IsDir() {
		return target
	}
	for _, name := range primaryRootNames {
		if cand := filepath.Join(target, name); fileExists(cand) {
			return cand
		}
	}
	return ""
}

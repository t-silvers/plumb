package taskfile

import (
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/t-silvers/plumb/internal/diag"
	"github.com/t-silvers/plumb/internal/engine"
	"github.com/t-silvers/plumb/internal/lint"
	"github.com/t-silvers/plumb/internal/taskyaml"
)

// New shares one local include cache across the targets of this invocation.
func New() lint.Pack {
	var resolver includeResolver
	return lint.Pack{
		Name:       "taskfile",
		Summary:    "Check Go Task Taskfiles for semantic traps, included-file leakage, and style",
		Multiple:   true,
		SkipDir:    isSkippedDirName,
		CheckDir:   resolver.checkDir,
		CheckFiles: resolver.checkFiles,
	}
}

func (resolver *includeResolver) checkDir(dir string, _ lint.DirOptions, r *diag.Reporter) error {
	files, err := findTaskfiles(dir, resolver)
	if err != nil {
		return err
	}
	for _, f := range files {
		if err := checkTaskfile(f.display, f.abs, f.isIncluded, r); err != nil {
			return err
		}
	}
	return nil
}

func (resolver *includeResolver) checkFiles(paths []string, _ lint.DiffContext, r *diag.Reporter) error {
	for _, path := range paths {
		if err := checkSinglePath(path, resolver, r); err != nil {
			return err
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
	root, err := taskyaml.Read(absPath, displayPath)
	if root != nil {
		analyzeTaskfile(displayPath, root, isIncluded, r)
	}
	return err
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
	resolvedRoot := engine.CanonicalPath(absRoot)
	bound := repoBound(resolvedRoot)

	var out []discoveredFile
	rootTaskfiles := ancestorRootTaskfiles(resolvedRoot, bound)
	seen := map[string]bool{}

	// Walk resolvedRoot so symlinked directory targets are traversed while keeping root as display prefix.
	err = engine.WalkFiles(resolvedRoot, isSkippedDirName, func(p string, d fs.DirEntry) error {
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
		if resolved := engine.CanonicalPath(p); !seen[resolved] {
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
		maps.Copy(includedSet, resolver.includesOf(rtf))
	}
	for i := range out {
		if includedSet[engine.CanonicalPath(out[i].abs)] {
			out[i].isIncluded = true
		}
	}

	var extra []string
	for inc := range includedSet {
		if seen[inc] || !isYAMLExt(inc) || !engine.IsWithinDir(inc, resolvedRoot) {
			continue
		}
		if rel, err := filepath.Rel(resolvedRoot, inc); err == nil && !hasRelDir(rel, isSkippedDirName) && engine.FileExists(inc) {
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

func isYAMLExt(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	return ext == ".yml" || ext == ".yaml"
}

func isPrimaryRootName(base string) bool {
	return slices.Contains(taskyaml.PrimaryNames, base)
}

func isTaskfileBaseName(base string) bool {
	return isPrimaryRootName(base) || ((strings.HasPrefix(base, "Taskfile.") || strings.HasPrefix(base, "taskfile.")) && isYAMLExt(base))
}

func isSkippedDirName(name string) bool {
	return engine.HiddenOrGenerated(name) || name == "openspec" || name == "testdata"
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
		if rel, err := filepath.Rel(engine.CanonicalPath(bound), engine.CanonicalPath(absPath)); err == nil && filepath.IsLocal(rel) {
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
	resolved := engine.CanonicalPath(absPath)
	if bound != "" {
		rel, err := filepath.Rel(engine.CanonicalPath(bound), resolved)
		return err == nil && filepath.IsLocal(rel) && hasRelDir(rel, isTaskfiles)
	}
	base := filepath.Base(resolved)
	for cur, depth := filepath.Dir(resolved), 0; depth < 8; depth++ {
		if filepath.Base(cur) == "taskfiles" {
			if depth == 0 && isPrimaryRootName(base) {
				return taskyaml.Primary(filepath.Dir(cur)) != ""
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

// ancestorRootTaskfiles returns primary root Taskfiles in strictly enclosing parent directories up to bound.
func ancestorRootTaskfiles(startDir, bound string) []string {
	resolvedBound := ""
	if bound != "" {
		resolvedBound = engine.CanonicalPath(bound)
	}
	var out []string
	cur := engine.CanonicalPath(startDir)
	for depth := 0; depth < 12; depth++ {
		if resolvedBound != "" && cur == resolvedBound {
			break
		}
		parent := filepath.Dir(cur)
		if parent == cur || (resolvedBound != "" && !engine.IsWithinDir(parent, resolvedBound)) {
			break
		}
		for _, name := range taskyaml.PrimaryNames {
			if cand := filepath.Join(parent, name); engine.FileExists(cand) {
				out = append(out, cand)
			}
		}
		cur = parent
	}
	return out
}

func (ir *includeResolver) isTargetedByAncestorRoot(absPath, bound string) bool {
	resolved := engine.CanonicalPath(absPath)
	resolvedBound := ""
	if bound != "" {
		resolvedBound = engine.CanonicalPath(bound)
	}
	for dir, depth := filepath.Dir(absPath), 0; depth < 12; depth++ {
		for _, name := range taskyaml.PrimaryNames {
			cand := filepath.Join(dir, name)
			if engine.CanonicalPath(cand) != resolved && engine.FileExists(cand) && ir.includesOf(cand)[resolved] {
				return true
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir || (resolvedBound != "" && (engine.CanonicalPath(dir) == resolvedBound || !engine.IsWithinDir(engine.CanonicalPath(parent), resolvedBound))) {
			break
		}
		dir = parent
	}
	return false
}

func (ir *includeResolver) includesOf(rootTaskfile string) map[string]bool {
	resolvedRoot := engine.CanonicalPath(rootTaskfile)
	if ir.cache == nil {
		ir.cache = map[string]map[string]bool{}
	}
	if cached, ok := ir.cache[resolvedRoot]; ok {
		return cached
	}
	out := map[string]bool{resolvedRoot: true}
	collectLocalIncludes(rootTaskfile, out)
	delete(out, resolvedRoot)
	ir.cache[resolvedRoot] = out
	return out
}

func collectLocalIncludes(taskfilePath string, visited map[string]bool) {
	root, _ := taskyaml.Read(taskfilePath, taskfilePath)
	for _, value := range taskyaml.Pairs(taskyaml.Lookup(root, "includes")) {
		target := taskyaml.LocalInclude(taskfilePath, taskyaml.Deref(value))
		if target == "" {
			continue
		}
		// Deduplicate by real path, but resolve nested includes from the lexical target.
		resolved := engine.CanonicalPath(target)
		if !visited[resolved] {
			visited[resolved] = true
			collectLocalIncludes(target, visited)
		}
	}
}

package biome

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/cuecontext"

	"github.com/t-silvers/plumb/internal/diag"
	"github.com/t-silvers/plumb/internal/engine"
	"github.com/t-silvers/plumb/internal/lint"
)

var (
	broadIncludeRE = regexp.MustCompile(`^(\./)?(\*\*?|\.)(/\*+)*$`)
	exclAgentsRE   = regexp.MustCompile(`^!!(\*\*/)?\.agents(/\*\*)?$`)
	exclBeadsRE    = regexp.MustCompile(`^!!(\*\*/)?\.beads(/\*\*)?$`)
	exclOpenSpecRE = regexp.MustCompile(`^!!(\*\*/)?openspec(/\*\*)?$`)
)

var Pack = lint.Pack{
	Name:       "biome",
	Summary:    "Check Biome configs (biome.json, biome.jsonc) for VCS ignore, includes, and exclusions",
	Multiple:   true,
	SkipDir:    skipDir,
	CheckDir:   checkDir,
	CheckFiles: lint.EachFile(checkFile),
}

func checkDir(dir string, _ lint.DirOptions, r *diag.Reporter) error {
	files, err := findBiomeConfigs(dir)
	if err != nil {
		return err
	}
	for _, f := range files {
		if err := checkBiomeFile(f, r); err != nil {
			return err
		}
	}
	return nil
}

func checkFile(path string, r *diag.Reporter) error {
	if !isBiomeConfigName(filepath.Base(path)) {
		return nil
	}
	return checkBiomeFile(path, r)
}

func isBiomeConfigName(base string) bool {
	return base == "biome.json" || base == "biome.jsonc"
}

func skipDir(name string) bool {
	return engine.HiddenOrGenerated(name) || name == "openspec" || name == "testdata"
}

func findBiomeConfigs(root string) ([]string, error) {
	var out []string
	err := engine.WalkFiles(root, skipDir, func(p string, d fs.DirEntry) error {
		if isBiomeConfigName(d.Name()) {
			out = append(out, p)
		}
		return nil
	})
	return out, err
}

func checkBiomeFile(displayPath string, r *diag.Reporter) error {
	absPath, err := filepath.Abs(displayPath)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(absPath)
	if err != nil {
		return err
	}
	doc, err := engine.DecodeJSON(cuecontext.New(), displayPath, data)
	if err != nil {
		return fmt.Errorf("%s: %w", displayPath, err)
	}

	emit := func(anchor cue.Value, ruleID, msg, hint string) {
		engine.EmitAt(r, displayPath, anchor.Pos(), diag.Diagnostic{
			RuleID:  ruleID,
			Message: msg,
			Hint:    hint,
		})
	}

	if useIgnore := engine.Lookup(doc, "vcs", "useIgnoreFile"); useIgnore.Exists() {
		if enabled, err := useIgnore.Bool(); err == nil && enabled {
			emit(useIgnore, "biome/no-vcs-ignore",
				"vcs.useIgnoreFile is enabled (true)",
				"Set vcs.useIgnoreFile to false (or omit it) and scope files via files.includes; vcs.useIgnoreFile ignores global core.excludesFile and fails in non-git directories.")
		}
	}

	filesVal := engine.Lookup(doc, "files")
	includesVal := engine.Lookup(filesVal, "includes")
	if !filesVal.Exists() || !includesVal.Exists() {
		anchor := filesVal
		if !anchor.Exists() {
			anchor = doc
		}
		emit(anchor, "biome/includes-required",
			"missing files.includes array",
			"Configure files.includes in biome.json/biome.jsonc (either an explicit file allowlist or a broad glob excluding '!!.agents').")
		return nil
	}

	includes, ok := engine.StringList(includesVal)
	if !ok {
		emit(includesVal, "biome/includes-required",
			"files.includes must be an array of glob strings",
			"Set files.includes to an array of glob patterns in biome.json/biome.jsonc.")
		return nil
	}

	if !slices.ContainsFunc(includes, isBroadInclude) {
		return nil
	}

	configDir := filepath.Dir(absPath)
	if !slices.ContainsFunc(includes, exclAgentsRE.MatchString) {
		emit(includesVal, "biome/exclude-agents",
			"broad files.includes does not exclude '.agents'",
			"Add '!!.agents' to files.includes so installed agent skills and local agent files never break 'biome ci'.")
	}
	if engine.DirExists(filepath.Join(configDir, ".beads")) && !slices.ContainsFunc(includes, exclBeadsRE.MatchString) {
		emit(includesVal, "biome/exclude-beads",
			"broad files.includes does not exclude '.beads' (directory present)",
			"Add '!!.beads' to files.includes so beads metadata never breaks 'biome ci'.")
	}
	if engine.DirExists(filepath.Join(configDir, "openspec")) && engine.IsOpenSpecGitignored(configDir) && !slices.ContainsFunc(includes, exclOpenSpecRE.MatchString) {
		emit(includesVal, "biome/exclude-openspec",
			"broad files.includes does not exclude gitignored 'openspec/'",
			"Add '!!openspec' to files.includes so untracked local OpenSpec files never break 'biome ci'.")
	}

	return nil
}

func isBroadInclude(pattern string) bool {
	p := strings.TrimSpace(pattern)
	if p == "" || strings.HasPrefix(p, "!") {
		return false
	}
	return broadIncludeRE.MatchString(p)
}

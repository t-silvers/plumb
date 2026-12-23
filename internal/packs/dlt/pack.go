package dlt

import (
	"embed"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/cuecontext"

	"github.com/t-silvers/plumb/internal/diag"
	"github.com/t-silvers/plumb/internal/engine"
	"github.com/t-silvers/plumb/internal/lint"
)

//go:embed ast/*.yml
var astRulesFS embed.FS

//go:embed cue/config.cue
var configCUE string

//go:embed cue/schema.cue
var schemaCUE string

//go:embed cue/state.cue
var stateCUE string

var (
	astRules         = engine.JoinEmbeddedYAML(astRulesFS, "ast")
	embeddedASTRules = engine.JoinEmbeddedYAML(astRulesFS, "ast", "pipeline-overrides-config.yml")
	configRules      = engine.NewCUESchema("dlt-config.cue", configCUE)
	schemaRules      = engine.NewCUESchema("dlt-schema.cue", schemaCUE)
	stateRules       = engine.NewCUESchema("dlt-state.cue", stateCUE)
)

var Pack = lint.Pack{
	Name:    "dlt",
	Summary: "Check dlt configs, Python code, secrets, and local pipeline state",
	Secrets: true,
	Tools: []lint.ToolCheck{
		{Name: "ast-grep", VersionArg: "--version", InstallHint: "mise use -g ast-grep"},
		{Name: "duckdb", VersionArg: "--version", InstallHint: "mise use -g duckdb", Optional: true},
	},
	SkipDir:    skipDir,
	CheckDir:   checkDir,
	CheckFiles: checkFiles,
}

// checkFiles groups Python files by dlt ruleset so ast-grep runs at most once per non-empty batch.
func checkFiles(paths []string, _ lint.DiffContext, r *diag.Reporter) error {
	var pipelinePyFiles, embeddedPyFiles []string
	names := pipelineCache{}

	for _, path := range paths {
		abs, err := filepath.Abs(path)
		if err != nil {
			return err
		}
		switch {
		case filepath.Base(abs) == "config.toml" && filepath.Base(filepath.Dir(abs)) == ".dlt":
			if err := configRules.Validate(path, r); err != nil {
				return err
			}
			checkMiseDevRefresh(abs, engine.GitRepoRoot(filepath.Dir(filepath.Dir(abs))), names.forConfig(abs), r)
		case filepath.Base(abs) == "mise.dev.toml":
			checkMiseDevForFile(abs, names, r)
		case filepath.Ext(abs) == ".py":
			cfg := findDLTConfig(filepath.Dir(abs))
			if cfg != "" && len(names.forConfig(cfg)) > 0 {
				pipelinePyFiles = append(pipelinePyFiles, path)
			} else if cfg != "" || importsDLT(abs) {
				embeddedPyFiles = append(embeddedPyFiles, path)
			}
		}
	}
	if err := engine.RunASTGrep(astRules, r, pipelinePyFiles...); err != nil {
		return err
	}
	return engine.RunASTGrep(embeddedASTRules, r, embeddedPyFiles...)
}

// One batch may refer to a config directly, through a dev overlay and via
// several Python files. Cache even the absence of declared pipelines.
type pipelineCache map[string][]string

func (c pipelineCache) forConfig(path string) []string {
	if names, ok := c[path]; ok {
		return names
	}
	c[path] = declaredPipelines(path)
	return c[path]
}

// In audit mode, run dlt checks only for .dlt/config.toml or Python files importing dlt.
// Never invoke ast-grep without Python files in audit, and leave secrets to the central pass.
func checkDir(target string, opts lint.DirOptions, r *diag.Reporter) error {
	absTarget, err := filepath.Abs(target)
	if err != nil {
		return err
	}
	rootBound := engine.GitRepoRoot(absTarget)
	hasConfig := false
	hasPipelines := false
	hasPy := false
	var dltPyFiles []string

	err = engine.WalkFiles(target, skipDir, func(p string, d fs.DirEntry) error {
		if d.Name() == "config.toml" && filepath.Base(filepath.Dir(p)) == ".dlt" {
			hasConfig = true
			if err := configRules.Validate(p, r); err != nil {
				return err
			}
			names := declaredPipelines(p)
			hasPipelines = hasPipelines || len(names) > 0
			checkMiseDevRefresh(p, rootBound, names, r)
			return nil
		}
		if opts.Audit && filepath.Ext(d.Name()) == ".py" {
			hasPy = true
			if !hasConfig && importsDLT(p) {
				dltPyFiles = append(dltPyFiles, p)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if opts.Audit {
		if !hasConfig {
			return engine.RunASTGrep(embeddedASTRules, r, dltPyFiles...)
		}
		if !hasPy {
			return nil
		}
		return engine.RunASTGrep(rulesFor(hasPipelines), r, target)
	}
	if !hasConfig {
		r.Emit(diag.Diagnostic{
			Path:    target,
			RuleID:  "dlt/missing-config",
			Message: "missing .dlt/config.toml (required for dlthub_telemetry = false and load.delete_completed_jobs = true)",
			Hint:    "Create .dlt/config.toml with [runtime] dlthub_telemetry = false and [load] delete_completed_jobs = true.",
		})
	}
	return checkRuntime(target, rulesFor(hasPipelines), opts, r)
}

func checkRuntime(target, rules string, opts lint.DirOptions, r *diag.Reporter) error {
	// Resolve local state before starting any tools. An explicit path takes precedence.
	pipelinesDir := opts.PipelinesDir
	if envDir := os.Getenv("DLT_DATA_DIR"); pipelinesDir == "" && envDir != "" {
		if candidate := filepath.Join(envDir, "pipelines"); engine.DirExists(candidate) {
			pipelinesDir = candidate
		}
	}
	if err := engine.RunASTGrep(rules, r, target); err != nil {
		return err
	}
	if opts.ScanSecrets != nil {
		if err := opts.ScanSecrets(target, r); err != nil {
			return err
		}
	}
	if pipelinesDir != "" {
		if err := checkPipelines(pipelinesDir, r); err != nil {
			return err
		}
	}
	if opts.DuckDB != "" {
		return checkDuckDBDevSchemas(opts.DuckDB, r)
	}
	return nil
}

func checkPipelines(pipelinesDir string, r *diag.Reporter) error {
	if err := checkPipelineDirs(pipelinesDir, r); err != nil {
		return err
	}
	for _, pair := range []struct {
		glob   string
		schema *engine.CUESchema
	}{
		{filepath.Join(pipelinesDir, "*", "schemas", "*.schema.json"), schemaRules},
		{filepath.Join(pipelinesDir, "*", "state.json"), stateRules},
	} {
		matches, _ := filepath.Glob(pair.glob)
		for _, m := range matches {
			if err := pair.schema.Validate(m, r); err != nil {
				return err
			}
		}
	}
	return nil
}

func skipDir(name string) bool {
	return engine.IsSkippedDir(name) || (strings.HasPrefix(name, ".") && name != ".dlt")
}

func rulesFor(hasPipelines bool) string {
	if hasPipelines {
		return astRules
	}
	return embeddedASTRules
}

func findDLTConfig(dir string) string {
	for {
		cfg := filepath.Join(dir, ".dlt", "config.toml")
		if _, err := os.Stat(cfg); err == nil {
			return cfg
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

func declaredPipelines(path string) []string {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	doc, err := engine.DecodeTOML(cuecontext.New(), path, data)
	if err != nil {
		return nil
	}
	p := doc.LookupPath(cue.ParsePath("pipelines"))
	if !p.Exists() {
		return nil
	}
	it, err := p.Fields()
	if err != nil {
		return nil
	}
	var names []string
	for it.Next() {
		names = append(names, it.Selector().Unquoted())
	}
	return names
}

var validRefreshModes = map[string]bool{
	"drop_sources":   true,
	"drop_resources": true,
	"drop_data":      true,
}

func checkMiseDevForFile(absDevPath string, names pipelineCache, r *diag.Reporter) {
	dir := filepath.Dir(absDevPath)
	// Match sibling .dlt/config.toml or immediate child <subproj>/.dlt/config.toml (e.g., el/.dlt/config.toml).
	var configs []string
	if cfg := filepath.Join(dir, ".dlt", "config.toml"); engine.FileExists(cfg) {
		configs = append(configs, cfg)
	}
	entries, err := os.ReadDir(dir)
	if err == nil {
		for _, e := range entries {
			if e.IsDir() && !engine.HiddenOrGenerated(e.Name()) {
				subDir := filepath.Join(dir, e.Name())
				if cfg := filepath.Join(subDir, ".dlt", "config.toml"); engine.FileExists(cfg) && !engine.FileExists(filepath.Join(subDir, "mise.dev.toml")) {
					configs = append(configs, cfg)
				}
			}
		}
	}
	for _, cfg := range configs {
		validateMiseDevRefresh(absDevPath, names.forConfig(cfg), r)
	}
}

// checkMiseDevRefresh reports when a sibling or in-repo parent mise.dev.toml exists next to
// a .dlt project (either declaring [pipelines.<name>] or setting DLT_* env vars) but lacks
// valid PIPELINES__<NAME>__REFRESH = "drop_sources"|"drop_resources"|"drop_data" entries.
func checkMiseDevRefresh(dltConfigPath, rootBound string, names []string, r *diag.Reporter) {
	abs, err := filepath.Abs(dltConfigPath)
	if err != nil {
		return
	}
	projectDir := filepath.Dir(filepath.Dir(abs))
	candidates := []string{filepath.Join(projectDir, "mise.dev.toml")}
	parent := filepath.Dir(projectDir)
	if parent != projectDir && engine.IsWithinDir(parent, rootBound) {
		candidates = append(candidates, filepath.Join(parent, "mise.dev.toml"))
	}
	for _, path := range candidates {
		if engine.FileExists(path) {
			validateMiseDevRefresh(path, names, r)
			return
		}
	}
}

func validateMiseDevRefresh(devPath string, pipelines []string, r *diag.Reporter) {
	data, err := os.ReadFile(devPath)
	if err != nil {
		return
	}
	doc, err := engine.DecodeTOML(cuecontext.New(), devPath, data)
	if err != nil {
		r.Emit(diag.Diagnostic{
			Path:    devPath,
			RuleID:  "dlt/mise-dev-invalid-toml",
			Message: fmt.Sprintf("invalid TOML: %v", err),
			Hint:    "Fix the TOML syntax error in mise.dev.toml.",
		})
		return
	}
	env := doc.LookupPath(cue.ParsePath("env"))
	hasDLTEnv := false
	valid := map[string]bool{}
	var invalidKeys []string
	if it, err := env.Fields(); err == nil {
		for it.Next() {
			key := it.Selector().Unquoted()
			hasDLTEnv = hasDLTEnv || strings.HasPrefix(key, "DLT_")
			// Test both ends of the original key. In PIPELINES__REFRESH the
			// delimiters overlap, so it is a candidate with an invalid name.
			rest, ok := strings.CutPrefix(key, "PIPELINES__")
			if !ok || !strings.HasSuffix(key, "__REFRESH") {
				continue
			}
			pipe, ok := strings.CutSuffix(rest, "__REFRESH")
			mode, _ := it.Value().String()
			if !ok || pipe == "" || !validRefreshModes[mode] {
				invalidKeys = append(invalidKeys, key)
				continue
			}
			valid[strings.ToUpper(pipe)] = true
		}
	}
	if len(invalidKeys) > 0 {
		r.Emit(diag.Diagnostic{
			Path:    devPath,
			RuleID:  "dlt/mise-dev-invalid-refresh",
			Message: fmt.Sprintf("invalid refresh setting (%s) in [env]; expected drop_sources, drop_resources, or drop_data", strings.Join(invalidKeys, ", ")),
			Hint:    "Set each PIPELINES__<NAME>__REFRESH in mise.dev.toml [env] to 'drop_sources', 'drop_resources', or 'drop_data'.",
		})
	}
	if len(pipelines) > 0 {
		var missing []string
		for _, p := range pipelines {
			key := strings.ToUpper(p)
			if !valid[key] {
				missing = append(missing, fmt.Sprintf("PIPELINES__%s__REFRESH", key))
			}
		}
		if len(missing) > 0 {
			r.Emit(diag.Diagnostic{
				Path:    devPath,
				RuleID:  "dlt/mise-dev-missing-refresh",
				Message: fmt.Sprintf("missing valid refresh setting (%s = \"drop_sources\") in [env] for dlt dev scratch runs", strings.Join(missing, ", ")),
				Hint:    "Add PIPELINES__<NAME>__REFRESH = 'drop_sources' (or 'drop_resources' / 'drop_data') under [env] in mise.dev.toml for every declared pipeline.",
			})
		}
		return
	}
	// If .dlt/config.toml declares no [pipelines.<name>] and mise.dev.toml has no DLT_* vars
	// and no PIPELINES__*__REFRESH entries, treat mise.dev.toml as an unrelated dev overlay.
	if hasDLTEnv && len(valid) == 0 && len(invalidKeys) == 0 {
		r.Emit(diag.Diagnostic{
			Path:    devPath,
			RuleID:  "dlt/mise-dev-missing-refresh",
			Message: "missing valid PIPELINES__<NAME>__REFRESH = \"drop_sources\" in [env] for dlt dev scratch runs",
			Hint:    "Add PIPELINES__<NAME>__REFRESH = 'drop_sources' (or 'drop_resources' / 'drop_data') under [env] in mise.dev.toml.",
		})
	}
}

func importsDLT(path string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		s := strings.TrimSpace(line)
		if hasWordPrefix(s, "import dlt") || hasWordPrefix(s, "from dlt") {
			return true
		}
	}
	return false
}

func hasWordPrefix(s, prefix string) bool {
	if !strings.HasPrefix(s, prefix) {
		return false
	}
	if len(s) == len(prefix) {
		return true
	}
	switch s[len(prefix)] {
	case ' ', '\t', '.', ',', ';':
		return true
	}
	return false
}

package dlt

import (
	"embed"
	"flag"
	"fmt"
	"io"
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

type Pack struct{}

func New() Pack { return Pack{} }

func (Pack) Name() string { return "dlt" }
func (Pack) Summary() string {
	return "Check dlt configs, Python code, secrets, and local pipeline state"
}

func (Pack) Tools() []lint.ToolCheck {
	return []lint.ToolCheck{
		{Name: "ast-grep", VersionArg: "--version", InstallHint: "mise use -g ast-grep"},
		{Name: "duckdb", VersionArg: "--version", InstallHint: "mise use -g duckdb", Optional: true},
	}
}

var (
	_ lint.BatchPack = Pack{}
	_ lint.AuditPack = Pack{}
)

// AuditDir runs dlt checks when a directory contains .dlt/config.toml or Python files importing dlt.
// It skips silently when neither marker is present, never invokes ast-grep without Python files,
// and leaves secret scanning to `plumb audit`.
func (Pack) AuditDir(dir string, r *diag.Reporter) (bool, error) {
	absTarget, err := filepath.Abs(dir)
	if err != nil {
		return false, err
	}
	rootBound := engine.GitRepoRoot(absTarget)
	configs := 0
	hasPipelines := false
	hasPy := false
	var dltPyFiles []string

	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			name := d.Name()
			if p != dir && (engine.IsSkippedDir(name) || (strings.HasPrefix(name, ".") && name != ".dlt")) {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Name() == "config.toml" && filepath.Base(filepath.Dir(p)) == ".dlt" {
			configs++
			if err := configRules.Validate(p, r); err != nil {
				return err
			}
			hasPipelines = hasPipelines || len(declaredPipelines(p)) > 0
			checkMiseDevRefresh(p, rootBound, r)
			return nil
		}
		if filepath.Ext(d.Name()) == ".py" {
			hasPy = true
			if importsDLT(p) {
				dltPyFiles = append(dltPyFiles, p)
			}
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	if configs == 0 && len(dltPyFiles) == 0 {
		return false, nil
	}
	if configs > 0 {
		if hasPy {
			if err := engine.RunASTGrep(rulesFor(hasPipelines), r, dir); err != nil {
				return true, err
			}
		}
		return true, nil
	}
	if err := engine.RunASTGrep(embeddedASTRules, r, dltPyFiles...); err != nil {
		return true, err
	}
	return true, nil
}

// CheckFile checks a single edited file during `plumb check` or hook runs.
func (Pack) CheckFile(path string, r *diag.Reporter) error {
	return (Pack{}).CheckFiles([]string{path}, r)
}

// CheckFiles checks a batch of files, grouping Python files by dlt ruleset so
// ast-grep runs at most once per non-empty ruleset bucket.
func (Pack) CheckFiles(paths []string, r *diag.Reporter) error {
	var pipelinePyFiles, embeddedPyFiles []string
	cfgHasPipelines := map[string]bool{}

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
			checkMiseDevRefresh(abs, engine.GitRepoRoot(filepath.Dir(filepath.Dir(abs))), r)
		case filepath.Base(abs) == "mise.dev.toml":
			checkMiseDevForFile(abs, r)
		case filepath.Ext(abs) == ".py":
			cfg := findDLTConfig(filepath.Dir(abs))
			if cfg != "" {
				hasPipes, ok := cfgHasPipelines[cfg]
				if !ok {
					hasPipes = len(declaredPipelines(cfg)) > 0
					cfgHasPipelines[cfg] = hasPipes
				}
				if hasPipes {
					pipelinePyFiles = append(pipelinePyFiles, path)
				} else {
					embeddedPyFiles = append(embeddedPyFiles, path)
				}
			} else if importsDLT(abs) {
				embeddedPyFiles = append(embeddedPyFiles, path)
			}
		}
	}
	if len(pipelinePyFiles) > 0 {
		if err := engine.RunASTGrep(astRules, r, pipelinePyFiles...); err != nil {
			return err
		}
	}
	if len(embeddedPyFiles) > 0 {
		if err := engine.RunASTGrep(embeddedASTRules, r, embeddedPyFiles...); err != nil {
			return err
		}
	}
	return nil
}

func (Pack) Run(args []string, r *diag.Reporter, errOut io.Writer) error {
	flags := flag.NewFlagSet("plumb dlt", flag.ContinueOnError)
	pipelinesFlag := flags.String("pipelines-dir", "", "live dlt pipelines_dir for schema/state/GC checks")
	duckdbPath := flags.String("duckdb", "", "DuckDB file for timestamped dev_mode schema check")
	noSecrets := flags.Bool("no-secrets", false, "skip Betterleaks secret scan")
	if err := lint.ParseFlags(flags, args, errOut); err != nil {
		return err
	}
	if flags.NArg() > 1 {
		return fmt.Errorf("expected at most one target path (pass flags before the path): %v", flags.Args())
	}

	target := "."
	if flags.NArg() == 1 {
		target = flags.Arg(0)
	}
	info, err := os.Stat(target)
	if err != nil {
		return fmt.Errorf("path not found: %s", target)
	}
	if !info.IsDir() {
		if err := (Pack{}).CheckFile(target, r); err != nil {
			return err
		}
		if !*noSecrets {
			if err := engine.ScanSecrets(target, r); err != nil {
				return err
			}
		}
		return nil
	}

	hasPipelines, err := validateDLTConfigs(target, r)
	if err != nil {
		return err
	}

	steps := []func() error{
		func() error { return engine.RunASTGrep(rulesFor(hasPipelines), r, target) },
	}
	if !*noSecrets {
		steps = append(steps, func() error { return engine.ScanSecrets(target, r) })
	}

	pipelinesDir := *pipelinesFlag
	if pipelinesDir == "" {
		if envDir := os.Getenv("DLT_DATA_DIR"); envDir != "" {
			candidate := filepath.Join(envDir, "pipelines")
			if info, err := os.Stat(candidate); err == nil && info.IsDir() {
				pipelinesDir = candidate
			}
		}
	}
	if pipelinesDir != "" {
		steps = append(steps, func() error { return checkPipelines(pipelinesDir, r) })
	}
	if *duckdbPath != "" {
		steps = append(steps, func() error { return checkDuckDBDevSchemas(*duckdbPath, r) })
	}

	for _, step := range steps {
		if err := step(); err != nil {
			return err
		}
	}
	return nil
}

func validateDLTConfigs(target string, r *diag.Reporter) (hasPipelines bool, err error) {
	absTarget, err := filepath.Abs(target)
	if err != nil {
		return false, err
	}
	rootBound := engine.GitRepoRoot(absTarget)
	configs := 0
	err = filepath.WalkDir(target, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if p != target && (engine.IsSkippedDir(name) || (strings.HasPrefix(name, ".") && name != ".dlt")) {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Name() == "config.toml" && filepath.Base(filepath.Dir(p)) == ".dlt" {
			configs++
			if err := configRules.Validate(p, r); err != nil {
				return err
			}
			hasPipelines = hasPipelines || len(declaredPipelines(p)) > 0
			checkMiseDevRefresh(p, rootBound, r)
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	if configs == 0 {
		r.Emit(diag.Diagnostic{
			Path:     target,
			RuleID:   "dlt/missing-config",
			Severity: diag.SeverityError,
			Message:  "missing .dlt/config.toml (required for dlthub_telemetry = false and load.delete_completed_jobs = true)",
			Hint:     "Create .dlt/config.toml with [runtime] dlthub_telemetry = false and [load] delete_completed_jobs = true.",
		})
		return false, nil
	}
	return hasPipelines, nil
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

func checkMiseDevForFile(absDevPath string, r *diag.Reporter) {
	dir := filepath.Dir(absDevPath)
	// Match sibling .dlt/config.toml or immediate child <subproj>/.dlt/config.toml (e.g., el/.dlt/config.toml).
	var configs []string
	if cfg := filepath.Join(dir, ".dlt", "config.toml"); fileExists(cfg) {
		configs = append(configs, cfg)
	}
	entries, err := os.ReadDir(dir)
	if err == nil {
		for _, e := range entries {
			if e.IsDir() && !strings.HasPrefix(e.Name(), ".") && !engine.IsSkippedDir(e.Name()) {
				subDir := filepath.Join(dir, e.Name())
				if cfg := filepath.Join(subDir, ".dlt", "config.toml"); fileExists(cfg) && !fileExists(filepath.Join(subDir, "mise.dev.toml")) {
					configs = append(configs, cfg)
				}
			}
		}
	}
	for _, cfg := range configs {
		validateMiseDevRefresh(absDevPath, declaredPipelines(cfg), r)
	}
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// checkMiseDevRefresh reports when a sibling or in-repo parent mise.dev.toml exists next to
// a .dlt project (either declaring [pipelines.<name>] or setting DLT_* env vars) but lacks
// valid PIPELINES__<NAME>__REFRESH = "drop_sources"|"drop_resources"|"drop_data" entries.
func checkMiseDevRefresh(dltConfigPath, rootBound string, r *diag.Reporter) {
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
	var devPath string
	for _, c := range candidates {
		if fileExists(c) {
			devPath = c
			break
		}
	}
	if devPath == "" {
		return
	}
	validateMiseDevRefresh(devPath, declaredPipelines(abs), r)
}

func validateMiseDevRefresh(devPath string, pipelines []string, r *diag.Reporter) {
	data, err := os.ReadFile(devPath)
	if err != nil {
		return
	}
	doc, err := engine.DecodeTOML(cuecontext.New(), devPath, data)
	if err != nil {
		r.Emit(diag.Diagnostic{
			Path:     devPath,
			RuleID:   "dlt/mise-dev-invalid-toml",
			Severity: diag.SeverityError,
			Message:  fmt.Sprintf("invalid TOML: %v", err),
			Hint:     "Fix the TOML syntax error in mise.dev.toml.",
		})
		return
	}
	env := doc.LookupPath(cue.ParsePath("env"))
	hasDLTEnv := false
	refreshByPipe := map[string]string{}
	var invalidKeys []string
	if env.Exists() {
		if it, err := env.Fields(); err == nil {
			for it.Next() {
				k := it.Selector().Unquoted()
				if strings.HasPrefix(k, "DLT_") {
					hasDLTEnv = true
				}
				if strings.HasPrefix(k, "PIPELINES__") && strings.HasSuffix(k, "__REFRESH") {
					var pipe string
					if len(k) > len("PIPELINES__")+len("__REFRESH") {
						pipe = strings.TrimSuffix(strings.TrimPrefix(k, "PIPELINES__"), "__REFRESH")
					}
					val, _ := it.Value().String()
					if pipe != "" && validRefreshModes[val] {
						refreshByPipe[strings.ToUpper(pipe)] = val
					} else {
						invalidKeys = append(invalidKeys, k)
					}
				}
			}
		}
	}
	// If .dlt/config.toml declares no [pipelines.<name>] and mise.dev.toml has no DLT_* vars
	// and no PIPELINES__*__REFRESH entries, treat mise.dev.toml as an unrelated dev overlay.
	if len(pipelines) == 0 && !hasDLTEnv && len(invalidKeys) == 0 && len(refreshByPipe) == 0 {
		return
	}
	emittedInvalid := false
	if len(invalidKeys) > 0 {
		r.Emit(diag.Diagnostic{
			Path:     devPath,
			RuleID:   "dlt/mise-dev-invalid-refresh",
			Severity: diag.SeverityError,
			Message:  fmt.Sprintf("invalid refresh setting (%s) in [env]; expected drop_sources, drop_resources, or drop_data", strings.Join(invalidKeys, ", ")),
			Hint:     "Set each PIPELINES__<NAME>__REFRESH in mise.dev.toml [env] to 'drop_sources', 'drop_resources', or 'drop_data'.",
		})
		emittedInvalid = true
	}
	if len(pipelines) > 0 {
		var missing []string
		for _, p := range pipelines {
			key := strings.ToUpper(p)
			if _, ok := refreshByPipe[key]; !ok {
				missing = append(missing, fmt.Sprintf("PIPELINES__%s__REFRESH", key))
			}
		}
		if len(missing) > 0 {
			r.Emit(diag.Diagnostic{
				Path:     devPath,
				RuleID:   "dlt/mise-dev-missing-refresh",
				Severity: diag.SeverityError,
				Message:  fmt.Sprintf("missing valid refresh setting (%s = \"drop_sources\") in [env] for dlt dev scratch runs", strings.Join(missing, ", ")),
				Hint:     "Add PIPELINES__<NAME>__REFRESH = 'drop_sources' (or 'drop_resources' / 'drop_data') under [env] in mise.dev.toml for every declared pipeline.",
			})
		}
		return
	}
	if len(refreshByPipe) == 0 && !emittedInvalid {
		r.Emit(diag.Diagnostic{
			Path:     devPath,
			RuleID:   "dlt/mise-dev-missing-refresh",
			Severity: diag.SeverityError,
			Message:  "missing valid PIPELINES__<NAME>__REFRESH = \"drop_sources\" in [env] for dlt dev scratch runs",
			Hint:     "Add PIPELINES__<NAME>__REFRESH = 'drop_sources' (or 'drop_resources' / 'drop_data') under [env] in mise.dev.toml.",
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

package dlt

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/t-silvers/plumb/internal/diag"
)

var devSchemaRe = regexp.MustCompile(`_\d{14}$`)

func fmtBytes(n int64) string {
	v := float64(n)
	for _, unit := range []string{"B", "KB", "MB"} {
		if v < 1024 {
			if unit == "B" {
				return fmt.Sprintf("%d B", n)
			}
			return fmt.Sprintf("%.1f %s", v, unit)
		}
		v /= 1024
	}
	return fmt.Sprintf("%.1f GB", v)
}

func checkPipelineDirs(pipelinesDir string, r *diag.Reporter) error {
	entries, err := os.ReadDir(pipelinesDir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		pipelineDir := filepath.Join(pipelinesDir, name)

		for _, stage := range []string{"new", "normalized"} {
			stageDir := filepath.Join(pipelineDir, "load", stage)
			if n, _ := countFiles(stageDir); n > 0 {
				r.Emit(diag.Diagnostic{
					Path:     stageDir,
					RuleID:   "dlt/gc-pending-load",
					Severity: diag.SeverityError,
					Message:  fmt.Sprintf("pending load package(s) stuck in %s/load/%s", name, stage),
					Hint:     "Inspect failed or interrupted dlt load packages, re-run the pipeline, or clear stale local scratch state.",
				})
			}
		}

		loadedDir := filepath.Join(pipelineDir, "load", "loaded")
		matches, _ := filepath.Glob(filepath.Join(loadedDir, "*", "completed_jobs"))
		var completedCount int
		var completedBytes int64
		for _, m := range matches {
			c, b := countFiles(m)
			completedCount += c
			completedBytes += b
		}
		if completedCount > 0 {
			r.Emit(diag.Diagnostic{
				Path:     loadedDir,
				RuleID:   "dlt/gc-retained-payloads",
				Severity: diag.SeverityError,
				Message:  fmt.Sprintf("retained payloads in %s/load/loaded (%d file(s), %s)", name, completedCount, fmtBytes(completedBytes)),
				Hint:     "Ensure [load] delete_completed_jobs = true in .dlt/config.toml and clean up stale files under load/loaded/*/completed_jobs.",
			})
		}

		extractedDir := filepath.Join(pipelineDir, "normalize", "extracted")
		if n, total := countFiles(extractedDir); n > 0 {
			r.Emit(diag.Diagnostic{
				Path:     extractedDir,
				RuleID:   "dlt/gc-orphaned-extracted",
				Severity: diag.SeverityError,
				Message:  fmt.Sprintf("orphaned files in %s/normalize/extracted (%d file(s), %s)", name, n, fmtBytes(total)),
				Hint:     "Remove orphaned files under normalize/extracted or re-run pipeline normalization cleanly.",
			})
		}
	}
	return nil
}

func countFiles(root string) (int, int64) {
	var n int
	var total int64
	_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.HasPrefix(d.Name(), ".") {
			return nil
		}
		if info, err := d.Info(); err == nil {
			n++
			total += info.Size()
		}
		return nil
	})
	return n, total
}

func checkDuckDBDevSchemas(dbPath string, r *diag.Reporter) error {
	bin, err := exec.LookPath("duckdb")
	if err != nil {
		return errors.New("duckdb CLI not found on PATH (required for --duckdb)")
	}
	var stdout, stderr bytes.Buffer
	cmd := exec.Command(bin, "-readonly", "-noheader", "-csv", dbPath,
		"SELECT schema_name FROM information_schema.schemata ORDER BY 1;")
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("duckdb query failed: %s", bytes.TrimSpace(stderr.Bytes()))
	}

	var devSchemas []string
	for line := range strings.SplitSeq(stdout.String(), "\n") {
		if s := strings.TrimSpace(line); devSchemaRe.MatchString(s) {
			devSchemas = append(devSchemas, s)
		}
	}
	if len(devSchemas) < 2 {
		return nil
	}
	sample := strings.Join(devSchemas[:min(3, len(devSchemas))], ", ")
	if len(devSchemas) > 3 {
		sample += "..."
	}
	r.Emit(diag.Diagnostic{
		Path:     dbPath,
		RuleID:   "dlt/duckdb-dev-schemas",
		Severity: diag.SeverityError,
		Message:  fmt.Sprintf("%d timestamped dev_mode schemas in DuckDB (%s)", len(devSchemas), sample),
		Hint:     "Drop accumulated timestamped dev_mode schemas and use PIPELINES__<NAME>__REFRESH = 'drop_sources' in mise.dev.toml instead of dev_mode=True.",
	})
	return nil
}

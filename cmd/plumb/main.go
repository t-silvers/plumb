package main

import (
	"os"
	"runtime/debug"

	"github.com/t-silvers/plumb/internal/engine"
	"github.com/t-silvers/plumb/internal/lint"
	"github.com/t-silvers/plumb/internal/packs/biome"
	"github.com/t-silvers/plumb/internal/packs/dbt"
	"github.com/t-silvers/plumb/internal/packs/dlt"
	"github.com/t-silvers/plumb/internal/packs/mise"
	"github.com/t-silvers/plumb/internal/packs/openspec"
	"github.com/t-silvers/plumb/internal/packs/python"
	"github.com/t-silvers/plumb/internal/packs/report"
	"github.com/t-silvers/plumb/internal/packs/taskfile"
)

var version = "dev"

func resolveVersion() string {
	if version != "dev" {
		return version
	}
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" && info.Main.Version != "(devel)" {
		return info.Main.Version
	}
	return version
}

func main() {
	app := lint.App{
		Version: resolveVersion(),
		Packs: []lint.Pack{
			biome.Pack,
			dbt.Pack,
			dlt.Pack,
			mise.Pack,
			openspec.Pack,
			python.Pack,
			report.Pack,
			taskfile.New(),
		},
		BuiltinTools: []string{"cue", "betterleaks"},
		ScanSecrets:  engine.ScanSecrets,
		Stdin:        os.Stdin,
		Stdout:       os.Stdout,
		Stderr:       os.Stderr,
	}
	os.Exit(app.Run(os.Args[1:]))
}

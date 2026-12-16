package main

import (
	"fmt"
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
	if len(os.Args) == 2 && (os.Args[1] == "version" || os.Args[1] == "--version" || os.Args[1] == "-v") {
		fmt.Println("plumb", resolveVersion())
		return
	}
	packs := []lint.Pack{
		biome.New(),
		dbt.New(),
		dlt.New(),
		mise.New(),
		openspec.New(),
		python.New(),
		report.New(),
		taskfile.New(),
	}
	inProcess := []string{"cue", "betterleaks"}
	os.Exit(lint.Run(os.Args[1:], packs, inProcess, engine.ScanSecrets, os.Stdin, os.Stdout, os.Stderr))
}

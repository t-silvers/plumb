package taskyaml

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestReadMappingAndErrors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "Taskfile.yml")
	if _, err := Read(path, "alias"); !errors.Is(err, fs.ErrNotExist) || strings.HasPrefix(err.Error(), "alias:") {
		t.Fatalf("file error: %v", err)
	}
	write := func(src string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("tasks: [")
	if _, err := Read(path, "alias"); err == nil || !strings.HasPrefix(err.Error(), "alias: yaml:") {
		t.Fatalf("parse error: %v", err)
	}
	write("tasks: &tasks\n  check:fast:\n  check:fast: second\nother: *tasks\n")
	root, err := Read(path, "alias")
	if err != nil {
		t.Fatal(err)
	}
	tasks := Lookup(root, "other")
	if tasks != Lookup(root, "tasks") {
		t.Fatal("alias should return original mapping")
	}
	if first := Lookup(tasks, "check:fast"); first == nil || first.Tag != "!!null" || first.Line != 2 {
		t.Fatalf("first empty declaration: %+v", first)
	}
	var lines []int
	for key := range Pairs(tasks) {
		lines = append(lines, key.Line)
	}
	if len(lines) != 2 || lines[0] != 2 || lines[1] != 3 {
		t.Fatalf("ordered duplicates: %v", lines)
	}
}

func TestBoundedAliasesAndLocalPaths(t *testing.T) {
	leaf := &yaml.Node{Kind: yaml.ScalarNode, Value: "Taskfile.yml"}
	alias := leaf
	for range 16 {
		alias = &yaml.Node{Kind: yaml.AliasNode, Alias: alias}
	}
	if Deref(alias) != leaf || Deref(&yaml.Node{Kind: yaml.AliasNode, Alias: alias}) == leaf {
		t.Fatal("alias depth limit changed")
	}
	dir := t.TempDir()
	for _, raw := range []string{"git::source", "git@host", "{{.NAME}}", "https://host/file"} {
		// Even an existing path with this spelling must never be treated as local.
		path := filepath.Join(dir, raw)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if got := LocalInclude(filepath.Join(dir, "Taskfile.yml"), &yaml.Node{Kind: yaml.ScalarNode, Value: raw}); got != "" {
			t.Errorf("%s resolved to %q", raw, got)
		}
	}
}

// Package taskyaml reads ordered Taskfile mappings and resolves local includes.
// Callers decide which tasks to analyze or execute and whether to follow includes.
package taskyaml

import (
	"fmt"
	"iter"
	"os"
	"path/filepath"
	"strings"

	"go.yaml.in/yaml/v3"
)

var PrimaryNames = []string{"Taskfile.yml", "Taskfile.yaml", "taskfile.yml", "taskfile.yaml"}

// Primary returns the first matching filename, without searching ancestors.
func Primary(dir string) string {
	for _, name := range PrimaryNames {
		path := filepath.Join(dir, name)
		if info, err := os.Stat(path); err == nil && !info.IsDir() {
			return path
		}
	}
	return ""
}

// Read leaves filesystem errors intact and identifies YAML errors by display path.
func Read(path, display string) (*yaml.Node, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("%s: %w", display, err)
	}
	if len(doc.Content) == 0 {
		return nil, nil
	}
	root := Deref(doc.Content[0])
	if root == nil || root.Kind != yaml.MappingNode {
		return nil, nil
	}
	return root, nil
}

func Deref(n *yaml.Node) *yaml.Node {
	for seen := 0; n != nil && n.Kind == yaml.AliasNode && n.Alias != nil && seen < 16; seen++ {
		n = n.Alias
	}
	return n
}

// Pairs yields raw keys and values in declaration order, including duplicates.
func Pairs(node *yaml.Node) iter.Seq2[*yaml.Node, *yaml.Node] {
	return func(yield func(*yaml.Node, *yaml.Node) bool) {
		m := Deref(node)
		if m == nil || m.Kind != yaml.MappingNode {
			return
		}
		for i := 0; i+1 < len(m.Content); i += 2 {
			if !yield(m.Content[i], m.Content[i+1]) {
				return
			}
		}
	}
}

// Lookup returns the first declaration. An empty YAML value is a present null node.
func Lookup(m *yaml.Node, key string) *yaml.Node {
	for k, v := range Pairs(m) {
		if k.Value == key {
			return Deref(v)
		}
	}
	return nil
}

// LocalInclude resolves a scalar or mapping relative to the lexical path of
// the including Taskfile. Remote and templated references are never followed.
func LocalInclude(parent string, v *yaml.Node) string {
	if v != nil && v.Kind == yaml.MappingNode {
		v = Lookup(v, "taskfile")
	}
	if v == nil || v.Kind != yaml.ScalarNode {
		return ""
	}
	raw := strings.TrimSpace(v.Value)
	if raw == "" || strings.Contains(raw, "://") || strings.HasPrefix(raw, "git::") || strings.HasPrefix(raw, "git@") || strings.Contains(raw, "{{") {
		return ""
	}
	if !filepath.IsAbs(raw) {
		raw = filepath.Join(filepath.Dir(parent), raw)
	}
	info, err := os.Stat(raw)
	if err != nil {
		return ""
	}
	if info.IsDir() {
		return Primary(raw)
	}
	return raw
}

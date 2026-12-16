package taskfile

import (
	"fmt"
	"regexp"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/t-silvers/plumb/internal/diag"
)

var (
	builtinTaskVars = stringSet(
		"TASK", "TASKFILE", "ALIAS", "ROOT_DIR", "ROOT_TASKFILE", "TASK_DIR",
		"TASK_EXE", "TASK_VERSION", "USER_WORKING_DIR", "FILE_PATH_SEPARATOR",
		"PATH_LIST_SEPARATOR", "CLI_ASSUME_YES",
	)
	// YAML 1.1 reserved words and sexagesimals that YAML 1.2 parses as !!str.
	yaml11Reserved = stringSet("y", "n", "yes", "no", "on", "off")
	rootFieldOrder = orderMap(
		"version", "includes", "output", "method", "run", "interval", "silent",
		"set", "shopt", "use_gitignore", "vars", "env", "dotenv", "tasks",
	)
	taskFieldOrder = orderMap(
		"desc", "summary", "aliases", "label", "prefix", "internal", "silent",
		"interactive", "prompt", "dir", "platforms", "watch", "method", "run",
		"failfast", "ignore_error", "set", "shopt", "vars", "env", "dotenv",
		"requires", "preconditions", "if", "sources", "generates", "use_gitignore",
		"status", "deps", "cmd", "cmds",
	)
	taskNameRE          = regexp.MustCompile(`^[a-z0-9:*-]+$`)
	sexagesimalRE       = regexp.MustCompile(`^[+-]?[0-9]+(:[0-9]+)+$`)
	fastGateFormatterRE = regexp.MustCompile(`(?i)\b(?:biome\s+(?:format|ci)|ruff\s+format|gofmt|gofumpt|mise\s+fmt|dprint\s+(?:fmt|check))\b`)
)

const leadingYAMLIndicators = `{}[]*&!#%@` + "`" + `"'|>-?:,`

func stringSet(keys ...string) map[string]bool {
	m := make(map[string]bool, len(keys))
	for _, k := range keys {
		m[k] = true
	}
	return m
}

func orderMap(keys ...string) map[string]int {
	m := make(map[string]int, len(keys))
	for i, k := range keys {
		m[k] = i
	}
	return m
}

type mapPair struct{ key, val *yaml.Node }

func documentMapping(doc *yaml.Node) *yaml.Node {
	if doc == nil || doc.Kind == 0 {
		return nil
	}
	n := doc
	if n.Kind == yaml.DocumentNode && len(n.Content) > 0 {
		n = n.Content[0]
	}
	if n = derefAlias(n); n != nil && n.Kind == yaml.MappingNode {
		return n
	}
	return nil
}

func derefAlias(n *yaml.Node) *yaml.Node {
	for seen := 0; n != nil && n.Kind == yaml.AliasNode && n.Alias != nil && seen < 16; seen++ {
		n = n.Alias
	}
	return n
}

func orderedMapPairs(m *yaml.Node) []mapPair {
	if m = derefAlias(m); m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	pairs := make([]mapPair, 0, len(m.Content)/2)
	for i := 0; i+1 < len(m.Content); i += 2 {
		pairs = append(pairs, mapPair{m.Content[i], m.Content[i+1]})
	}
	return pairs
}

func mapVal(m *yaml.Node, key string) *yaml.Node {
	if m = derefAlias(m); m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return derefAlias(m.Content[i+1])
		}
	}
	return nil
}

func seqItems(n *yaml.Node) []*yaml.Node {
	if n = derefAlias(n); n == nil {
		return nil
	}
	if n.Kind == yaml.SequenceNode {
		return n.Content
	}
	return []*yaml.Node{n}
}

func scalarLine(n *yaml.Node, lineOff int) int {
	if n == nil {
		return 0
	}
	if lineOff >= 0 && n.Style&yaml.LiteralStyle != 0 {
		return n.Line + 1 + lineOff
	}
	return n.Line
}

func isEmptyNode(n *yaml.Node) bool {
	if n == nil || n.Kind == 0 || n.Tag == "!!null" {
		return true
	}
	if n.Kind == yaml.ScalarNode {
		return strings.TrimSpace(n.Value) == ""
	}
	return len(n.Content) == 0
}

type analyzer struct {
	path string
	r    *diag.Reporter
}

func (a *analyzer) emitErr(n *yaml.Node, lineOff int, rule, msg, hint string) {
	a.r.Emit(diag.Diagnostic{
		Path: a.path, Line: scalarLine(n, lineOff), Col: n.Column,
		RuleID: rule, Severity: diag.SeverityError, Message: msg, Hint: hint,
	})
}

func (a *analyzer) emitAdv(n *yaml.Node, lineOff int, rule, msg, hint string) {
	a.r.Emit(diag.Diagnostic{
		Path: a.path, Line: scalarLine(n, lineOff), Col: n.Column,
		RuleID: rule, Severity: diag.SeverityAdvisory, Message: msg, Hint: hint,
	})
}

func analyzeTaskfile(displayPath string, root *yaml.Node, isIncluded bool, r *diag.Reporter) {
	a := &analyzer{path: displayPath, r: r}
	if isIncluded {
		a.checkIncludedGlobalLeak(root)
	}
	a.checkFieldOrder(root, rootFieldOrder, "root", "")
	a.checkSetPipefail(mapVal(root, "set"), "root", "", nil)
	a.checkVarsBlock(mapVal(root, "vars"), false)
	for _, inc := range orderedMapPairs(mapVal(root, "includes")) {
		a.checkVarsBlock(mapVal(inc.val, "vars"), false)
	}
	a.checkTasks(mapVal(root, "tasks"))
	a.checkDocumentScalars(root, false, false)
}

// --- Rule 5: taskfile/included-file-global-leak ---

func (a *analyzer) checkIncludedGlobalLeak(root *yaml.Node) {
	for _, p := range orderedMapPairs(root) {
		if isEmptyNode(derefAlias(p.val)) {
			continue
		}
		switch p.key.Value {
		case "dotenv":
			a.emitErr(p.key, -1, "taskfile/included-file-global-leak",
				`top-level "dotenv" is forbidden in included Taskfiles (fails at Go Task load time)`,
				`Move file-level "dotenv:" to root Taskfile.yml, or declare "dotenv:" at the task level inside this included Taskfile.`)
		case "env":
			a.emitErr(p.key, -1, "taskfile/included-file-global-leak",
				`top-level "env" in included Taskfile leaks globally across sibling includes`,
				`Move "env:" onto the specific tasks that need it (or to root Taskfile.yml if genuinely global).`)
		case "vars":
			a.emitAdv(p.key, -1, "taskfile/included-file-global-leak",
				`top-level "vars" in included Taskfile merges into shared global scope across all includes`,
				`Prefer task-level "vars:" to keep variables local, or prefix shared names uniquely for this module.`)
		}
	}
}

// --- Per-task checks (Rules 1, 2, 3, 4, 6, 9, 10, 11) ---

func (a *analyzer) checkTasks(tasksNode *yaml.Node) {
	type wildcardDecl struct {
		taskName, pattern string
		node              *yaml.Node
	}
	var seenWildcards []wildcardDecl

	for _, pair := range orderedMapPairs(tasksNode) {
		taskKey, taskVal := pair.key, derefAlias(pair.val)
		taskName := taskKey.Value

		if !taskNameRE.MatchString(taskName) {
			a.emitAdv(taskKey, -1, "taskfile/public-metadata",
				fmt.Sprintf("task name %q is not kebab-case", taskName),
				`Use lowercase kebab-case with optional ":" namespaces and "*" wildcards (matching ^[a-z0-9:*-]+$).`)
		}

		wildcards := taskWildcardPatterns(taskKey, taskVal)
		isWildcard := len(wildcards) > 0
		for _, cur := range wildcards {
			for _, prev := range seenWildcards {
				if prev.taskName != taskName && globSubsumes(prev.pattern, cur.pattern) {
					a.emitErr(cur.node, -1, "taskfile/wildcard-shadowing",
						fmt.Sprintf("wildcard task %q is shadowed by earlier wildcard %q (line %d)", cur.pattern, prev.pattern, prev.node.Line),
						fmt.Sprintf("Declare the more specific wildcard %q before %q (place catch-all '*' last).", cur.pattern, prev.pattern))
					break
				}
			}
			seenWildcards = append(seenWildcards, wildcardDecl{taskName, cur.pattern, cur.node})
		}

		// Shorthand task (`foo: echo hi` or `foo: [echo a, echo b]`).
		if taskVal == nil || taskVal.Kind != yaml.MappingNode {
			if taskName != "doctor" && !strings.HasSuffix(taskName, ":doctor") && taskName != "default" {
				a.emitAdv(taskKey, -1, "taskfile/public-metadata",
					fmt.Sprintf(`public task %q is missing a non-empty "desc"`, taskName),
					`Convert to a mapping with a concise "desc:" (shown by 'task --list') or mark "internal: true".`)
			}
			for _, item := range seqItems(taskVal) {
				a.checkCmdEntry(item, taskName, isWildcard)
			}
			if taskName == "check:fast" {
				a.checkFastGateTask(taskKey, taskVal)
			}
			if !isWildcard {
				a.checkNonWildcardMatchRefs(taskVal, taskName)
			}
			continue
		}

		a.checkFieldOrder(taskVal, taskFieldOrder, "task", taskName)
		a.checkTaskPublicDesc(taskKey, taskVal)
		if taskName == "check:fast" {
			a.checkFastGateTask(taskKey, taskVal)
		}
		a.checkSetPipefail(mapVal(taskVal, "set"), "task", taskName, nil)
		a.checkVarsBlock(mapVal(taskVal, "vars"), isWildcard)
		a.checkRequiresVars(mapVal(taskVal, "requires"), isWildcard)
		if !isWildcard {
			a.checkNonWildcardMatchRefs(taskVal, taskName)
		}
		a.checkShellScalar(mapVal(taskVal, "if"), "if", true)
		for _, item := range seqItems(mapVal(taskVal, "status")) {
			a.checkShellScalar(item, "status", true)
		}
		for _, item := range seqItems(mapVal(taskVal, "preconditions")) {
			if item = derefAlias(item); item != nil && item.Kind == yaml.MappingNode {
				a.checkShellScalar(mapVal(item, "sh"), "preconditions", true)
			} else {
				a.checkShellScalar(item, "preconditions", true)
			}
		}
		for _, dep := range seqItems(mapVal(taskVal, "deps")) {
			a.checkVarsBlock(mapVal(dep, "vars"), isWildcard)
		}
		if cmdVal := mapVal(taskVal, "cmd"); cmdVal != nil {
			a.checkCmdEntry(cmdVal, taskName, isWildcard)
		}
		for _, entry := range seqItems(mapVal(taskVal, "cmds")) {
			a.checkCmdEntry(entry, taskName, isWildcard)
		}
	}
}

// --- Rule 1: built-in variable collisions ---

func (a *analyzer) checkDeclaredVarName(node *yaml.Node, varName, source string, isWildcard bool) {
	switch {
	case builtinTaskVars[varName]:
		a.emitErr(node, -1, "taskfile/builtin-var-collision",
			fmt.Sprintf("%s %q collides with Go Task built-in variable", source, varName),
			fmt.Sprintf("Rename %q; Go Task reserves %q as a special built-in variable.", varName, varName))
	case varName == "MATCH" && !isWildcard:
		a.emitErr(node, -1, "taskfile/builtin-var-collision",
			fmt.Sprintf(`%s "MATCH" collides with Go Task wildcard built-in on non-wildcard context`, source),
			`Rename "MATCH" to a non-reserved variable name; Go Task reserves MATCH for wildcard tasks.`)
	}
}

func (a *analyzer) checkVarsBlock(varsNode *yaml.Node, isWildcard bool) {
	for _, p := range orderedMapPairs(varsNode) {
		a.checkDeclaredVarName(p.key, p.key.Value, "declared variable", isWildcard)
		if sh := mapVal(p.val, "sh"); sh != nil && sh.Kind == yaml.ScalarNode {
			a.checkNegatedPipe(sh, parseShell(sh.Value), "vars."+p.key.Value+".sh")
		}
	}
}

func (a *analyzer) checkRequiresVars(reqNode *yaml.Node, isWildcard bool) {
	for _, item := range seqItems(mapVal(reqNode, "vars")) {
		if item = derefAlias(item); item == nil {
			continue
		}
		if item.Kind == yaml.ScalarNode {
			a.checkDeclaredVarName(item, item.Value, "requires.vars entry", isWildcard)
		} else if name := mapVal(item, "name"); name != nil && name.Kind == yaml.ScalarNode {
			a.checkDeclaredVarName(name, name.Value, "requires.vars entry", isWildcard)
		}
	}
}

func (a *analyzer) checkNonWildcardMatchRefs(node *yaml.Node, taskName string) {
	const hint = `".MATCH" is only populated on wildcard tasks (task names or aliases containing '*'); use an explicit variable or add a wildcard pattern.`
	walkScalarsNoAlias(node, "", func(n *yaml.Node, parentKey string) {
		if !strings.Contains(n.Value, ".MATCH") {
			return
		}
		if parentKey == "ref" && exprRefsMatch(n.Value) {
			a.emitErr(n, -1, "taskfile/builtin-var-collision",
				fmt.Sprintf(`non-wildcard task %q references ".MATCH" in ref expression`, taskName),
				hint)
			return
		}
		forEachGoTemplate(n.Value, func(start, end, lineOff int) bool {
			if exprRefsMatch(n.Value[start+2 : end-2]) {
				a.emitErr(n, lineOff, "taskfile/builtin-var-collision",
					fmt.Sprintf(`non-wildcard task %q references "{{.MATCH}}"`, taskName),
					hint)
				return false
			}
			return true
		})
	})
}

func walkScalarsNoAlias(n *yaml.Node, parentKey string, fn func(*yaml.Node, string)) {
	if n == nil || n.Kind == yaml.AliasNode {
		return
	}
	switch n.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			walkScalarsNoAlias(n.Content[i], "", fn)
			walkScalarsNoAlias(n.Content[i+1], n.Content[i].Value, fn)
		}
	case yaml.SequenceNode, yaml.DocumentNode:
		for _, c := range n.Content {
			walkScalarsNoAlias(c, "", fn)
		}
	case yaml.ScalarNode:
		fn(n, parentKey)
	}
}

// exprRefsMatch reports whether a Go template expression references standalone `.MATCH`
// outside string/rune literals and template comments (ignoring `.MATCHES` or `.FOO.MATCH`).
func exprRefsMatch(expr string) bool {
	for i, n := 0, len(expr); i < n; i++ {
		if expr[i] == '/' && i+1 < n && expr[i+1] == '*' {
			for i += 2; i+1 < n && !(expr[i] == '*' && expr[i+1] == '/'); i++ {
			}
			i++
			continue
		}
		if expr[i] == '"' || expr[i] == '\'' || expr[i] == '`' {
			quote := expr[i]
			for i++; i < n && expr[i] != quote; i++ {
				if quote != '`' && expr[i] == '\\' && i+1 < n {
					i++
				}
			}
			continue
		}
		if expr[i] == '.' && strings.HasPrefix(expr[i:], ".MATCH") {
			prevOK := i == 0 || (!isIdentChar(expr[i-1]) && strings.IndexByte(".)]", expr[i-1]) < 0)
			if after := i + len(".MATCH"); prevOK && (after == n || !isIdentChar(expr[after])) {
				return true
			}
		}
	}
	return false
}

func isIdentChar(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_'
}

// --- Rules 3, 6 & 10 (command-level): shell checks ---

func (a *analyzer) checkCmdEntry(entry *yaml.Node, taskName string, isWildcard bool) {
	if entry = derefAlias(entry); entry == nil {
		return
	}
	if entry.Kind == yaml.ScalarNode {
		a.checkShellScalar(entry, "cmds", false)
		return
	}
	if entry.Kind != yaml.MappingNode {
		return
	}
	cmdVal := mapVal(entry, "cmd")
	a.checkShellScalar(cmdVal, "cmds", false)
	if deferVal := mapVal(entry, "defer"); deferVal != nil {
		if deferVal.Kind == yaml.ScalarNode {
			a.checkShellScalar(deferVal, "defer", false)
		} else {
			a.checkVarsBlock(mapVal(deferVal, "vars"), isWildcard)
		}
	}
	a.checkShellScalar(mapVal(entry, "if"), "if", true)
	a.checkVarsBlock(mapVal(entry, "vars"), isWildcard)
	a.checkSetPipefail(mapVal(entry, "set"), "cmd", taskName, cmdVal)
}

func (a *analyzer) checkShellScalar(node *yaml.Node, field string, checkDevNull bool) {
	if node = derefAlias(node); node == nil || node.Kind != yaml.ScalarNode {
		return
	}
	parsed := parseShell(node.Value)
	a.checkNegatedPipe(node, parsed, field)
	if checkDevNull {
		if tok, lineOff, ok := findRedundantDevNull(parsed); ok {
			a.emitErr(node, lineOff, "taskfile/redundant-devnull-in-check",
				fmt.Sprintf("redundant %q redirection in %s", tok, field),
				fmt.Sprintf("Remove %q; Go Task automatically discards stdout and stderr for status, preconditions, and if checks.", tok))
		}
	}
}

func (a *analyzer) checkNegatedPipe(node *yaml.Node, parsed *syntaxFile, field string) {
	if found, lineOff := hasNegatedPipeline(parsed); found {
		a.emitErr(node, lineOff, "taskfile/mvdan-negated-pipeline",
			fmt.Sprintf("unparenthesized negated pipeline ('! cmd1 | cmd2') in %s triggers mvdan/sh errexit quirk", field),
			"Wrap the pipeline in 'if cmd1 | cmd2; then exit 1; fi' or negate a subshell '! (cmd1 | cmd2)'.")
	}
}

// --- Rule 4: taskfile/wildcard-shadowing ---

type taskPattern struct {
	pattern string
	node    *yaml.Node
}

func taskWildcardPatterns(taskKey, taskVal *yaml.Node) []taskPattern {
	var out []taskPattern
	if strings.Contains(taskKey.Value, "*") {
		out = append(out, taskPattern{taskKey.Value, taskKey})
	}
	for _, item := range seqItems(mapVal(taskVal, "aliases")) {
		if item = derefAlias(item); item != nil && item.Kind == yaml.ScalarNode && strings.Contains(item.Value, "*") {
			out = append(out, taskPattern{item.Value, item})
		}
	}
	return out
}

// globSubsumes reports whether every string matched by narrower is also matched by broader.
func globSubsumes(broader, narrower string) bool {
	if !strings.Contains(broader, "*") {
		return !strings.Contains(narrower, "*") && broader == narrower
	}
	p, q := strings.Split(broader, "*"), strings.Split(narrower, "*")
	if len(q) < 2 || !strings.HasPrefix(q[0], p[0]) || !strings.HasSuffix(q[len(q)-1], p[len(p)-1]) {
		return false
	}
	if len(p) == 2 {
		return true
	}
	chunks := append([]string{q[0][len(p[0]):]}, q[1:len(q)-1]...)
	chunks = append(chunks, q[len(q)-1][:len(q[len(q)-1])-len(p[len(p)-1])])
	for ci, off, mi := 0, 0, 1; mi < len(p)-1; mi++ {
		mid := p[mi]
		if mid == "" {
			continue
		}
		for ci < len(chunks) {
			if idx := strings.Index(chunks[ci][off:], mid); idx >= 0 {
				off += idx + len(mid)
				goto next
			}
			ci, off = ci+1, 0
		}
		return false
	next:
	}
	return true
}

// --- Rules 7 & 8: unnecessary-single-quotes & spaced-go-template ---

func (a *analyzer) checkDocumentScalars(n *yaml.Node, inFlow, isKey bool) {
	if n == nil || n.Kind == yaml.AliasNode {
		return
	}
	childFlow := inFlow || (n.Style&yaml.FlowStyle != 0)
	switch n.Kind {
	case yaml.DocumentNode:
		for _, c := range n.Content {
			a.checkDocumentScalars(c, inFlow, false)
		}
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			a.checkDocumentScalars(n.Content[i], childFlow, true)
			a.checkDocumentScalars(n.Content[i+1], childFlow, false)
		}
	case yaml.SequenceNode:
		for _, c := range n.Content {
			a.checkDocumentScalars(c, childFlow, false)
		}
	case yaml.ScalarNode:
		if isUnnecessarySingleQuote(n, inFlow, isKey) {
			a.emitAdv(n, -1, "taskfile/unnecessary-single-quotes",
				fmt.Sprintf("single-quoted scalar %q can be written as a plain YAML scalar", n.Value),
				fmt.Sprintf("Remove unnecessary single quotes around %q; keep single quotes only when YAML syntax requires them.", n.Value))
		}
		if strings.Contains(n.Value, "{{") {
			forEachGoTemplate(n.Value, func(start, end, lineOff int) bool {
				if hasSpacedTemplateDelims(n.Value[start+2 : end-2]) {
					a.emitAdv(n, lineOff, "taskfile/spaced-go-template",
						fmt.Sprintf("Go template %q has unnecessary inner whitespace", n.Value[start:end]),
						`Use compact Go template syntax without padding spaces (e.g. '{{.VAR}}', or single-space trim markers '{{- .VAR -}}').`)
				}
				return true
			})
		}
	}
}

func isUnnecessarySingleQuote(n *yaml.Node, inFlow, isKey bool) bool {
	if n.Kind != yaml.ScalarNode || n.Style&yaml.SingleQuotedStyle == 0 || n.Style&yaml.TaggedStyle != 0 {
		return false
	}
	v := n.Value
	if v == "" || strings.TrimSpace(v) != v || yaml11Reserved[strings.ToLower(v)] || sexagesimalRE.MatchString(v) ||
		strings.IndexByte(leadingYAMLIndicators, v[0]) >= 0 || strings.HasSuffix(v, ":") ||
		strings.ContainsAny(v, "\r\n\t") || (inFlow && strings.ContainsAny(v, ",[]{}")) {
		return false
	}
	for i := range len(v) {
		if v[i] < 0x20 || v[i] == 0x7f {
			return false
		}
	}
	// Verify plain scalar parses as an identical !!str in the same syntactic position.
	snippet, wantKind, wantIdx := "k: "+v+"\n", yaml.MappingNode, 1
	switch {
	case inFlow && isKey:
		snippet, wantKind, wantIdx = "{"+v+": x}\n", yaml.MappingNode, 0
	case inFlow:
		snippet, wantKind, wantIdx = "["+v+"]\n", yaml.SequenceNode, 0
	case isKey:
		snippet, wantKind, wantIdx = v+": x\n", yaml.MappingNode, 0
	}
	var probe yaml.Node
	if err := yaml.Unmarshal([]byte(snippet), &probe); err != nil || probe.Kind != yaml.DocumentNode || len(probe.Content) != 1 {
		return false
	}
	root := probe.Content[0]
	if root.Kind != wantKind || len(root.Content) <= wantIdx || (wantKind == yaml.MappingNode && len(root.Content) != 2) || (wantKind == yaml.SequenceNode && len(root.Content) != 1) {
		return false
	}
	t := root.Content[wantIdx]
	return t.Kind == yaml.ScalarNode && t.Tag == "!!str" && t.Value == v
}

func hasSpacedTemplateDelims(inner string) bool {
	if inner == "" {
		return false
	}
	if strings.HasPrefix(inner, "-\t") || strings.HasSuffix(inner, "\t-") {
		return true
	}
	left := inner
	if after, ok := strings.CutPrefix(left, "- "); ok {
		left = after
	} else if strings.HasPrefix(left, "-\n") {
		left = ""
	}
	if len(left) > 0 && (left[0] == ' ' || left[0] == '\t') {
		return true
	}
	right := inner
	if before, ok := strings.CutSuffix(right, " -"); ok {
		right = before
	} else if strings.HasSuffix(right, "\n-") {
		right = ""
	}
	return len(right) > 0 && (right[len(right)-1] == ' ' || right[len(right)-1] == '\t')
}

// --- Rule 9: taskfile/field-order ---

func (a *analyzer) checkFieldOrder(m *yaml.Node, order map[string]int, level, taskName string) {
	maxRank, maxKey := -1, ""
	for _, p := range orderedMapPairs(m) {
		rank, known := order[p.key.Value]
		if !known {
			continue
		}
		if rank < maxRank {
			msg := fmt.Sprintf("root key %q should appear before %q", p.key.Value, maxKey)
			if level != "root" {
				msg = fmt.Sprintf("task %q key %q should appear before %q", taskName, p.key.Value, maxKey)
			}
			a.emitAdv(p.key, -1, "taskfile/field-order", msg,
				fmt.Sprintf("Reorder %q before %q to follow the canonical Taskfile %s field order.", p.key.Value, maxKey, level))
			continue
		}
		if rank > maxRank {
			maxRank, maxKey = rank, p.key.Value
		}
	}
}

// --- Rule 10: taskfile/defensive-pipefail ---

func (a *analyzer) checkSetPipefail(setNode *yaml.Node, level, taskName string, cmdNode *yaml.Node) {
	var nodes []*yaml.Node
	for _, item := range seqItems(setNode) {
		if item = derefAlias(item); item != nil && item.Kind == yaml.ScalarNode && item.Value == "pipefail" {
			nodes = append(nodes, item)
		}
	}
	if len(nodes) == 0 {
		return
	}
	if level == "cmd" && cmdNode != nil && cmdNode.Kind == yaml.ScalarNode {
		if parsed := parseShell(cmdNode.Value); parsed == nil || hasShellPipeline(parsed) {
			return
		}
	}
	msg := fmt.Sprintf(`command-level "set: [pipefail]" on non-piped command in task %q`, taskName)
	hint := `Remove "pipefail" from command-level "set:" when the command has no shell pipeline.`
	if level == "root" {
		msg = `root-level "set: [pipefail]" applies defensively to all tasks`
		hint = `Remove "pipefail" from root "set:" and apply command-level "set: [pipefail]" only on individual commands that contain a shell pipeline.`
	} else if level == "task" {
		msg = fmt.Sprintf(`task %q declares task-level "set: [pipefail]"`, taskName)
		hint = `Move "set: [pipefail]" onto the specific command entry in "cmds:" that contains a shell pipeline.`
	}
	for _, pn := range nodes {
		a.emitAdv(pn, -1, "taskfile/defensive-pipefail", msg, hint)
	}
}

// --- Rule 11: taskfile/public-metadata ---

func (a *analyzer) checkTaskPublicDesc(taskKey, taskVal *yaml.Node) {
	if iv := mapVal(taskVal, "internal"); iv != nil && iv.Kind == yaml.ScalarNode && strings.EqualFold(iv.Value, "true") {
		return
	}
	desc := mapVal(taskVal, "desc")
	if desc == nil || desc.Kind != yaml.ScalarNode || strings.TrimSpace(desc.Value) == "" {
		anchor := taskKey
		if desc != nil {
			anchor = desc
		}
		a.emitAdv(anchor, -1, "taskfile/public-metadata",
			fmt.Sprintf(`public task %q is missing a non-empty "desc"`, taskKey.Value),
			`Add a concise "desc:" (shown by 'task --list') or mark the task "internal: true" if it is a helper.`)
		return
	}
	if strings.HasSuffix(strings.TrimSpace(desc.Value), ".") {
		a.emitAdv(desc, -1, "taskfile/public-metadata",
			fmt.Sprintf(`public task %q "desc" should not end with a trailing period`, taskKey.Value),
			`Remove the trailing period from "desc:" to match Taskfile metadata conventions.`)
	}
}

// --- Rule 12: taskfile/fast-gate-internal & taskfile/fast-gate-formatter ---

func (a *analyzer) checkFastGateTask(taskKey, taskVal *yaml.Node) {
	if taskVal == nil {
		return
	}
	if taskVal.Kind == yaml.MappingNode {
		if iv := mapVal(taskVal, "internal"); iv != nil && iv.Kind == yaml.ScalarNode && strings.EqualFold(iv.Value, "true") {
			a.emitAdv(iv, -1, "taskfile/fast-gate-internal",
				`task "check:fast" is marked "internal: true" and cannot be invoked via 'task check:fast'`,
				`Remove "internal: true" from "check:fast" and add a concise "desc:" so both humans and 'plumb hook stop' can run it.`)
		}
		a.checkFastGateCmdItems(seqItems(mapVal(taskVal, "cmd")))
		a.checkFastGateCmdItems(seqItems(mapVal(taskVal, "cmds")))
		return
	}
	a.checkFastGateCmdItems(seqItems(taskVal))
}

func (a *analyzer) checkFastGateCmdItems(items []*yaml.Node) {
	for _, item := range items {
		item = derefAlias(item)
		if item == nil {
			continue
		}
		cmdNode := item
		if item.Kind == yaml.MappingNode {
			cmdNode = mapVal(item, "cmd")
		}
		if cmdNode == nil || cmdNode.Kind != yaml.ScalarNode {
			continue
		}
		if match := fastGateFormatterRE.FindString(cmdNode.Value); match != "" {
			a.emitAdv(cmdNode, -1, "taskfile/fast-gate-formatter",
				fmt.Sprintf(`task "check:fast" invokes mechanical formatter command %q`, match),
				`Keep mechanical formatters out of "check:fast" (run them via "task format" or edit hooks) so fast gates report semantic lint/type issues only.`)
		}
	}
}

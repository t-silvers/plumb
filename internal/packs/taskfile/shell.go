package taskfile

import (
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

type syntaxFile = syntax.File

// parseShell parses script with mvdan/sh (the shell parser Go Task embeds) after
// masking `{{...}}` Go template spans with line-preserving placeholders.
func parseShell(script string) *syntax.File {
	f, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(maskGoTemplates(script)), "")
	if err != nil {
		return nil
	}
	return f
}

// hasNegatedPipeline reports whether f contains an unparenthesized `! cmd1 | cmd2`
// pipeline, along with its 0-based line offset.
func hasNegatedPipeline(f *syntax.File) (bool, int) {
	if f == nil {
		return false, 0
	}
	var found bool
	var line int
	syntax.Walk(f, func(n syntax.Node) bool {
		if found || n == nil {
			return false
		}
		if stmt, ok := n.(*syntax.Stmt); ok && stmt.Negated {
			if bin, ok := stmt.Cmd.(*syntax.BinaryCmd); ok && (bin.Op == syntax.Pipe || bin.Op == syntax.PipeAll) {
				found, line = true, int(bin.OpPos.Line())-1
				return false
			}
		}
		return true
	})
	return found, line
}

// hasShellPipeline reports whether f contains any shell pipe (`|` or `|&`).
func hasShellPipeline(f *syntax.File) bool {
	if f == nil {
		return false
	}
	found := false
	syntax.Walk(f, func(n syntax.Node) bool {
		if found || n == nil {
			return false
		}
		if bin, ok := n.(*syntax.BinaryCmd); ok && (bin.Op == syntax.Pipe || bin.Op == syntax.PipeAll) {
			found = true
			return false
		}
		return true
	})
	return found
}

// findRedundantDevNull inspects f for redundant `/dev/null` output redirections in
// check commands (status, preconditions, if). Stdin (`</dev/null`) is ignored; stdout
// redirections inside `$(...)`, `<(...)` / `>(...)`, or on the left-hand side of a
// pipeline are preserved because stdout feeds downstream; stderr redirections on the
// left-hand side of `|&` are likewise preserved.
func findRedundantDevNull(f *syntax.File) (string, int, bool) {
	if f == nil {
		return "", 0, false
	}
	return walkDevNull(f, false, false)
}

func walkDevNull(root syntax.Node, capOut, capErr bool) (string, int, bool) {
	var tok string
	var line int
	var found bool
	syntax.Walk(root, func(n syntax.Node) bool {
		if found || n == nil {
			return false
		}
		switch x := n.(type) {
		case *syntax.Redirect:
			if t, ok := redundantDevNullToken(x, capOut, capErr); ok {
				tok, line, found = t, int(x.OpPos.Line())-1, true
				return false
			}
			// Still inspect word children (e.g. `$(...)` inside redirect words), if any.
			return true
		case *syntax.CmdSubst:
			for _, st := range x.Stmts {
				if t, l, ok := walkDevNull(st, true, capErr); ok {
					tok, line, found = t, l, true
					return false
				}
			}
			return false
		case *syntax.ProcSubst:
			for _, st := range x.Stmts {
				if t, l, ok := walkDevNull(st, capOut || x.Op != syntax.CmdOut, capErr); ok {
					tok, line, found = t, l, true
					return false
				}
			}
			return false
		case *syntax.BinaryCmd:
			if x.Op == syntax.Pipe || x.Op == syntax.PipeAll {
				if t, l, ok := walkDevNull(x.X, true, capErr || x.Op == syntax.PipeAll); ok {
					tok, line, found = t, l, true
					return false
				}
				if t, l, ok := walkDevNull(x.Y, capOut, capErr); ok {
					tok, line, found = t, l, true
					return false
				}
				return false
			}
		}
		return true
	})
	return tok, line, found
}

func redundantDevNullToken(r *syntax.Redirect, capOut, capErr bool) (string, bool) {
	if r.Word == nil || r.Word.Lit() != "/dev/null" {
		return "", false
	}
	fd := ""
	if r.N != nil {
		fd = r.N.Value
	}
	switch r.Op {
	case syntax.RdrAll, syntax.AppAll:
		if fd == "" && !capOut && !capErr {
			return r.Op.String() + "/dev/null", true
		}
	case syntax.RdrOut, syntax.AppOut, syntax.RdrClob:
		if fd == "2" && !capErr {
			return "2" + r.Op.String() + "/dev/null", true
		}
		if (fd == "" || fd == "1") && !capOut {
			return fd + r.Op.String() + "/dev/null", true
		}
	}
	return "", false
}

// maskGoTemplates replaces Go template actions with line-preserving placeholders:
// control/comment actions (`{{if ...}}`, `{{end}}`, `{{/* ... */}}`) become spaces so
// they never glue onto adjacent shell tokens (`!`, `/dev/null`), while value actions
// become `__TMPL__`.
func maskGoTemplates(s string) string {
	if !strings.Contains(s, "{{") {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	last := 0
	forEachGoTemplate(s, func(start, end, _ int) bool {
		b.WriteString(s[last:start])
		inner := s[start+2 : end-2]
		if isTemplateControlOrComment(inner) {
			b.WriteByte(' ')
		} else {
			b.WriteString("__TMPL__")
		}
		b.WriteString(strings.Repeat("\n", strings.Count(s[start:end], "\n")))
		last = end
		return true
	})
	b.WriteString(s[last:])
	return b.String()
}

func isTemplateControlOrComment(inner string) bool {
	trimmed := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(inner, "-"), "-"))
	if strings.HasPrefix(trimmed, "/*") {
		return true
	}
	word := trimmed
	if i := strings.IndexAny(trimmed, " \t\r\n("); i >= 0 {
		word = trimmed[:i]
	}
	switch word {
	case "if", "else", "end", "range", "with", "block", "define", "template":
		return true
	}
	return false
}

// forEachGoTemplate invokes fn(start, end, lineOffset) for each well-formed `{{...}}`
// span in s, respecting Go string/raw-string/rune literals and `/* ... */` comments.
func forEachGoTemplate(s string, fn func(start, end, lineOffset int) bool) {
	for i, line, n := 0, 0, len(s); i < n; {
		if s[i] == '\n' {
			line++
			i++
			continue
		}
		if s[i] == '{' && i+1 < n && s[i+1] == '{' {
			end, lines := scanTemplateEnd(s, i)
			if end >= i+4 && s[end-2] == '}' && s[end-1] == '}' && !fn(i, end, line) {
				return
			}
			line += lines
			i = end
			continue
		}
		i++
	}
}

func scanTemplateEnd(s string, i int) (end, lines int) {
	for i, n := i+2, len(s); i < n; i++ {
		switch s[i] {
		case '\n':
			lines++
		case '/':
			if i+1 < n && s[i+1] == '*' {
				for i += 2; i+1 < n && !(s[i] == '*' && s[i+1] == '/'); i++ {
					if s[i] == '\n' {
						lines++
					}
				}
				i++
			}
		case '"', '\'', '`':
			quote := s[i]
			for i++; i < n && s[i] != quote; i++ {
				if quote != '`' && s[i] == '\\' && i+1 < n {
					i++
				} else if s[i] == '\n' {
					lines++
				}
			}
		case '}':
			if i+1 < n && s[i+1] == '}' {
				return i + 2, lines
			}
		}
	}
	return len(s), lines
}

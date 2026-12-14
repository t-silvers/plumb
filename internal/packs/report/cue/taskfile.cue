@plumb(rule="report/taskfile-schema", hint="Ensure Taskfile.yml declares valid tasks including a 'quarto render' command.")

// Validates report repository Taskfile.yml wires Quarto manuscript rendering.
tasks!: {
	[string]: string | [..._] | {
		cmds?: [..._]
		...
	}
} @plumb(rule="report/taskfile-tasks-required", hint="Declare a 'tasks:' section in Taskfile.yml with a Quarto render command ('quarto render ...').")

if tasks != _|_ {
	_quarto_cmds: [
		for _, t in tasks if (t & string) != _|_ if t =~ "\\bquarto\\s+render\\b" {1},
		for _, t in tasks if (t & [..._]) != _|_ for c in t if (c & string) != _|_ if c =~ "\\bquarto\\s+render\\b" {1},
		for _, t in tasks if (t & [..._]) != _|_ for c in t if (c & {...}) != _|_ if c.cmd != _|_ if (c.cmd & string) != _|_ if c.cmd =~ "\\bquarto\\s+render\\b" {1},
		for _, t in tasks if (t & {...}) != _|_ if t.cmd != _|_ if (t.cmd & string) != _|_ if t.cmd =~ "\\bquarto\\s+render\\b" {1},
		for _, t in tasks if (t & {...}) != _|_ if t.cmd != _|_ if (t.cmd & {...}) != _|_ if t.cmd.cmd != _|_ if (t.cmd.cmd & string) != _|_ if t.cmd.cmd =~ "\\bquarto\\s+render\\b" {1},
		for _, t in tasks if (t & {...}) != _|_ if t.cmds != _|_ if (t.cmds & [..._]) != _|_ for c in t.cmds if (c & string) != _|_ if c =~ "\\bquarto\\s+render\\b" {1},
		for _, t in tasks if (t & {...}) != _|_ if t.cmds != _|_ if (t.cmds & [..._]) != _|_ for c in t.cmds if (c & {...}) != _|_ if c.cmd != _|_ if (c.cmd & string) != _|_ if c.cmd =~ "\\bquarto\\s+render\\b" {1},
	]
	_requires_quarto_render_task: true & (len(_quarto_cmds) > 0) @plumb(rule="report/taskfile-quarto-render", hint="Add a Taskfile.yml task invoking 'quarto render' to build the manuscript reproducibly.")
}
...

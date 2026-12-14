@plumb(rule="report/taskfile-notebooks-schema", hint="Ensure Taskfile.yml declares valid tasks including 'marimo check' and a 'marimo edit|run|export' task.")

// Validates report repository Taskfile.yml wires `marimo check` and a notebook task
// when notebooks/*.py files exist.
tasks!: {
	[string]: string | [..._] | {
		cmds?: [..._]
		...
	}
} @plumb(rule="report/taskfile-tasks-required", hint="Declare a 'tasks:' section in Taskfile.yml with 'marimo check' and a notebook edit/run/export task.")

if tasks != _|_ {
	_marimo_check: [
		for _, t in tasks if (t & string) != _|_ if t =~ "\\bmarimo\\s+check\\b" {1},
		for _, t in tasks if (t & [..._]) != _|_ for c in t if (c & string) != _|_ if c =~ "\\bmarimo\\s+check\\b" {1},
		for _, t in tasks if (t & [..._]) != _|_ for c in t if (c & {...}) != _|_ if c.cmd != _|_ if (c.cmd & string) != _|_ if c.cmd =~ "\\bmarimo\\s+check\\b" {1},
		for _, t in tasks if (t & {...}) != _|_ if t.cmd != _|_ if (t.cmd & string) != _|_ if t.cmd =~ "\\bmarimo\\s+check\\b" {1},
		for _, t in tasks if (t & {...}) != _|_ if t.cmd != _|_ if (t.cmd & {...}) != _|_ if t.cmd.cmd != _|_ if (t.cmd.cmd & string) != _|_ if t.cmd.cmd =~ "\\bmarimo\\s+check\\b" {1},
		for _, t in tasks if (t & {...}) != _|_ if t.cmds != _|_ if (t.cmds & [..._]) != _|_ for c in t.cmds if (c & string) != _|_ if c =~ "\\bmarimo\\s+check\\b" {1},
		for _, t in tasks if (t & {...}) != _|_ if t.cmds != _|_ if (t.cmds & [..._]) != _|_ for c in t.cmds if (c & {...}) != _|_ if c.cmd != _|_ if (c.cmd & string) != _|_ if c.cmd =~ "\\bmarimo\\s+check\\b" {1},
	]
	_marimo_run: [
		for _, t in tasks if (t & string) != _|_ if t =~ "\\bmarimo\\s+(edit|run|export)\\b" {1},
		for _, t in tasks if (t & [..._]) != _|_ for c in t if (c & string) != _|_ if c =~ "\\bmarimo\\s+(edit|run|export)\\b" {1},
		for _, t in tasks if (t & [..._]) != _|_ for c in t if (c & {...}) != _|_ if c.cmd != _|_ if (c.cmd & string) != _|_ if c.cmd =~ "\\bmarimo\\s+(edit|run|export)\\b" {1},
		for _, t in tasks if (t & {...}) != _|_ if t.cmd != _|_ if (t.cmd & string) != _|_ if t.cmd =~ "\\bmarimo\\s+(edit|run|export)\\b" {1},
		for _, t in tasks if (t & {...}) != _|_ if t.cmd != _|_ if (t.cmd & {...}) != _|_ if t.cmd.cmd != _|_ if (t.cmd.cmd & string) != _|_ if t.cmd.cmd =~ "\\bmarimo\\s+(edit|run|export)\\b" {1},
		for _, t in tasks if (t & {...}) != _|_ if t.cmds != _|_ if (t.cmds & [..._]) != _|_ for c in t.cmds if (c & string) != _|_ if c =~ "\\bmarimo\\s+(edit|run|export)\\b" {1},
		for _, t in tasks if (t & {...}) != _|_ if t.cmds != _|_ if (t.cmds & [..._]) != _|_ for c in t.cmds if (c & {...}) != _|_ if c.cmd != _|_ if (c.cmd & string) != _|_ if c.cmd =~ "\\bmarimo\\s+(edit|run|export)\\b" {1},
	]
	_requires_marimo_check: true & (len(_marimo_check) > 0) @plumb(rule="report/taskfile-marimo-check", hint="Add a Taskfile.yml command running 'marimo check' (for example, inside 'lint') to validate Marimo notebooks.")
	_requires_notebook_task: true & (len(_marimo_run) > 0)  @plumb(rule="report/taskfile-marimo-run", hint="Add a Taskfile.yml task running 'marimo edit', 'marimo run', or 'marimo export' for project notebooks.")
}
...

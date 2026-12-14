@plumb(rule="openspec/taskfile-schema", hint="Ensure Taskfile.yml declares valid tasks including 'openspec validate ... --strict'.")

// Validates Taskfile.yml runs `openspec validate ... --strict` when openspec/ exists.
tasks!: {
	[string]: string | [..._] | {
		cmds?: [..._]
		...
	}
} @plumb(rule="openspec/taskfile-tasks-required", hint="Declare a 'tasks:' section in Taskfile.yml with a task running 'openspec validate --all --strict'.")

if tasks != _|_ {
	_strict_cmds: [
		for _, t in tasks if (t & string) != _|_ if t =~ "openspec validate\\b.*--strict" {1},
		for _, t in tasks if (t & [..._]) != _|_ for c in t if (c & string) != _|_ if c =~ "openspec validate\\b.*--strict" {1},
		for _, t in tasks if (t & [..._]) != _|_ for c in t if (c & {...}) != _|_ if c.cmd != _|_ if (c.cmd & string) != _|_ if c.cmd =~ "openspec validate\\b.*--strict" {1},
		for _, t in tasks if (t & {...}) != _|_ if t.cmd != _|_ if (t.cmd & string) != _|_ if t.cmd =~ "openspec validate\\b.*--strict" {1},
		for _, t in tasks if (t & {...}) != _|_ if t.cmd != _|_ if (t.cmd & {...}) != _|_ if t.cmd.cmd != _|_ if (t.cmd.cmd & string) != _|_ if t.cmd.cmd =~ "openspec validate\\b.*--strict" {1},
		for _, t in tasks if (t & {...}) != _|_ if t.cmds != _|_ if (t.cmds & [..._]) != _|_ for c in t.cmds if (c & string) != _|_ if c =~ "openspec validate\\b.*--strict" {1},
		for _, t in tasks if (t & {...}) != _|_ if t.cmds != _|_ if (t.cmds & [..._]) != _|_ for c in t.cmds if (c & {...}) != _|_ if c.cmd != _|_ if (c.cmd & string) != _|_ if c.cmd =~ "openspec validate\\b.*--strict" {1},
	]
	_requires_openspec_validate_strict: true & (len(_strict_cmds) > 0) @plumb(rule="openspec/taskfile-validate-strict", hint="Add a Taskfile.yml command running 'openspec validate --all --strict' (for example, inside 'check' or 'lint:specs') so specs are validated strictly.")
}
...

@plumb(rule="python/habit-hooks-schema", hint="Configure .habit-hooks/config.toml with an explicit 'files' array excluding tests/.")

// Validates .habit-hooks/config.toml explicitly scopes files and excludes tests/**
// so test fixtures/cases do not trigger production complexity or oversized-file noise.
files!: [...string] @plumb(rule="python/habit-hooks-files-required", hint="Set explicit files = [\"**/*.py\", \"!**/tests/**\"] in .habit-hooks/config.toml.")

if files != _|_ {
	_excludes_tests: [for g in files if g =~ "^!.*tests(/|\\*\\*|$)" {1}]
	_requires_tests_exclusion: true & (len(_excludes_tests) > 0) @plumb(rule="python/habit-hooks-exclude-tests", hint="Add a negated tests glob such as '!**/tests/**' to 'files' in .habit-hooks/config.toml so test suites do not trigger production complexity noise.")
}
...

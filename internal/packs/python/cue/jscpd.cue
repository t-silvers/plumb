@plumb(rule="python/jscpd-schema", hint="Ensure .jscpd.json defines string arrays for 'path' and 'ignore'.")

// Validates .jscpd.json either scopes `path` to source directories (not ".") or
// ignores tests, lockfiles, .agents, and openspec when scanning from repository root.
path?: [...string]
ignore?: [...string]

_root_paths: [if path != _|_ for p in path if p == "." || p == "./" {1}]
_scans_root: (path == _|_) || (len(_root_paths) > 0)

if _scans_root {
	ignore!: [...string] @plumb(rule="python/jscpd-ignore-required", hint="Either scope 'path' in .jscpd.json to source directories (not '.') or add an 'ignore' list excluding tests, .agents, openspec, and lockfiles.")
	if ignore != _|_ {
		_ign_tests:    [for g in ignore if g =~ "(^|/)tests(/|\\*|$)" {1}]
		_ign_agents:   [for g in ignore if g =~ "(^|/)\\.agents(/|\\*|$)" {1}]
		_ign_openspec: [for g in ignore if g =~ "(^|/)openspec(/|\\*|$)" {1}]
		_ign_locks:    [for g in ignore if g =~ "(uv\\.lock|apm\\.lock|\\.lock)" {1}]

		_requires_ignore_tests:    true & (len(_ign_tests) > 0)    @plumb(rule="python/jscpd-ignore-tests", hint="Add '**/tests/**' to 'ignore' in .jscpd.json (or scope 'path' to source directories instead of '.').")
		_requires_ignore_agents:   true & (len(_ign_agents) > 0)   @plumb(rule="python/jscpd-ignore-agents", hint="Add '**/.agents/**' to 'ignore' in .jscpd.json (or scope 'path' to source directories instead of '.').")
		_requires_ignore_openspec: true & (len(_ign_openspec) > 0) @plumb(rule="python/jscpd-ignore-openspec", hint="Add '**/openspec/**' to 'ignore' in .jscpd.json (or scope 'path' to source directories instead of '.').")
		_requires_ignore_locks:    true & (len(_ign_locks) > 0)    @plumb(rule="python/jscpd-ignore-locks", hint="Add lockfile patterns (for example, '**/*.lock' or '**/uv.lock') to 'ignore' in .jscpd.json (or scope 'path' to source directories instead of '.').")
	}
}
...

@plumb(rule="mise/config-schema", hint="Check committed mise*.toml files for portable paths, modern backends, and valid [settings]/[env] values.")

// Validates committed mise*.toml files for portability, modern backends, and env hygiene.
#PortablePath: string & !~"(^|[:'\"\\s=]|//)(/Users/|/Volumes/|/home/|/scratch/)" & !~"(^|[:'\"\\s=/])[A-Za-z]:[/\\\\]" @plumb(rule="mise/portable-path", hint="Use {{ config_root }} or relative paths instead of host-local paths (/Users/, /Volumes/, /home/, /scratch/, or Windows drives); put machine-local overrides in gitignored mise.local.toml.")

env?: {
	[string]: _
	for k, v in env if (v & string) != _|_ {
		(k): #PortablePath @plumb(rule="mise/portable-path", hint="Use {{ config_root }} or relative paths instead of host-local paths (/Users/, /Volumes/, /home/, /scratch/, or Windows drives); put machine-local overrides in gitignored mise.local.toml.")
		for ref, _ in env if ref != k && ref =~ "^[A-Za-z_][A-Za-z0-9_]*$" {
			(k): !~"\\{\\{[^}]*\\benv\\.\(ref)\\b" @plumb(rule="mise/sibling-env-ref", hint="Do not reference a sibling [env] key via {{ env.<KEY> }} (mise evaluates [env] unordered); define the shared value in [vars] and reference {{ vars.<name> }}.")
		}
	}
}

vars?: {
	[string]: _
	for k, v in vars if (v & string) != _|_ {
		(k): #PortablePath @plumb(rule="mise/portable-path", hint="Use {{ config_root }} or relative paths instead of host-local paths (/Users/, /Volumes/, /home/, /scratch/, or Windows drives); put machine-local overrides in gitignored mise.local.toml.")
	}
}

tools?: [string]: _

if tools != _|_ {
	_deprecated_backends: {
		for name, _ in tools if name =~ "^(pipx|ubi):" {
			(name): name & !~"^(pipx|ubi):" @plumb(rule="mise/deprecated-backend", hint="Migrate deprecated 'pipx:'/'ubi:' tool backends to modern mise backends ('pypi:', 'github:', or 'aqua:').")
		}
	}
}

settings?: {
	pipx?: "deprecated: use [settings.pypi] instead" @plumb(rule="mise/deprecated-settings-pipx", hint="Replace [settings.pipx] with [settings.pypi] in mise.toml.")
	python?: {
		uv_venv_auto?: "source" | "create|source" | false @plumb(rule="mise/uv-venv-auto-string", hint="Set settings.python.uv_venv_auto to 'source', 'create|source', or false (boolean true is deprecated in mise).")
		...
	}
	...
}

if tools != _|_ && tools.go != _|_ {
	_local_gotoolchain: [if env != _|_ for k, v in env if k == "GOTOOLCHAIN" && v == "local" {1}]
	_go_requires_GOTOOLCHAIN_local: true & (len(_local_gotoolchain) > 0) @plumb(rule="mise/go-gotoolchain-local", hint="Add GOTOOLCHAIN = 'local' under [env] whenever [tools] pins Go so Go never silently downloads an unpinned toolchain.")
}

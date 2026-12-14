@plumb(rule="dbt/profile-schema", hint="Ensure profiles.yml defines valid dbt profiles with non-empty target, outputs, portable paths, and an explicit DuckLake database.")

package dbt

import "list"

// Reject host-local Unix paths (including file:///, sqlite:///, and DSN host=/...)
// and Windows drive paths while permitting remote URIs like https://example.com/home/page
// or s3://bucket/scratch/lake.
#PortablePath: string & !~"(^|[:'\"\\s=]|//)(/Users/|/Volumes/|/home/|/scratch/)" & !~"(^|[:'\"\\s=/])[A-Za-z]:[/\\\\]" @plumb(rule="dbt/portable-path", hint="Replace host-local paths (/Users/, /Volumes/, /home/, /scratch/, or Windows drives) with env_var(...) or relative paths in profiles.yml.")

#AttachEntry: {
	path:         string @plumb(rule="dbt/attach-path-required", hint="Set a portable 'path:' on every entry in 'attach:' in profiles.yml.")
	type?:        null | string
	is_ducklake?: null | bool
	options?:     null | {[string]: _}
	if path != _|_ {
		_portable_path: path & #PortablePath
	}
	if options != _|_ {
		if options != null {
			_portable_options: {
				for k, v in options if (v & string) != _|_ {
					(k): v & #PortablePath
				}
			}
		}
	}
	...
}

#Output: {
	type:            string @plumb(rule="dbt/profile-schema", hint="Set a string 'type:' (for example, 'duckdb') on every dbt profile output.")
	path?:           null | #PortablePath @plumb(rule="dbt/portable-path", hint="Replace host-local paths (/Users/, /Volumes/, /home/, /scratch/, or Windows drives) with env_var(...) or relative paths in profiles.yml.")
	external_root?:  null | #PortablePath @plumb(rule="dbt/portable-path", hint="Replace host-local paths (/Users/, /Volumes/, /home/, /scratch/, or Windows drives) with env_var(...) or relative paths in profiles.yml.")
	database?:       null | string
	attach?:         null | [...#AttachEntry]
	settings?:       null | {[string]: _}
	config_options?: null | {[string]: _}

	if settings != _|_ {
		if settings != null {
			_portable_settings: {
				for k, v in settings if (v & string) != _|_ {
					(k): v & #PortablePath
				}
			}
		}
	}
	if config_options != _|_ {
		if config_options != null {
			_portable_config_options: {
				for k, v in config_options if (v & string) != _|_ {
					(k): v & #PortablePath
				}
			}
		}
	}

	// Guard optional fields with nested `if` blocks (CUE does not short-circuit `&&`).
	// Omitted, null, or empty `path` defaults to ":memory:" in dbt-duckdb.
	let _isMemory = list.Contains([
		path == _|_,
		if path != _|_ {path == null || path == ":memory:" || path == ""},
	], true)

	// When attaching DuckLake to an in-memory DuckDB connection, dbt writes
	// views/tables ephemerally to :memory: unless `database:` names the attached lake.
	if type == "duckdb" && _isMemory && attach != _|_ {
		if attach != null {
			let _hasDuckLake = list.Contains([
				for a in attach {
					list.Contains([
						a.path =~ "(?i)(^|:)ducklake:",
						if a.type != _|_ {
							if a.type != null {a.type =~ "(?i)^ducklake$"}
						},
						if a.is_ducklake != _|_ {
							if a.is_ducklake != null {a.is_ducklake == true}
						},
						if a.options != _|_ {
							if a.options != null {
								list.Contains([
									for k, v in a.options if k =~ "(?i)^type$" && (v & string) != _|_ {
										v =~ "(?i)^ducklake$"
									},
								], true)
							}
						},
					], true)
				},
			], true)
			if _hasDuckLake {
				database: string & !="" & !="memory" & !=":memory:" @plumb(rule="dbt/ducklake-database", hint="Set a non-empty 'database:' matching your attached DuckLake alias (not empty, 'memory', or ':memory:') so dbt models persist in DuckLake instead of an ephemeral in-memory catalog.")
			}
		}
	}
	...
}

#Profile: {
	target: string & !="" @plumb(rule="dbt/profile-target", hint="Set a non-empty default 'target:' in each profile entry in profiles.yml.")
	outputs!: {
		[string]: #Output
	} @plumb(rule="dbt/profile-outputs", hint="Declare an 'outputs:' map of named targets under each profile in profiles.yml.")
	...
}

config?: null | {...}
[string & !="config"]: #Profile

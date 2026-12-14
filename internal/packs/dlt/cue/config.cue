@plumb(rule="dlt/config-schema", hint="Check .dlt/config.toml against required [runtime], [load], and [pipelines.<name>] settings.")

// Validates .dlt/config.toml invariants.
runtime!: {
	dlthub_telemetry!: false @plumb(rule="dlt/telemetry-disabled", hint="Set dlthub_telemetry = false under [runtime] in .dlt/config.toml.")
	...
} @plumb(rule="dlt/telemetry-disabled", hint="Add [runtime] with dlthub_telemetry = false in .dlt/config.toml.")

load!: {
	delete_completed_jobs!: true @plumb(rule="dlt/delete-completed-jobs", hint="Set delete_completed_jobs = true under [load] in .dlt/config.toml so completed load payloads do not accumulate on disk.")
	...
} @plumb(rule="dlt/delete-completed-jobs", hint="Add [load] with delete_completed_jobs = true in .dlt/config.toml so completed load payloads do not accumulate on disk.")

pipelines?: {
	[string]~(Name, _): {
		_no_double_underscore: Name & !~"__" @plumb(rule="dlt/pipeline-no-double-underscore", hint="Remove '__' from the pipeline name in .dlt/config.toml; dlt reserves '__' as its environment-variable section separator.")
		dev_mode?:             false         @plumb(rule="dlt/no-committed-dev-mode", hint="Remove dev_mode = true from .dlt/config.toml; isolate dev scratch runs via 'mise -E dev' (mise.dev.toml) with PIPELINES__<NAME>__REFRESH = 'drop_sources'.")
		destination_type?:     string
		dataset_name?:         string
		if destination_type != _|_ && destination_type == "duckdb" && dataset_name != _|_ {
			dataset_name: !=Name @plumb(rule="dlt/duckdb-dataset-name-collision", hint="Choose a dataset_name different from the pipeline name for DuckDB so schema and database names do not collide.")
		}
	}
}

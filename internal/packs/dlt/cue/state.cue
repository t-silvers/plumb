@plumb(rule="dlt/state-contract", hint="Inspect dlt state.json for lingering dev_mode or DuckDB dataset_name collisions.")

// Validates live dlt state.json against lingering dev_mode timestamped datasets and DuckDB name collisions.
pipeline_name?:    string
dataset_name?:     string & !~"_\\d{14}$" @plumb(rule="dlt/dev-mode-timestamped-dataset", hint="Reset local pipeline state and run without dev_mode; timestamped dataset_name suffixes (_YYYYMMDDHHMMSS) indicate lingering dev_mode runs.")
destination_type?: string
if destination_type != _|_ && pipeline_name != _|_ && dataset_name != _|_ {
	if destination_type =~ "(^|\\.)duckdb$" {
		dataset_name: !=pipeline_name @plumb(rule="dlt/duckdb-dataset-name-collision", hint="Configure a dataset_name distinct from pipeline_name for DuckDB pipelines to avoid catalog/schema name collisions.")
	}
}
"_local"?: {
	"_dev_mode"?: false @plumb(rule="dlt/state-dev-mode-active", hint="Run pipelines without dev_mode=True and clear stale local dev_mode pipeline state.")
	...
}

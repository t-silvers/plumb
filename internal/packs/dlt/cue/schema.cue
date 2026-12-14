@plumb(rule="dlt/schema-contract", hint="Fix silent schema drift (__v_* variant columns) or keyless merge tables in dlt schemas/*.schema.json.")

// Validates live dlt schemas/*.schema.json against silent type drift and keyless merges.
tables?: {
	[string]~(T, _): {
		if !(T =~ "^_dlt_") {
			write_disposition?: string | {disposition: string, ...}
			columns?: {
				[string]~(C, _): {
					_no_variant_col: C & !~"__v_(text|double|bigint|bool|timestamp|date|time|decimal|binary|json|wei)$" @plumb(rule="dlt/variant-column-drift", hint="Normalize upstream column types before loading to eliminate dlt '__v_*' variant columns caused by silent schema drift.")
					primary_key:     *false | bool
					merge_key:       *false | bool
					...
				}
			}
			_disp: string | *""
			if write_disposition != _|_ {
				if (write_disposition & string) != _|_ {
					_disp: write_disposition
				}
				if (write_disposition & {disposition: string}) != _|_ {
					_disp: write_disposition.disposition
				}
			}
			if _disp == "merge" && columns != _|_ {
				_keys: [for _, col in columns if col.primary_key || col.merge_key {1}]
				_merge_requires_key: true & (len(_keys) > 0) @plumb(rule="dlt/merge-requires-key", hint="Declare at least one primary_key or merge_key column on every table using write_disposition = 'merge', or switch to 'replace'/'append'.")
			}
		}
		...
	}
}

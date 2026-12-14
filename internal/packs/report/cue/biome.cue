@plumb(rule="report/biome-schema", hint="Ensure biome.json sets files.includes with exclusions for !!.beads, !!.agents, and !!openspec.")

// Validates report repository biome.json excludes .beads, .agents, and openspec so
// agent/workflow metadata never breaks `biome ci`.
files!: {
	includes!: [...string] @plumb(rule="report/biome-includes-required", hint="Add files.includes in biome.json excluding !!.beads, !!.agents, and !!openspec.")

	if includes != _|_ {
		_excl_beads:    [for p in includes if p =~ "^!!(\\*\\*/)?\\.beads(/\\*\\*)?$" {1}]
		_excl_agents:   [for p in includes if p =~ "^!!(\\*\\*/)?\\.agents(/\\*\\*)?$" {1}]
		_excl_openspec: [for p in includes if p =~ "^!!(\\*\\*/)?openspec(/\\*\\*)?$" {1}]

		_requires_exclude_beads:    true & (len(_excl_beads) > 0)    @plumb(rule="report/biome-exclude-beads", hint="Add '!!.beads' to files.includes in biome.json so beads metadata never breaks 'biome ci'.")
		_requires_exclude_agents:   true & (len(_excl_agents) > 0)   @plumb(rule="report/biome-exclude-agents", hint="Add '!!.agents' to files.includes in biome.json so installed agent skills never break 'biome ci'.")
		_requires_exclude_openspec: true & (len(_excl_openspec) > 0) @plumb(rule="report/biome-exclude-openspec", hint="Add '!!openspec' to files.includes in biome.json so OpenSpec files never break 'biome ci'.")
	}
	...
} @plumb(rule="report/biome-includes-required", hint="Configure files.includes in biome.json excluding !!.beads, !!.agents, and !!openspec.")
...

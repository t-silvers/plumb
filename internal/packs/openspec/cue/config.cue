@plumb(rule="openspec/context-or-rules", hint="Add a non-empty 'context:' description or at least one 'rules:' entry in openspec/config.yaml (do not leave bare openspec init boilerplate).")

import "struct"

// Validates openspec/config.yaml declares project-specific context or rules (not bare init boilerplate).
schema!: string & != "" @plumb(rule="openspec/schema-required", hint="Set a non-empty 'schema:' (for example, 'schema: spec-driven') in openspec/config.yaml.")

({
	context!: string & != "" @plumb(rule="openspec/context-or-rules", hint="Add a non-empty 'context:' description or at least one 'rules:' entry in openspec/config.yaml (do not leave bare openspec init boilerplate).")
	...
} | {
	context?: _|_
	rules!:   struct.MinFields(1) @plumb(rule="openspec/context-or-rules", hint="Add a non-empty 'context:' description or at least one 'rules:' entry in openspec/config.yaml (do not leave bare openspec init boilerplate).")
	...
})

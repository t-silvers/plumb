@plumb(rule="report/mise-schema", hint="Declare Quarto ('github:quarto-dev/quarto-cli') and TinyTeX ('tinytex') under [tools] in mise.toml.")

// Validates report repository mise.toml declares Quarto and TinyTeX for reproducible
// manuscript builds (.md, Texifier-ready .tex via --to latex, and .pdf).
tools!: {
	"github:quarto-dev/quarto-cli"!: _ @plumb(rule="report/mise-quarto-required", hint="Pin '\"github:quarto-dev/quarto-cli\"' under [tools] in mise.toml for reproducible manuscript builds.")
	tinytex!:                        _ @plumb(rule="report/mise-tinytex-required", hint="Pin 'tinytex' under [tools] in mise.toml for reproducible PDF/LaTeX builds.")
	...
} @plumb(rule="report/mise-tools-required", hint="Add a [tools] section in mise.toml declaring 'github:quarto-dev/quarto-cli' and 'tinytex'.")
...

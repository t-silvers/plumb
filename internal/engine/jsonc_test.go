package engine

import (
	"bytes"
	"testing"

	"cuelang.org/go/cue/cuecontext"
)

// Keep the pre-library implementation as an independent byte-for-byte oracle.
// Comparing normalized bytes also protects the input and offsets seen by CUE.
// referenceJSONC replaces // line comments, /* ... */ block comments, and trailing commas
// outside JSON strings with ASCII spaces while preserving newlines verbatim so token
// line and column positions match the original source.
func referenceJSONC(src []byte) []byte {
	out := make([]byte, len(src))
	inString := false
	escaped := false

	for i := 0; i < len(src); i++ {
		c := src[i]
		if inString {
			out[i] = c
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' {
				inString = false
			}
			continue
		}
		if c == '"' {
			inString = true
			out[i] = c
			continue
		}
		if c == '/' && i+1 < len(src) && src[i+1] == '/' {
			out[i] = ' '
			out[i+1] = ' '
			for i += 2; i < len(src); i++ {
				if src[i] == '\n' || src[i] == '\r' {
					out[i] = src[i]
					break
				}
				out[i] = ' '
			}
			continue
		}
		if c == '/' && i+1 < len(src) && src[i+1] == '*' {
			out[i] = ' '
			out[i+1] = ' '
			for i += 2; i < len(src); i++ {
				if src[i] == '*' && i+1 < len(src) && src[i+1] == '/' {
					out[i] = ' '
					out[i+1] = ' '
					i++
					break
				}
				if src[i] == '\n' || src[i] == '\r' {
					out[i] = src[i]
				} else {
					out[i] = ' '
				}
			}
			continue
		}
		out[i] = c
	}

	// Second pass: replace trailing commas before '}' or ']' outside strings.
	inString = false
	escaped = false
	for i := 0; i < len(out); i++ {
		c := out[i]
		if inString {
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' {
				inString = false
			}
			continue
		}
		if c == '"' {
			inString = true
			continue
		}
		if c == ',' {
			j := i + 1
			for j < len(out) && (out[j] == ' ' || out[j] == '\t' || out[j] == '\r' || out[j] == '\n') {
				j++
			}
			if j < len(out) && (out[j] == '}' || out[j] == ']') {
				out[i] = ' '
			}
		}
	}
	return out
}

func FuzzStripJSONC(f *testing.F) {
	for _, src := range []string{
		"", "{}", "{}/*", "{}/*/", "/*\t*/{}", "[1,\x00]", "[1,\v]", "[1,\t]", "/", "/**",
		"//line\t\r\n/*block\t\r\n β */\n{}",
		`{"雪":[1,{"u":"https://例.net/*keep*/","str":"\\\"//",},],}`,
		`["\\", "//", "/*", ",]", ",}", "\\\"/*",]`,
		`{"a":1,/* " */}`, "{\n\t\"k\":42, // tail\r\n}\n",
		`{"unterminated":"abc\`, `[,,]`, `{"a":[1,/*`, "\x00\t\n\v\r\x1f", "\xff\xfe/*\t",
	} {
		f.Add([]byte(src))
	}
	f.Fuzz(func(t *testing.T, src []byte) {
		original := bytes.Clone(src)
		got := stripJSONC(src)
		if !bytes.Equal(src, original) {
			t.Fatalf("modified source %q", original)
		}
		if want := referenceJSONC(original); !bytes.Equal(got, want) {
			t.Fatalf("stripJSONC(%q) = %q, want %q", original, got, want)
		}
	})
}

func TestJSONCCompatibility(t *testing.T) {
	for _, tc := range []struct{ src, want string }{
		{"{}/*", "{}  "},
		{"/*\t*/{}", "     {}"},
		{"[1,\x00]", "[1,\x00]"},
		{"[1,\t]", "[1 \t]"},
		{"[1,//\t\r\n]", "[1    \r\n]"},
		{`{"雪":[{"x":"//",},],}`, `{"雪":[{"x":"//" } ] }`},
	} {
		got := stripJSONC([]byte(tc.src))
		if string(got) != tc.want || !bytes.Equal(got, referenceJSONC([]byte(tc.src))) {
			t.Errorf("%q => %q, want %q", tc.src, got, tc.want)
		}
	}
	for _, src := range []string{"{}/*", "/*\t*/{}", `{"list":[1,],}`, "// comment\r\n{}"} {
		ctx := cuecontext.New()
		if _, err := DecodeJSON(ctx, "biome.jsonc", []byte(src)); err != nil {
			t.Errorf("jsonc %q: %v", src, err)
		}
		if _, err := DecodeJSON(ctx, "biome.json", []byte(src)); err == nil {
			t.Errorf("strict JSON accepted %q", src)
		}
	}
	for _, src := range []string{"[1,\x00]", "[1,\v]", `{"unterminated": "`, "[1,,]"} {
		if _, err := DecodeJSON(cuecontext.New(), "biome.jsonc", []byte(src)); err == nil {
			t.Errorf("malformed jsonc accepted %q", src)
		}
	}
}

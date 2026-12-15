package engine

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/betterleaks/betterleaks/v2/config"
	"github.com/betterleaks/betterleaks/v2/report"
	"github.com/betterleaks/betterleaks/v2/scan"
	"github.com/betterleaks/betterleaks/v2/sources"
	"github.com/betterleaks/betterleaks/v2/sources/filesystem"
	"github.com/betterleaks/betterleaks/v2/sources/prefilter"

	"github.com/t-silvers/plumb/internal/diag"
)

const (
	maxSecretFileBytes    = 5 << 20 // 5 MiB
	secretRemediationHint = "Remove the secret from tracked files and rotate it, or annotate an intentional test fixture with `betterleaks:allow`."
)

// Matches only bare `key` + assignment delimiter + quotes/whitespace right up to the value.
// Rejects suffixed keys (`citation_key_secret = ...`) and nested objects (`"citation_key": {"api_key": ...}`).
var bareKeyAssignRE = regexp.MustCompile("(?i)^key['\"`]?[ \\t]*(?:\\r?\\n[ \\t]*)?(?:=>|:{1,3}=|\\|\\||\\?=|[=:,>])[\\s'\"`=]*$")

// Non-secret modeling key prefixes exempted from generic-api-key
// (upstream betterleaks already exempts primary_key, foreign_key, natural_key, etc.).
var nonSecretKeyWords = map[string]bool{
	"bibtex":    true,
	"citation":  true,
	"cite":      true,
	"composite": true,
	"lookup":    true,
	"parent":    true,
	"partition": true,
	"sort":      true,
	"surrogate": true,
}

// Credential words that disqualify a prefix (e.g. privateCitationKey, private.citation_key).
var secretKeyWords = map[string]bool{
	"access":      true,
	"api":         true,
	"auth":        true,
	"cred":        true,
	"credential":  true,
	"credentials": true,
	"creds":       true,
	"encrypt":     true,
	"encrypted":   true,
	"hmac":        true,
	"oauth":       true,
	"pass":        true,
	"passphrase":  true,
	"passwd":      true,
	"password":    true,
	"priv":        true,
	"private":     true,
	"pwd":         true,
	"secret":      true,
	"secrets":     true,
	"sign":        true,
	"signing":     true,
	"token":       true,
	"tokens":      true,
}

type secretEngine struct {
	scanner   *scan.Scanner
	prefilter sources.PrefilterFunc
}

var defaultScanner = sync.OnceValues(func() (*secretEngine, error) {
	cfg, err := config.Default()
	if err != nil {
		return nil, err
	}
	scanner, err := scan.New(cfg)
	if err != nil {
		return nil, err
	}
	skip, err := prefilter.Compile(cfg.PrefilterExpr, prefilter.Options{})
	if err != nil {
		return nil, err
	}
	return &secretEngine{scanner: scanner, prefilter: skip}, nil
})

// ScanSecrets runs Betterleaks on a file or directory, skipping gitignored files in Git repos.
func ScanSecrets(target string, r *diag.Reporter) error {
	eng, err := defaultScanner()
	if err != nil {
		return err
	}
	info, err := os.Stat(target)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return scanPath(eng, target, r)
	}
	if files, ok := gitVisibleFiles(target); ok {
		for _, f := range files {
			if err := scanPath(eng, f, r); err != nil {
				return err
			}
		}
		return nil
	}
	// Non-git fallback: skip binaries and common vendored/cache directories.
	return filepath.WalkDir(target, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			name := d.Name()
			if p != target && (IsSkippedDir(name) || name == "target" || name == "dbt_packages" || name == "logs" || (strings.HasPrefix(name, ".") && name != ".dlt" && name != ".dbt")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		return scanPath(eng, p, r)
	})
}

func scanPath(eng *secretEngine, path string, r *diag.Reporter) error {
	if isBinaryFile(path) {
		return nil
	}
	src := &filesystem.Files{
		Path:        path,
		Prefilter:   eng.prefilter,
		MaxFileSize: maxSecretFileBytes,
	}
	_, err := eng.scanner.Scan(context.Background(), src, func(h report.Finding) error {
		if h.RuleID == "generic-api-key" && isNonSecretKeyFinding(h) {
			return nil
		}
		p := h.Location.Path
		if p == "" {
			p = path
		}
		ruleID := h.RuleID
		if ruleID != "" && !strings.HasPrefix(ruleID, "secrets/") {
			ruleID = "secrets/" + ruleID
		}
		r.Emit(diag.Diagnostic{
			Path:     p,
			Line:     h.Location.StartLine,
			Col:      h.Location.StartColumn,
			RuleID:   ruleID,
			Severity: diag.SeverityError,
			Message:  h.Description,
			Hint:     secretRemediationHint,
		})
		return nil
	})
	return err
}

func isNonSecretKeyFinding(h report.Finding) bool {
	if h.DecodeDepth != 0 || h.Match.Value == "" {
		return false
	}
	idx := strings.LastIndex(h.Match.Full, h.Match.Value)
	if idx <= 3 || !bareKeyAssignRE.MatchString(h.Match.Full[:idx]) {
		return false
	}
	col := h.Location.StartColumn - 1 - h.Match.LineColumnOffset
	if col <= 0 || col > len(h.Match.Line) {
		return false
	}
	start := col
	for start > 0 && isIdentByte(h.Match.Line[start-1]) {
		start--
	}
	words := splitIdentifierWords(h.Match.Line[start:col])
	if len(words) == 0 || !nonSecretKeyWords[words[len(words)-1]] {
		return false
	}
	for _, w := range words[:len(words)-1] {
		if secretKeyWords[w] {
			return false
		}
	}
	return true
}

func isIdentByte(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' || c == '.'
}

// splitIdentifierWords splits snake_case, kebab-case, dot.case, UPPER_CASE, and camelCase
// into lowercase words (e.g. "myAPICitation_" -> ["my", "api", "citation"]).
func splitIdentifierWords(s string) []string {
	var words []string
	start := -1
	flush := func(end int) {
		if start >= 0 && start < end {
			words = append(words, strings.ToLower(s[start:end]))
		}
		start = -1
	}
	for i := range len(s) {
		c := s[i]
		if c == '_' || c == '-' || c == '.' {
			flush(i)
			continue
		}
		if start >= 0 && c >= 'A' && c <= 'Z' {
			prev := s[i-1]
			nextLower := i+1 < len(s) && s[i+1] >= 'a' && s[i+1] <= 'z'
			prevLowerOrDigit := (prev >= 'a' && prev <= 'z') || (prev >= '0' && prev <= '9')
			if prevLowerOrDigit || (prev >= 'A' && prev <= 'Z' && nextLower) {
				flush(i)
			}
		}
		if start < 0 {
			start = i
		}
	}
	flush(len(s))
	return words
}

func isBinaryFile(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var buf [512]byte
	n, _ := f.Read(buf[:])
	return bytes.IndexByte(buf[:n], 0) >= 0
}

func gitVisibleFiles(dir string) ([]string, bool) {
	out, err := exec.Command("git", "-C", dir, "ls-files", "--cached", "--others", "--exclude-standard", "-z").Output()
	if err != nil {
		return nil, false
	}
	var files []string
	for entry := range bytes.SplitSeq(out, []byte{0}) {
		if len(entry) == 0 {
			continue
		}
		p := filepath.Join(dir, string(entry))
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			files = append(files, p)
		}
	}
	return files, true
}

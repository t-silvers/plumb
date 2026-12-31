package engine_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/t-silvers/plumb/internal/diag"
	"github.com/t-silvers/plumb/internal/engine"
)

func scanText(t *testing.T, name, content string) *diag.Reporter {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	r := diag.NewReporter()
	if err := engine.ScanSecrets(p, r); err != nil {
		t.Fatalf("ScanSecrets(%s): %v", name, err)
	}
	return r
}

func TestScanSecretsRespectsAllowMarkersAndSkipsBinaries(t *testing.T) {
	fakePAT := "ghp_" + "aB3dE5fG7hI9jK1mN3pQ5rS7tU9vW1xY3zA5"

	r := scanText(t, "config.env", "GITHUB_TOKEN="+fakePAT+"\n")
	if !r.HasErrors() || !strings.Contains(r.String(), "github-pat") {
		t.Fatalf("expected github-pat finding, got %q", r.String())
	}
	for _, d := range r.Diagnostics() {
		if d.RuleID == "" || d.Hint == "" {
			t.Fatalf("missing rule/hint: %+v", d)
		}
	}

	if r := scanText(t, "fixture.env", "GITHUB_TOKEN="+fakePAT+" # betterleaks:allow\n"); r.HasErrors() {
		t.Fatalf("allow marker should pass, got %q", r.String())
	}

	// Binary files and .venv/ are skipped directly and in non-git directory walks.
	nonGitDir := t.TempDir()
	blob := filepath.Join(nonGitDir, "warehouse.duckdb")
	if err := os.WriteFile(blob, append([]byte{0x00, 0x01, 0x02, 0x03}, []byte(fakePAT)...), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(nonGitDir, ".venv"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nonGitDir, ".venv", "leak.py"), []byte("TOKEN='"+fakePAT+"'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{blob, nonGitDir} {
		r := diag.NewReporter()
		if err := engine.ScanSecrets(target, r); err != nil || r.HasErrors() {
			t.Fatalf("expected skip for %s: err=%v out=%q", target, err, r.String())
		}
	}
}

func TestScanSecretsNonSecretKeyAllowlist(t *testing.T) {
	const highEntropy = "aB3dE5fG7hI9jK1m" // entropy > 3.5
	const citeRef = "ferguson1973"
	fakePAT := "ghp_" + "aB3dE5fG7hI9jK1mN3pQ5rS7tU9vW1xY3zA5"

	// Representative modeling-key shapes: JSON, dotted, camelCase, UPPER_SNAKE, kebab-case, and UTF-8 prefix.
	clean := strings.Join([]string{
		`{"key": "ART001", "citation_key": "` + citeRef + `", "item_type": "journalArticle"}`,
		`item.citation_key = "` + highEntropy + `"`,
		`authorCitationKey = "` + highEntropy + `"`,
		`AUTHOR_CITATION_KEY = "` + highEntropy + `"`,
		`sort-key: "` + highEntropy + `"`,
		`note = "café"; citation_key = "` + highEntropy + `"`,
	}, "\n") + "\n"
	if r := scanText(t, "fixture.py", clean); r.HasErrors() {
		t.Fatalf("non-secret modeling keys should pass:\n%s", r.String())
	}

	// Real secrets, credential-prefixed/suffixed keys, and nested secret payloads still fail.
	leaks := []struct {
		line     string
		wantRule string
	}{
		{`"api_key": "` + highEntropy + `"`, "secrets/generic-api-key"},
		{`"cache_key": "` + highEntropy + `"`, "secrets/generic-api-key"},
		{`citation_key_secret = "` + highEntropy + `"`, "secrets/generic-api-key"},
		{`private_citation_key = "` + highEntropy + `"`, "secrets/generic-api-key"},
		{`private.citation_key = "` + highEntropy + `"`, "secrets/generic-api-key"},
		{`privateCitationKey = "` + highEntropy + `"`, "secrets/generic-api-key"},
		{`myAPICitationKey = "` + highEntropy + `"`, "secrets/generic-api-key"},
		{`{"citation_key": {"api_key": "` + highEntropy + `"}}`, "secrets/generic-api-key"},
		{`{"lookup_key": "api_key", "value": "` + highEntropy + `"}`, "secrets/generic-api-key"},
		{`citation_key = "` + fakePAT + `"`, "secrets/github-pat"},
	}
	for _, tc := range leaks {
		if r := scanText(t, "leak.py", tc.line+"\n"); !r.HasErrors() || !strings.Contains(r.String(), tc.wantRule) {
			t.Errorf("%q: want %s, got %q", tc.line, tc.wantRule, r.String())
		}
	}
}

func TestScanSecretsRespectsBuiltInPrefilter(t *testing.T) {
	// Betterleaks's built-in prefilter skips lockfiles and Go module checksums (e.g. go.sum)
	// in both single-file and directory scans while still scanning regular source files.
	const sumHash = "uW7XQbcu1eoiQS7uMJvLOjPMl04bTbmY1VeRPxvbspI="
	const lockTok = "aB3dE5fG7hI9jK1mN3pQ5rS7tU9vW1xY"
	goSumLine := "golang.org/x/oauth2 v0.38.0 h1:" + sumHash + "\n"
	// Control: the same line triggers generic-api-key in a non-prefiltered file, proving prefiltering works.
	if r := scanText(t, "checksums.txt", goSumLine); !r.HasErrors() || !strings.Contains(r.String(), "secrets/generic-api-key") {
		t.Fatalf("expected control checksums.txt to trigger generic-api-key, got %q", r.String())
	}
	if r := scanText(t, "go.sum", goSumLine); r.HasErrors() {
		t.Fatalf("go.sum checksum should be prefiltered: %q", r.String())
	}

	dir := t.TempDir()
	for name, body := range map[string]string{
		"go.sum":            goSumLine,
		"package-lock.json": `{"oauth_token": "` + lockTok + `"}`,
		"poetry.lock":       `token = "` + lockTok + "\"\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r := diag.NewReporter()
	if err := engine.ScanSecrets(dir, r); err != nil || r.HasErrors() {
		t.Fatalf("prefiltered lockfiles in dir should pass: err=%v out=%q", err, r.String())
	}

	// Non-prefiltered file in the same directory still reports real leaks.
	fakePAT := "ghp_" + "aB3dE5fG7hI9jK1mN3pQ5rS7tU9vW1xY3zA5"
	if err := os.WriteFile(filepath.Join(dir, "app.go"), []byte("const tok = \""+fakePAT+"\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r = diag.NewReporter()
	if err := engine.ScanSecrets(dir, r); err != nil || !r.HasErrors() || !strings.Contains(r.String(), "github-pat") {
		t.Fatalf("expected github-pat in app.go: err=%v out=%q", err, r.String())
	}

	// Relative path and git-tracked go.sum (gitVisibleFiles code path) are also prefiltered.
	if _, err := exec.LookPath("git"); err == nil {
		gitDir := t.TempDir()
		if out, err := exec.Command("git", "init", "-q", gitDir).CombinedOutput(); err != nil {
			t.Fatalf("git init: %v (%s)", err, out)
		}
		if err := os.WriteFile(filepath.Join(gitDir, "go.sum"), []byte(goSumLine), 0o600); err != nil {
			t.Fatal(err)
		}
		r = diag.NewReporter()
		if err := engine.ScanSecrets(gitDir, r); err != nil || r.HasErrors() {
			t.Fatalf("git-visible go.sum should be prefiltered: err=%v out=%q", err, r.String())
		}
		t.Chdir(gitDir)
		r = diag.NewReporter()
		if err := engine.ScanSecrets("go.sum", r); err != nil || r.HasErrors() {
			t.Fatalf("relative go.sum should be prefiltered: err=%v out=%q", err, r.String())
		}
	}
}

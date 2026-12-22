package lint

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeTranscript(t *testing.T, lines ...string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "transcript.jsonl")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLastTurnStart(t *testing.T) {
	want := time.Date(2026, 12, 22, 16, 30, 10, 0, time.UTC)

	t.Run("antigravity tracks latest USER_INPUT and handles >64KiB lines", func(t *testing.T) {
		p := writeTranscript(t,
			`{"source":"USER_EXPLICIT","type":"USER_INPUT","created_at":"2026-12-22T16:20:00Z"}`,
			`{"source":"MODEL","type":"PLANNER_RESPONSE","thinking":"`+strings.Repeat("x", 128<<10)+`"}`,
			`{"source":"USER_EXPLICIT","type":"USER_INPUT","created_at":"2026-12-22T16:30:10Z"}`,
			`{"source":"SYSTEM","type":"SYSTEM_MESSAGE","created_at":"2026-12-22T16:31:00Z"}`,
		)
		got, ok := lastTurnStart(p, "antigravity")
		if !ok || !got.Equal(want) {
			t.Fatalf("got (%v, %v), want (%v, true)", got, ok, want)
		}
	})

	t.Run("codex tracks task_started and ignores same-turn UserMessage steers", func(t *testing.T) {
		p := writeTranscript(t,
			`{"timestamp":"2026-12-22T16:20:00Z","type":"session_meta","payload":{}}`,
			`{"timestamp":"2026-12-22T16:20:01Z","type":"event_msg","payload":{"type":"task_started","turn_id":"t1"}}`,
			`{"timestamp":"2026-12-22T16:30:10Z","type":"event_msg","payload":{"type":"task_started","turn_id":"t2"}}`,
			`{"timestamp":"2026-12-22T16:30:15Z","type":"response_item","payload":{"type":"message","role":"user"}}`,
			`{"timestamp":"2026-12-22T16:30:20Z","type":"event_msg","payload":{"type":"item_completed","turn_id":"t2","item":{"type":"UserMessage"}}}`,
		)
		got, ok := lastTurnStart(p, "codex")
		if !ok || !got.Equal(want) {
			t.Fatalf("got (%v, %v), want (%v, true)", got, ok, want)
		}
	})

	t.Run("claude tracks human user prompt and skips tool_result, isMeta, and stop feedback", func(t *testing.T) {
		p := writeTranscript(t,
			`{"type":"user","timestamp":"2026-12-22T16:20:00Z","message":{"role":"user","content":"turn 1"}}`,
			`{"type":"user","timestamp":"2026-12-22T16:30:10Z","message":{"role":"user","content":[{"type":"text","text":"turn 2"}]}}`,
			`{"type":"assistant","timestamp":"2026-12-22T16:30:11Z","message":{"role":"assistant","content":[]}}`,
			`{"type":"user","timestamp":"2026-12-22T16:30:12Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"u1","content":"ok"}]}}`,
			`{"type":"user","isMeta":true,"timestamp":"2026-12-22T16:30:13Z","message":{"role":"user","content":"injected"}}`,
			`{"type":"user","timestamp":"2026-12-22T16:30:14Z","message":{"role":"user","content":"Stop hook feedback:\nfix it"}}`,
		)
		got, ok := lastTurnStart(p, "claude")
		if !ok || !got.Equal(want) {
			t.Fatalf("got (%v, %v), want (%v, true)", got, ok, want)
		}
	})

	t.Run("fallbacks return false on missing, malformed, unrecognized, or missing-timestamp inputs", func(t *testing.T) {
		for _, tc := range []struct{ name, path, harness string }{
			{"empty-path", "", "antigravity"},
			{"missing", filepath.Join(t.TempDir(), "missing.jsonl"), "antigravity"},
			{"empty-file", writeTranscript(t), "antigravity"},
			{"malformed", writeTranscript(t, `{"source":"USER_EXPLICIT","type":"USER_INPUT","created_at":"2026-12-22T16:30:10Z"}`, `{broken`), "antigravity"},
			{"unrecognized", writeTranscript(t, `{"hello":"world"}`), "antigravity"},
			{"no-turn", writeTranscript(t, `{"source":"MODEL","type":"PLANNER_RESPONSE"}`), "antigravity"},
			{"latest-turn-missing-ts", writeTranscript(t,
				`{"source":"USER_EXPLICIT","type":"USER_INPUT","created_at":"2026-12-22T16:20:00Z"}`,
				`{"source":"USER_EXPLICIT","type":"USER_INPUT"}`,
			), "antigravity"},
			{"codex-unknown-type", writeTranscript(t, `{"type":"other","payload":{}}`), "codex"},
			{"codex-no-events", writeTranscript(t, `{"type":"response_item","payload":{"type":"message","role":"user"}}`), "codex"},
			{"unsupported-harness", writeTranscript(t, `{"type":"USER_INPUT"}`), "other"},
		} {
			if got, ok := lastTurnStart(tc.path, tc.harness); ok {
				t.Fatalf("%s: expected ok=false, got (%v, true)", tc.name, got)
			}
		}
	})
}

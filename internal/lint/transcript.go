package lint

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"time"
)

// lastTurnStart streams a harness JSONL transcript (with no line-length cap) and
// returns the start timestamp of the latest human user turn. Returns (zero, false)
// on any I/O, JSON, schema, or missing-timestamp gap so callers fail safe.
func lastTurnStart(path, harness string) (time.Time, bool) {
	if strings.TrimSpace(path) == "" {
		return time.Time{}, false
	}
	f, err := os.Open(path)
	if err != nil {
		return time.Time{}, false
	}
	defer f.Close()

	var p turnStartParser
	p.harness = harness
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadBytes('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return time.Time{}, false
		}
		if trimmed := bytes.TrimSpace(line); len(trimmed) > 0 && !p.feed(trimmed) {
			return time.Time{}, false
		}
		if errors.Is(err, io.EOF) {
			break
		}
	}
	return p.turnStart, !p.turnStart.IsZero()
}

type turnStartParser struct {
	harness       string
	turnStart     time.Time
	currentTurnID string
}

func (p *turnStartParser) feed(line []byte) bool {
	switch p.harness {
	case "antigravity":
		return p.feedAntigravity(line)
	case "codex":
		return p.feedCodex(line)
	case "claude":
		return p.feedClaude(line)
	default:
		return false
	}
}

func (p *turnStartParser) feedAntigravity(line []byte) bool {
	var rec struct {
		Source    string `json:"source"`
		Type      string `json:"type"`
		CreatedAt string `json:"created_at"`
		Timestamp string `json:"timestamp"`
	}
	if err := json.Unmarshal(line, &rec); err != nil || rec.Type == "" {
		return false
	}
	if rec.Type == "USER_INPUT" && (rec.Source == "" || rec.Source == "USER_EXPLICIT") {
		p.turnStart = parseTimestamp(rec.CreatedAt, rec.Timestamp)
	}
	return true
}

func (p *turnStartParser) feedCodex(line []byte) bool {
	var rec struct {
		Timestamp string          `json:"timestamp"`
		Type      string          `json:"type"`
		Payload   json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal(line, &rec); err != nil {
		return false
	}
	switch rec.Type {
	case "session_meta", "turn_context", "world_state", "token_usage_record", "compacted", "inter_agent_communication_metadata", "response_item":
		return true
	case "event_msg":
	default:
		return false
	}

	var ev struct {
		Type      string `json:"type"`
		TurnID    string `json:"turn_id"`
		StartedAt int64  `json:"started_at"`
		Item      struct {
			Type string `json:"type"`
		} `json:"item"`
	}
	if err := json.Unmarshal(rec.Payload, &ev); err != nil {
		return false
	}
	switch {
	case ev.Type == "task_started":
		ts := parseTimestamp(rec.Timestamp)
		if ts.IsZero() && ev.StartedAt > 0 {
			ts = time.Unix(ev.StartedAt, 0).UTC()
		}
		p.turnStart, p.currentTurnID = ts, ev.TurnID
	case ev.Type == "item_completed" && ev.Item.Type == "UserMessage":
		// Keep task_started's timestamp for the same turn_id (including mid-turn steers).
		if p.turnStart.IsZero() || ev.TurnID == "" || ev.TurnID != p.currentTurnID {
			p.turnStart, p.currentTurnID = parseTimestamp(rec.Timestamp), ev.TurnID
		}
	}
	return true
}

func (p *turnStartParser) feedClaude(line []byte) bool {
	var rec struct {
		Type      string `json:"type"`
		IsMeta    bool   `json:"isMeta"`
		Timestamp string `json:"timestamp"`
		Message   struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if err := json.Unmarshal(line, &rec); err != nil || rec.Type == "" {
		return false
	}
	if rec.Type == "user" && !rec.IsMeta && isClaudeHumanPrompt(rec.Message.Content) {
		p.turnStart = parseTimestamp(rec.Timestamp)
	}
	return true
}

func isClaudeHumanPrompt(raw json.RawMessage) bool {
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		s = strings.TrimSpace(s)
		return s != "" && !strings.HasPrefix(s, "Stop hook feedback:")
	}
	var blocks []struct{ Type, Text string }
	if err := json.Unmarshal(raw, &blocks); err != nil || len(blocks) == 0 {
		return false
	}
	for _, b := range blocks {
		if b.Type == "tool_result" {
			continue
		}
		if b.Type != "text" {
			return true
		}
		if t := strings.TrimSpace(b.Text); t != "" && !strings.HasPrefix(t, "Stop hook feedback:") {
			return true
		}
	}
	return false
}

func parseTimestamp(candidates ...string) time.Time {
	for _, raw := range candidates {
		if raw = strings.TrimSpace(raw); raw != "" {
			if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
				return t
			}
		}
	}
	return time.Time{}
}

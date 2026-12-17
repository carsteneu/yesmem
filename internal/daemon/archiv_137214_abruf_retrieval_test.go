package daemon

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/carsteneu/yesmem/internal/models"
)

// archiv_137214_abruf: retrieval detail paths. The question is whether an
// existing read path can return the full original — separated from what the
// indexer stored. Assertions describe the desired bounded-but-complete
// retrieval (full body reachable, or a continuation instead of a silent cut).

func archiv137214LongBody() string {
	var sb strings.Builder
	for i := 0; i < 2499; i++ {
		sb.WriteString("ä")
	}
	sb.WriteString("x") // len 4999; next ä straddles 5000
	sb.WriteString("ä")
	for sb.Len() < 7000 {
		sb.WriteString("ä")
	}
	sb.WriteString(" MARKbetween5000und10240 ")
	for sb.Len() < 10238 {
		sb.WriteString("ä")
	}
	if sb.Len()%2 == 0 {
		sb.WriteString("y") // len 10239; next ä straddles 10240
	}
	sb.WriteString("ä")
	for sb.Len() < 12000 {
		sb.WriteString("ä")
	}
	return sb.String() + " MARK10240visible ENDMARK137214"
}

// archiv137214Preview is the UTF-8-safe 10240 preview (10239 bytes here).
func archiv137214Preview(full string) string {
	return archiv137214PreviewPrefix(full, 10240)
}

// archiv137214PreviewPrefix returns the longest valid-UTF-8 prefix of full
// with at most limit bytes.
func archiv137214PreviewPrefix(full string, limit int) string {
	n := limit
	if n > len(full) {
		n = len(full)
	}
	for n > 0 && !utf8.ValidString(full[:n]) {
		n--
	}
	return full[:n]
}

func archivSeedDaemon(t *testing.T) (*Handler, string, string) {
	t.Helper()
	h, store := mustHandler(t)
	ts := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	sessID := "opencode:ses_archiv_daemon"
	full := archiv137214LongBody()
	if err := store.UpsertSession(&models.Session{ID: sessID, Project: "/archiv", StartedAt: ts}); err != nil {
		t.Fatal(err)
	}
	msgs := []models.Message{
		{SessionID: sessID, SourceAgent: "opencode", Role: "user", MessageType: "text", Content: "archiv daemon prompt", Timestamp: ts, Sequence: 0},
		{SessionID: sessID, SourceAgent: "opencode", Role: "assistant", MessageType: "tool_use", ToolName: "execute", Content: "command=archiv-probe", Timestamp: ts, Sequence: 1},
		{SessionID: sessID, SourceAgent: "opencode", Role: "user", MessageType: "tool_result", Content: archiv137214Preview(full), ContentBlob: []byte(full), Timestamp: ts, Sequence: 2},
	}
	if err := store.InsertMessages(msgs); err != nil {
		t.Fatal(err)
	}
	// Blob-only thinking row written directly (bypasses the insert-time
	// content copy), so the full/paginated fallback is genuinely exercised.
	if _, err := store.MessagesDB().Exec(`INSERT INTO messages
		(session_id, source_agent, role, message_type, content, content_blob, tool_name, file_path, timestamp, sequence, model)
		VALUES (?, 'opencode', 'assistant', 'thinking', '', ?, '', '', '2026-12-14T12:00:00Z', 3, '')`,
		sessID, []byte("archiv daemon thinking needle_archiv")); err != nil {
		t.Fatal(err)
	}
	return h, sessID, full
}

func archivBlocks(t *testing.T, resp Response) []map[string]any {
	t.Helper()
	if resp.Error != "" {
		t.Fatalf("handler error: %s", resp.Error)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(resp.Result), &payload); err != nil {
		// jsonResponse may wrap the value; fall back to raw reflection below.
		t.Fatalf("unmarshal response: %v raw=%q", err, resp.Result)
	}
	raw, ok := payload["blocks"].([]any)
	if !ok {
		t.Fatalf("response has no blocks array: %s", resp.Result)
	}
	out := make([]map[string]any, 0, len(raw))
	for _, b := range raw {
		if m, ok := b.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// CHARACTERIZATION of the current expand_context range output plus the
// separate open gap. formatMessageRange cuts content at 5000 bytes and uses
// the blob only when content is empty, so neither the marker between 5000
// and 10240 nor the end marker reach the caller even though the blob holds
// both. A next message range does NOT fetch the rest of the same message,
// and there is no intra-message continuation path today — that missing
// rest is reported as an open interface decision, not demanded as full text
// in the first answer.
func TestArchiv137214ExpandContextRangeCharacterization(t *testing.T) {
	h, sessID, full := archivSeedDaemon(t)
	resp := h.handleExpandContext(map[string]any{"thread_id": sessID, "message_range": "2-2"})
	blocks := archivBlocks(t, resp)
	if len(blocks) != 1 {
		t.Fatalf("want 1 block, got %d", len(blocks))
	}
	content, _ := blocks[0]["content"].(string)
	// Ist: after the framing header, the body is the UTF-8-safe 5000 prefix
	// (4999 bytes, rune straddles) + "...". Compare by hash, not raw length.
	body := content
	// Strip framing: "[Messages ...]\n\n--- ... ---\n" (header spans the
	// first two lines; the body follows).
	lines := strings.SplitN(body, "\n", 4)
	if len(lines) < 4 {
		t.Fatalf("unexpected framing: %q", content[:min(120, len(content))])
	}
	body = lines[3]
	body = strings.TrimSuffix(body, "\n")
	want := archiv137214PreviewPrefix(full, 5000) + "..."
	if body != want {
		t.Fatalf("characterization: framed body mismatch (len=%d want=%d)", len(body), len(want))
	}
	if !utf8.ValidString(content) {
		t.Fatal("expanded range split a UTF-8 rune at the 5000 cut")
	}
	// The rest of the SAME message is unreachable today: the between-marker
	// and the end marker are absent, and no following range returns them.
	if strings.Contains(content, "MARKbetween5000und10240") {
		t.Fatal("unexpected: between-marker visible in the 5000 cut")
	}
	if strings.Contains(content, "ENDMARK137214") {
		t.Fatal("unexpected: end marker visible in the 5000 cut")
	}
	t.Logf("NOTE: the tail of seq 2 beyond the 5000 default stays in the content_blob; it is reachable via the explicit message_offset/message_limit continuation (TestArchiv137214ExpandContextContinuation), never by widening the default.")
	// Sanity: the stored blob really holds the full visible test body.
	if !strings.Contains(string([]byte(full)), "ENDMARK137214") {
		t.Fatal("fixture itself must contain the end marker")
	}
}

// Without a valid freeze the range read must still come from messages.db
// (the enrich path), not from frozen stubs. Same session, no proxy state.
func TestArchiv137214ExpandContextWithoutFreeze(t *testing.T) {
	h, sessID, _ := archivSeedDaemon(t)
	resp := h.handleExpandContext(map[string]any{"thread_id": sessID, "message_range": "0-1"})
	blocks := archivBlocks(t, resp)
	if len(blocks) == 0 {
		t.Fatal("range without freeze returned no blocks")
	}
	joined := ""
	for _, b := range blocks {
		if c, ok := b["content"].(string); ok {
			joined += c
		}
	}
	if !strings.Contains(joined, "archiv daemon prompt") {
		t.Fatalf("freeze-less range read lost the prompt: %q", joined)
	}
}

// get_session full/paginated may stay a preview with precise retrieval
// help (orchestrator directive): content is returned, blob-only thinking
// falls back to the blob, and long tool_results carry a continuation hint
// via expand_context offset/limit instead of pretending completeness.
func archivFullMessages(t *testing.T, resp Response) []lightMsg {
	t.Helper()
	if resp.Error != "" {
		t.Fatalf("get_session error: %s", resp.Error)
	}
	var payload struct {
		Messages []lightMsg `json:"messages"`
	}
	if err := json.Unmarshal([]byte(resp.Result), &payload); err != nil {
		t.Fatalf("unmarshal messages: %v raw=%q", err, resp.Result)
	}
	return payload.Messages
}

func archivFindMsg(msgs []lightMsg, seq int) *lightMsg {
	for i := range msgs {
		if msgs[i].Sequence == seq {
			return &msgs[i]
		}
	}
	return nil
}

func TestArchiv137214GetSessionFullReturnsBlobBodies(t *testing.T) {
	h, sessID, full := archivSeedDaemon(t)
	msgs := archivFullMessages(t, h.handleGetSession(map[string]any{"session_id": sessID, "mode": "full"}))
	tr := archivFindMsg(msgs, 2)
	if tr == nil {
		t.Fatal("tool_result seq 2 missing in full mode")
	}
	// Preview stays; the tail is reachable via expand_context continuation
	// (pinned by the offset tests below), not by silently widening full.
	if tr.Content != archiv137214Preview(full) {
		t.Fatalf("full mode must return the stored preview (%d bytes), got %d", len(archiv137214Preview(full)), len(tr.Content))
	}
	// F1: the preview must be marked as truncated with a retrieval hint.
	if !tr.Truncated {
		t.Fatal("full mode tool_result preview must carry truncated=true")
	}
	if tr.ContentBytes != len(full) {
		t.Fatalf("content_bytes=%d, want full stored body length %d", tr.ContentBytes, len(full))
	}
	var fullPayload map[string]any
	if err := json.Unmarshal([]byte(h.handleGetSession(map[string]any{"session_id": sessID, "mode": "full"}).Result), &fullPayload); err != nil {
		t.Fatal(err)
	}
	hint, _ := fullPayload["hint"].(string)
	if !strings.Contains(hint, "expand_context") || !strings.Contains(hint, "message_offset") {
		t.Fatalf("full mode must carry an expand_context hint, got %q", hint)
	}
	if trunc, _ := fullPayload["truncated"].(bool); !trunc {
		t.Fatal("full mode must carry truncated=true at payload level")
	}
	thinking := archivFindMsg(msgs, 3)
	if thinking == nil || thinking.Content != "archiv daemon thinking needle_archiv" {
		t.Fatalf("full mode must fall back to the blob for thinking, got %+v", thinking)
	}
}

// Paginated uses the same full path for its window.
func TestArchiv137214GetSessionPaginatedReturnsBlobBodies(t *testing.T) {
	h, sessID, full := archivSeedDaemon(t)
	msgs := archivFullMessages(t, h.handleGetSession(map[string]any{"session_id": sessID, "mode": "paginated", "offset": float64(2), "limit": float64(2)}))
	if len(msgs) != 2 {
		t.Fatalf("paginated offset 2 limit 2 must return 2 msgs, got %d", len(msgs))
	}
	if msgs[0].Content != archiv137214Preview(full) {
		t.Fatalf("paginated tool_result must be the stored preview (%d bytes), got %d", len(archiv137214Preview(full)), len(msgs[0].Content))
	}
	if msgs[1].Content != "archiv daemon thinking needle_archiv" {
		t.Fatalf("paginated thinking must fall back to the blob, got %q", msgs[1].Content)
	}
}

// Explicit intra-message continuation: message_range pins one DB sequence,
// message_offset/message_limit walk the visible body in bounded, UTF-8-safe
// steps with total/next metadata. Union of the steps must equal the full
// visible body; a step past the end returns empty with next=null.
func TestArchiv137214ExpandContextContinuation(t *testing.T) {
	h, sessID, full := archivSeedDaemon(t)
	type cont struct {
		Content       string `json:"content"`
		TotalBytes    int    `json:"total_bytes"`
		ReturnedBytes int    `json:"returned_bytes"`
		NextOffset    *int   `json:"next_offset"`
	}
	fetch := func(offset, limit int) cont {
		t.Helper()
		resp := h.handleExpandContext(map[string]any{
			"thread_id": sessID, "message_range": "2-2",
			"message_offset": float64(offset), "message_limit": float64(limit),
		})
		blocks := archivBlocks(t, resp)
		if len(blocks) != 1 {
			t.Fatalf("offset %d: want 1 block, got %d", offset, len(blocks))
		}
		raw, _ := json.Marshal(blocks[0]["continuation"])
		var c cont
		if err := json.Unmarshal(raw, &c); err != nil {
			t.Fatalf("offset %d: continuation unmarshal: %v raw=%s", offset, err, raw)
		}
		if c.TotalBytes != len(full) {
			t.Fatalf("offset %d: total_bytes=%d, want %d", offset, c.TotalBytes, len(full))
		}
		if c.ReturnedBytes != len(c.Content) {
			t.Fatalf("offset %d: returned_bytes=%d, content len=%d", offset, c.ReturnedBytes, len(c.Content))
		}
		if !utf8.ValidString(c.Content) {
			t.Fatalf("offset %d: window split a UTF-8 rune", offset)
		}
		return c
	}
	var joined strings.Builder
	seenBetween, seenEnd := false, false
	for offset := 0; ; {
		c := fetch(offset, 4000)
		joined.WriteString(c.Content)
		if strings.Contains(c.Content, "MARKbetween5000und10240") {
			seenBetween = true
		}
		if strings.Contains(c.Content, "ENDMARK137214") {
			seenEnd = true
		}
		if c.NextOffset == nil {
			break
		}
		if *c.NextOffset != offset+len(c.Content) {
			t.Fatalf("next_offset=%d, want %d (offset %d + returned %d)", *c.NextOffset, offset+len(c.Content), offset, len(c.Content))
		}
		offset = *c.NextOffset
		if offset > len(full)+8000 {
			t.Fatal("continuation did not terminate")
		}
	}
	if joined.String() != full {
		t.Fatalf("continuation union (%d bytes) != full body (%d bytes)", joined.Len(), len(full))
	}
	if !seenBetween || !seenEnd {
		t.Fatalf("continuation missed markers: between=%v end=%v", seenBetween, seenEnd)
	}
	// Past-the-end step: empty, next null, total still reported.
	c := fetch(len(full), 4000)
	if c.Content != "" || c.NextOffset != nil {
		t.Fatalf("past-end step must be empty with next=null, got %+v", c)
	}
	// Multi-message range with offset is rejected (exactly one message).
	resp := h.handleExpandContext(map[string]any{
		"thread_id": sessID, "message_range": "0-2",
		"message_offset": float64(0), "message_limit": float64(100),
	})
	if resp.Error == "" {
		t.Fatalf("multi-message range with offset must fail, got %s", resp.Result)
	}
	// Server-side cap: an explicit huge limit is clamped to 20000, never
	// returns the whole body unbounded in one call beyond the cap.
	big := fetch(0, 1000000000)
	if big.ReturnedBytes > 20000 {
		t.Fatalf("explicit limit must be capped at 20000, got %d", big.ReturnedBytes)
	}
	// Query mode with offset/limit is rejected (not silently ignored).
	resp = h.handleExpandContext(map[string]any{
		"thread_id": sessID, "query": "archiv",
		"message_offset": float64(0), "message_limit": float64(100),
	})
	if resp.Error == "" {
		t.Fatalf("query mode with offset/limit must fail, got %s", resp.Result)
	}
	// Non-numeric offset type is rejected, not ignored.
	resp = h.handleExpandContext(map[string]any{
		"thread_id": sessID, "message_range": "2-2",
		"message_offset": "3", "message_limit": float64(100),
	})
	if resp.Error == "" {
		t.Fatalf("string offset must fail, got %s", resp.Result)
	}
}

// Recent/summary light mode is explicitly bounded (500B) — it must stay
// bounded but must not pretend completeness: the tool_result preview tail
// beyond 500 is cut, which is fine as long as full/paginated above work.
func TestArchiv137214GetSessionRecentStaysBounded(t *testing.T) {
	h, sessID, _ := archivSeedDaemon(t)
	resp := h.handleGetSession(map[string]any{"session_id": sessID, "mode": "recent", "limit": float64(1)})
	if resp.Error != "" {
		t.Fatalf("recent error: %s", resp.Error)
	}
	var payload struct {
		Messages []lightMsg `json:"messages"`
	}
	if err := json.Unmarshal([]byte(resp.Result), &payload); err != nil {
		t.Fatalf("unmarshal recent: %v", err)
	}
	if len(payload.Messages) != 1 {
		t.Fatalf("recent limit 1 must return 1 msg, got %d", len(payload.Messages))
	}
	// F3: the 500-byte light cut must be UTF-8-safe (no split rune).
	if !utf8.ValidString(payload.Messages[0].Content) {
		t.Fatal("recent light cut split a UTF-8 rune at 500 bytes")
	}
	// The last message is thinking (blob-only); light mode reads content only.
	// Bounded is acceptable here — the assertion is only that it does not
	// crash and returns the requested window. Completeness is pinned by the
	// full/paginated tests above.
}

package indexer

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/carsteneu/yesmem/internal/models"
	"github.com/carsteneu/yesmem/internal/storage"

	_ "modernc.org/sqlite"
)

// archiv_137214_abruf: A1 retrieval chain — indexing loss must be separated
// from presentation limits. These tests assert the DESIRED original-preserving
// behaviour so the RED run on the unpatched tree proves the gap; they are not
// new product behaviour and must not be weakened to pass.

// archivLongOutput builds a long tool output with:
//   - a marker BETWEEN 5000 and 10240 bytes,
//   - a marker beyond 10240 bytes,
//   - a 2-byte rune (ä) that genuinely straddles each cut boundary: the
//     first byte lands at offset limit-1 and the second at limit, so a naive
//     [:limit] cut splits it. A UTF-8-safe preview may be shorter than the
//     byte limit (10239 bytes) — that is correct, not a failure.
// Bytes before the cut must stay a strict prefix of the source.
func archivLongOutput() string {
	var sb strings.Builder
	// 2499×ä (4998 bytes) + "x" = 4999 bytes; next ä straddles 5000.
	for i := 0; i < 2499; i++ {
		sb.WriteString("ä")
	}
	sb.WriteString("x")
	sb.WriteString("ä")
	for sb.Len() < 7000 {
		sb.WriteString("ä")
	}
	sb.WriteString(" MARKbetween5000und10240 ")
	// Fill to an EVEN byte length below 10240 with ä runs, then one ASCII
	// byte to reach exactly 10239; the next ä straddles 10240.
	for sb.Len() < 10238 {
		sb.WriteString("ä")
	}
	if sb.Len()%2 == 0 {
		sb.WriteString("y")
	}
	sb.WriteString("ä")
	for sb.Len() < 12000 {
		sb.WriteString("ä")
	}
	return sb.String() + " MARK10240visible ENDMARK137214"
}

// archivPreviewCheck asserts the UTF-8-safe preview contract: valid UTF-8,
// no replacement chars, a strict prefix of the source, at most limit bytes,
// and (because a rune straddles the limit) exactly limit-1 bytes here.
func archivPreviewCheck(t *testing.T, preview, full string, limit int) {
	t.Helper()
	if len(preview) > limit {
		t.Fatalf("preview %d bytes exceeds limit %d", len(preview), limit)
	}
	if len(preview) != limit-1 {
		t.Fatalf("UTF-8-safe preview must be %d bytes (rune straddles %d), got %d", limit-1, limit, len(preview))
	}
	if !utf8.ValidString(preview) {
		t.Fatalf("preview cut at %d bytes split a UTF-8 rune (invalid UTF-8)", limit)
	}
	if strings.ContainsRune(preview, '\uFFFD') {
		t.Fatalf("preview cut at %d bytes produced replacement characters", limit)
	}
	if !strings.HasPrefix(full, preview) {
		t.Fatal("preview is not a strict prefix of the source before the cut")
	}
}

func archivToolPart(name, output string) opencodeDBPart {
	return opencodeDBPart{
		Type: "tool",
		Name: name,
		ToolState: &opencodeToolState{
			Status: "completed",
			Input:  json.RawMessage(`{"command":"archiv-probe"}`),
			Output: output,
		},
	}
}

// The v1/v2-inline state.output path must keep the full text in the blob, the
// 10240 preview in content, and sequences must be DB-sequences (0-based per
// session), never a proxy index.
func TestArchiv137214StateOutputBlobPreservesFull(t *testing.T) {
	full := archivLongOutput()
	msgs := mapOpencodeMessages([]opencodeDBMessage{
		{ID: "m1", SessionID: "ses_a", Role: "user", Part: opencodeDBPart{Type: "text", Text: "probe please"}},
		{ID: "m2", SessionID: "ses_a", Role: "assistant", Part: archivToolPart("execute", full)},
	})
	if len(msgs) != 3 {
		t.Fatalf("want 3 msgs (text, tool_use, tool_result), got %d", len(msgs))
	}
	tr := msgs[2]
	if tr.MessageType != "tool_result" {
		t.Fatalf("want tool_result, got %s", tr.MessageType)
	}
	if len(tr.ContentBlob) != len(full) {
		t.Fatalf("blob must hold the full output (%d bytes), got %d — indexing loss", len(full), len(tr.ContentBlob))
	}
	archivPreviewCheck(t, tr.Content, full, 10240)
	if !strings.Contains(tr.Content, "MARKbetween5000und10240") {
		t.Fatal("10240 preview must contain the marker between 5000 and 10240")
	}
	// Content-column reads (GetMessageContents shape) can never see the end.
	if strings.Contains(tr.Content, "ENDMARK137214") {
		t.Fatal("preview unexpectedly contains the end marker")
	}
	if tr.Sequence != 2 {
		t.Fatalf("tool_result sequence must be DB sequence 2, got %d", tr.Sequence)
	}
}

// session_part state.content must survive into the blob in full (the fix:
// no cap in toolOutputText). Before the fix, bytes past 10240 were destroyed
// at indexing time — no later read could recover them.
// them, even though the mapper's blob branch would have preserved them.
func TestArchiv137214StateContentFullSurvivesIndexing(t *testing.T) {
	full := archivLongOutput()
	part := opencodeDBPart{
		Type: "tool",
		Name: "execute",
		ToolState: &opencodeToolState{
			Status: "completed",
			Input:  json.RawMessage(`{"command":"archiv-probe"}`),
			Content: []opencodeToolContent{
				{Type: "text", Text: full[:6000]},
				{Type: "text", Text: full[6000:]},
			},
		},
	}
	msgs := mapOpencodeMessages([]opencodeDBMessage{
		{ID: "m1", SessionID: "ses_part", Role: "assistant", Part: part},
	})
	if len(msgs) != 2 {
		t.Fatalf("want 2 msgs, got %d", len(msgs))
	}
	tr := msgs[1]
	if string(tr.ContentBlob) != full {
		t.Fatalf("state.content full text must survive into the blob (%d bytes), got %d — indexing loss before blob", len(full), len(tr.ContentBlob))
	}
	if !strings.Contains(string(tr.ContentBlob), "ENDMARK137214") {
		t.Fatal("end marker lost at indexing time")
	}
}

// Tool errors (object and string), pending/stateless and running tools must
// stay findable with their shapes and sequences intact.
func TestArchiv137214ToolShapesAndSequencesTwoSessions(t *testing.T) {
	dbMsgs := []opencodeDBMessage{
		{ID: "a1", SessionID: "ses_a", Role: "user", Part: opencodeDBPart{Type: "text", Text: "session A prompt"}},
		{ID: "a2", SessionID: "ses_a", Role: "assistant", Part: opencodeDBPart{Type: "tool", Name: "read", ToolState: &opencodeToolState{Status: "error", Input: json.RawMessage(`{"path":"missing"}`), Error: json.RawMessage(`{"type":"tool.execution","message":"archiv error object"}`)}}},
		{ID: "a3", SessionID: "ses_a", Role: "assistant", Part: opencodeDBPart{Type: "tool", Name: "execute", ToolState: &opencodeToolState{Status: "error", Input: json.RawMessage(`{"command":"false"}`), Error: json.RawMessage(`"archiv error string"`)}}},
		{ID: "a4", SessionID: "ses_a", Role: "assistant", Part: opencodeDBPart{Type: "tool", Name: "execute", ToolState: &opencodeToolState{Status: "running", Input: json.RawMessage(`{"command":"sleep 1"}`)}}},
		{ID: "a5", SessionID: "ses_a", Role: "assistant", Part: opencodeDBPart{Type: "tool", Name: "execute"}},
		{ID: "a6", SessionID: "ses_a", Role: "assistant", Part: opencodeDBPart{Type: "reasoning", Text: "archiv thinking body"}},
		{ID: "b1", SessionID: "ses_b", Role: "user", Part: opencodeDBPart{Type: "text", Text: "session B prompt"}},
		// Parallel tools in the same turn (session C): two tool parts back to
		// back must keep use/result adjacency and dense DB sequences.
		{ID: "c1", SessionID: "ses_c", Role: "assistant", Part: opencodeDBPart{Type: "tool", Name: "read", ToolState: &opencodeToolState{Status: "completed", Input: json.RawMessage(`{"path":"a"}`), Output: "parallel result A"}}},
		{ID: "c2", SessionID: "ses_c", Role: "assistant", Part: opencodeDBPart{Type: "tool", Name: "read", ToolState: &opencodeToolState{Status: "completed", Input: json.RawMessage(`{"path":"b"}`), Output: "parallel result B"}}},
	}
	msgs := mapOpencodeMessages(dbMsgs)
	// A: text(0) + use/error(1,2) + use/error(3,4) + running use/result(5,6)
	// + stateless use(7) + thinking(8); B: text(9); C parallel: use/result(10,11) + use/result(12,13).
	// A running tool still gets an (empty) tool_result row — see
	// opencode_mapper_test.go RunningTool.
	if len(msgs) != 14 {
		t.Fatalf("want 14 msgs (A=9, B=1, C parallel=4), got %d: %+v", len(msgs), msgs)
	}
	// Sequences are dense 0..n per mapper call; the storage UNIQUE key is
	// (normalized session, sequence) — two sessions share no keyspace.
	for i, want := range []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13} {
		if msgs[i].Sequence != want {
			t.Fatalf("msg %d sequence = %d, want %d", i, msgs[i].Sequence, want)
		}
	}
	if msgs[2].Content != "archiv error object" {
		t.Fatalf("error object result = %q", msgs[2].Content)
	}
	if msgs[4].Content != "archiv error string" {
		t.Fatalf("error string result = %q", msgs[4].Content)
	}
	if msgs[5].MessageType != "tool_use" || msgs[5].ToolName != "execute" {
		t.Fatalf("running tool must surface as tool_use, got type=%s tool=%s", msgs[5].MessageType, msgs[5].ToolName)
	}
	if msgs[6].MessageType != "tool_result" || msgs[6].Content != "" {
		t.Fatalf("running tool_result must be empty, got type=%s content=%q", msgs[6].MessageType, msgs[6].Content)
	}
	if msgs[7].MessageType != "tool_use" || msgs[7].ToolName != "execute" {
		t.Fatalf("stateless tool must surface as tool_use, got type=%s tool=%s", msgs[7].MessageType, msgs[7].ToolName)
	}
	thinking := msgs[8]
	if thinking.MessageType != "thinking" || thinking.Content != "" || string(thinking.ContentBlob) != "archiv thinking body" {
		t.Fatalf("thinking must live only in blob, got type=%s content=%q blob=%q", thinking.MessageType, thinking.Content, string(thinking.ContentBlob))
	}
	// Normalized IDs: raw ses ids become opencode:ses_* at build time; the
	// mapper keeps the raw id and the scanner normalizes afterwards — prove
	// the chain key the storage layer will use.
	if got := models.NormalizeSessionID(models.SourceAgentOpencode, msgs[0].SessionID); got != "opencode:ses_a" {
		t.Fatalf("normalized session id = %q, want opencode:ses_a", got)
	}
	// Parallel tools in session C: strict use/result adjacency, no mixing.
	par := msgs[10:]
	if len(par) != 4 {
		t.Fatalf("parallel block = %d msgs, want 4", len(par))
	}
	if par[0].MessageType != "tool_use" || par[0].Content != "path=a" {
		t.Fatalf("parallel[0] = %+v, want tool_use path=a", par[0])
	}
	if par[1].MessageType != "tool_result" || par[1].Content != "parallel result A" {
		t.Fatalf("parallel[1] = %+v, want tool_result A", par[1])
	}
	if par[2].MessageType != "tool_use" || par[2].Content != "path=b" {
		t.Fatalf("parallel[2] = %+v, want tool_use path=b", par[2])
	}
	if par[3].MessageType != "tool_result" || par[3].Content != "parallel result B" {
		t.Fatalf("parallel[3] = %+v, want tool_result B", par[3])
	}
	for _, m := range par {
		if models.NormalizeSessionID(models.SourceAgentOpencode, m.SessionID) != "opencode:ses_c" {
			t.Fatalf("parallel row in wrong session: %q", m.SessionID)
		}
	}
}

// Full chain for session_part: source DB -> scanner -> temporary SQLite ->
// explicit range read. The end marker beyond 10240 must be in the stored blob
// (indexing) — presentation limits are checked in the daemon package.
func TestArchiv137214SessionPartChainStoresFullBlob(t *testing.T) {
	tmpDir := t.TempDir()
	ocDBPath := filepath.Join(tmpDir, "opencode.db")
	db, err := sql.Open("sqlite", ocDBPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`CREATE TABLE session_v2 (id TEXT PRIMARY KEY, project_id TEXT, workspace_id TEXT, parent_id TEXT, fork_session_id TEXT, fork_boundary TEXT, slug TEXT, directory TEXT, path TEXT, title TEXT, version TEXT, metadata TEXT, agent TEXT, model TEXT, time_created INTEGER, time_updated INTEGER)`,
		`CREATE TABLE session_message (id TEXT PRIMARY KEY, session_id TEXT NOT NULL, type TEXT NOT NULL, seq INTEGER NOT NULL, time_created INTEGER, time_updated INTEGER, data TEXT NOT NULL)`,
		`CREATE TABLE session_part (message_id TEXT NOT NULL, session_id TEXT NOT NULL, ordinal INTEGER NOT NULL, type TEXT NOT NULL, call_id TEXT, time_created INTEGER NOT NULL, time_updated INTEGER NOT NULL, data TEXT NOT NULL, PRIMARY KEY(message_id, ordinal))`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	created := time.Now().Add(-2 * time.Hour).UnixMilli()
	updated := time.Now().Add(-1 * time.Hour).UnixMilli()
	sessID := "ses_archiv137214"
	if _, err := db.Exec(`INSERT INTO session_v2 (id, directory, title, agent, model, time_created, time_updated) VALUES (?, '/home/test/archiv', 'Archiv', 'build', 'm', ?, ?)`, sessID, created, updated); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO session_message (id, session_id, type, seq, time_created, time_updated, data) VALUES ('sm_1', ?, 'user', 1, ?, ?, '{"text":"archiv prompt"}')`, sessID, created+1, created+1); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO session_message (id, session_id, type, seq, time_created, time_updated, data) VALUES ('sm_2', ?, 'assistant', 2, ?, ?, '{"content":[]}')`, sessID, created+2, created+2); err != nil {
		t.Fatal(err)
	}
	full := archivLongOutput()
	// One tool part with state.content split into two entries at the marker
	// (rune boundary; a raw byte cut would split a rune).
	splitAt := strings.Index(full, "MARKbetween5000und10240")
	partA, _ := json.Marshal(map[string]any{"type": "tool", "name": "execute", "state": map[string]any{"status": "completed", "input": map[string]any{"command": "archiv-probe"}, "content": []map[string]any{{"type": "text", "text": full[:splitAt]}, {"type": "text", "text": full[splitAt:]}}}})
	if _, err := db.Exec(`INSERT INTO session_part (message_id, session_id, ordinal, type, call_id, time_created, time_updated, data) VALUES ('sm_2', ?, 0, 'tool', NULL, ?, ?, ?)`, sessID, created+2, created+2, string(partA)); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	store, err := storage.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	scanner := NewOpencodeScanner(ocDBPath, store, nil, nil, nil, nil)
	scanner.lastCheckAt = time.Now().Add(-2 * scanOpencodeInterval)
	scanner.MaybeScan()

	normID := models.NormalizeSessionID(models.SourceAgentOpencode, sessID)
	msgs, err := store.GetMessagesBySession(normID)
	if err != nil {
		t.Fatal(err)
	}
	var tr *models.Message
	for i := range msgs {
		if msgs[i].MessageType == "tool_result" {
			tr = &msgs[i]
		}
	}
	if tr == nil {
		t.Fatalf("tool_result missing after session_part scan: %+v", msgs)
	}
	// Explicit range read first (must not be hidden behind a Fatal on the
	// blob comparison): sequences are DB-sequences in the normalized session.
	ranged, err := store.GetMessagesBySessionRange(normID, tr.Sequence, tr.Sequence)
	if err != nil {
		t.Fatal(err)
	}
	if len(ranged) != 1 || ranged[0].Sequence != tr.Sequence {
		t.Fatalf("range read must return exactly seq %d, got %+v", tr.Sequence, ranged)
	}
	if ranged[0].SessionID != normID {
		t.Fatalf("range row session must be normalized %q, got %q", normID, ranged[0].SessionID)
	}
	// Then the indexing comparison: stored blob vs full source.
	if string(tr.ContentBlob) != full {
		t.Errorf("stored blob must equal full source output (%d bytes), got %d — indexing loss survives into messages.db (range read above still returned seq %d)", len(full), len(tr.ContentBlob), tr.Sequence)
	}
	if !strings.Contains(string(tr.ContentBlob), "MARKbetween5000und10240") {
		t.Errorf("stored blob lost the marker between 5000 and 10240")
	}
}

// v1 chain: legacy session/message/part tables. The end marker beyond 10240
// in state.output must land in the blob; the preview stays at 10240.
func TestArchiv137214V1ChainStoresFullBlob(t *testing.T) {
	tmpDir := t.TempDir()
	ocDBPath := filepath.Join(tmpDir, "opencode.db")
	db, err := sql.Open("sqlite", ocDBPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`CREATE TABLE session (id TEXT PRIMARY KEY, project_id TEXT, parent_id TEXT, slug TEXT, directory TEXT, title TEXT, version TEXT, time_created INTEGER, time_updated INTEGER, workspace_id TEXT, path TEXT, agent TEXT, model TEXT)`,
		`CREATE TABLE message (id TEXT PRIMARY KEY, session_id TEXT, time_created INTEGER, time_updated INTEGER, data TEXT)`,
		`CREATE TABLE part (id TEXT PRIMARY KEY, message_id TEXT, session_id TEXT, time_created INTEGER, time_updated INTEGER, data TEXT)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	created := time.Now().Add(-2 * time.Hour)
	updated := time.Now().Add(-1 * time.Hour)
	sessID := "ses_archivv1"
	full := archivLongOutput()
	must := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	must(`INSERT INTO session (id, project_id, directory, title, version, time_created, time_updated, agent, model) VALUES (?, 'prj', '/home/test/archivv1', 'V1', '1', ?, ?, 'build', 'm')`, sessID, created.UnixMilli(), updated.UnixMilli())
	must(`INSERT INTO message (id, session_id, time_created, time_updated, data) VALUES ('am1', ?, ?, ?, '{"role":"user"}')`, sessID, created.UnixMilli(), created.UnixMilli())
	must(`INSERT INTO message (id, session_id, time_created, time_updated, data) VALUES ('am2', ?, ?, ?, '{"role":"assistant"}')`, sessID, created.Add(time.Second).UnixMilli(), created.Add(time.Second).UnixMilli())
	toolPart, _ := json.Marshal(map[string]any{"type": "tool", "tool": "execute", "callID": "call_archiv", "state": map[string]any{"status": "completed", "input": map[string]any{"command": "archiv-probe"}, "output": full}})
	must(`INSERT INTO part (id, message_id, session_id, time_created, time_updated, data) VALUES ('ap1', 'am1', ?, ?, ?, '{"type":"text","text":"archiv v1 prompt"}')`, sessID, created.UnixMilli(), created.UnixMilli())
	must(`INSERT INTO part (id, message_id, session_id, time_created, time_updated, data) VALUES ('ap2', 'am2', ?, ?, ?, ?)`, sessID, created.Add(time.Second).UnixMilli(), created.Add(time.Second).UnixMilli(), string(toolPart))
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	store, err := storage.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	scanner := NewOpencodeScanner(ocDBPath, store, nil, nil, nil, nil)
	scanner.lastCheckAt = time.Now().Add(-2 * scanOpencodeInterval)
	scanner.MaybeScan()

	normID := models.NormalizeSessionID(models.SourceAgentOpencode, sessID)
	msgs, err := store.GetMessagesBySession(normID)
	if err != nil {
		t.Fatal(err)
	}
	var tr *models.Message
	for i := range msgs {
		if msgs[i].MessageType == "tool_result" {
			tr = &msgs[i]
		}
	}
	if tr == nil {
		t.Fatalf("v1 tool_result missing: %+v", msgs)
	}
	if string(tr.ContentBlob) != full {
		t.Fatalf("v1 stored blob must equal full output (%d bytes), got %d", len(full), len(tr.ContentBlob))
	}
	archivPreviewCheck(t, tr.Content, full, 10240)
}

// v2-inline chain: assistant parts inside session_message.data.content (no
// session_part rows). state.output must land full in the blob; the preview
// holds the 10240 prefix including the between-5000-and-10240 marker.
func TestArchiv137214V2InlineChainStoresFullBlob(t *testing.T) {
	tmpDir := t.TempDir()
	ocDBPath := filepath.Join(tmpDir, "opencode.db")
	db, err := sql.Open("sqlite", ocDBPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`CREATE TABLE session_v2 (id TEXT PRIMARY KEY, project_id TEXT, workspace_id TEXT, parent_id TEXT, fork_session_id TEXT, fork_boundary TEXT, slug TEXT, directory TEXT, path TEXT, title TEXT, version TEXT, metadata TEXT, agent TEXT, model TEXT, time_created INTEGER, time_updated INTEGER)`,
		`CREATE TABLE session_message (id TEXT PRIMARY KEY, session_id TEXT NOT NULL, type TEXT NOT NULL, seq INTEGER NOT NULL, time_created INTEGER, time_updated INTEGER, data TEXT NOT NULL)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	created := time.Now().Add(-2 * time.Hour).UnixMilli()
	updated := time.Now().Add(-1 * time.Hour).UnixMilli()
	sessID := "ses_archivinline"
	full := archivLongOutput()
	must := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	must(`INSERT INTO session_v2 (id, directory, title, agent, model, time_created, time_updated) VALUES (?, '/home/test/archivinline', 'Inline', 'build', 'm', ?, ?)`, sessID, created, updated)
	must(`INSERT INTO session_message (id, session_id, type, seq, time_created, time_updated, data) VALUES ('im_1', ?, 'user', 1, ?, ?, '{"text":"archiv inline prompt"}')`, sessID, created+1, created+1)
	inlineData, _ := json.Marshal(map[string]any{"content": []map[string]any{
		{"type": "text", "text": "inline assistant text"},
		{"type": "tool", "tool": "execute", "state": map[string]any{"status": "completed", "input": map[string]any{"command": "archiv-probe"}, "output": full}},
	}})
	must(`INSERT INTO session_message (id, session_id, type, seq, time_created, time_updated, data) VALUES ('im_2', ?, 'assistant', 2, ?, ?, ?)`, sessID, created+2, created+2, string(inlineData))
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	store, err := storage.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	scanner := NewOpencodeScanner(ocDBPath, store, nil, nil, nil, nil)
	scanner.lastCheckAt = time.Now().Add(-2 * scanOpencodeInterval)
	scanner.MaybeScan()

	normID := models.NormalizeSessionID(models.SourceAgentOpencode, sessID)
	msgs, err := store.GetMessagesBySession(normID)
	if err != nil {
		t.Fatal(err)
	}
	var tr *models.Message
	for i := range msgs {
		if msgs[i].MessageType == "tool_result" {
			tr = &msgs[i]
		}
	}
	if tr == nil {
		t.Fatalf("v2-inline tool_result missing: %+v", msgs)
	}
	// Range read first (visible even if the blob comparison below fails).
	ranged, err := store.GetMessagesBySessionRange(normID, tr.Sequence, tr.Sequence)
	if err != nil {
		t.Fatal(err)
	}
	if len(ranged) != 1 || ranged[0].Sequence != tr.Sequence || ranged[0].SessionID != normID {
		t.Fatalf("v2-inline range read wrong: %+v (want seq %d in %q)", ranged, tr.Sequence, normID)
	}
	if string(tr.ContentBlob) != full {
		t.Errorf("v2-inline stored blob must equal full output (%d bytes), got %d", len(full), len(tr.ContentBlob))
	}
	archivPreviewCheck(t, tr.Content, full, 10240)
	if !strings.Contains(string(tr.ContentBlob), "MARKbetween5000und10240") {
		t.Error("v2-inline blob lost the marker between 5000 and 10240")
	}
}

// Real second scan: two normalized sessions in one v2 DB (session_part for
// one, inline for the other), scanned twice — first scan indexes both, a
// turn appended to the part session with a later time_updated must be picked
// up by the second scan (watermark advance, same scanner instance), and the
// untouched inline session must keep its rows byte-identical. Sequences stay
// DB-sequences per normalized session; no proxy-index equality is assumed.
func TestArchiv137214SecondScanTwoSessions(t *testing.T) {
	tmpDir := t.TempDir()
	ocDBPath := filepath.Join(tmpDir, "opencode.db")
	db, err := sql.Open("sqlite", ocDBPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`CREATE TABLE session_v2 (id TEXT PRIMARY KEY, project_id TEXT, workspace_id TEXT, parent_id TEXT, fork_session_id TEXT, fork_boundary TEXT, slug TEXT, directory TEXT, path TEXT, title TEXT, version TEXT, metadata TEXT, agent TEXT, model TEXT, time_created INTEGER, time_updated INTEGER)`,
		`CREATE TABLE session_message (id TEXT PRIMARY KEY, session_id TEXT NOT NULL, type TEXT NOT NULL, seq INTEGER NOT NULL, time_created INTEGER, time_updated INTEGER, data TEXT NOT NULL)`,
		`CREATE TABLE session_part (message_id TEXT NOT NULL, session_id TEXT NOT NULL, ordinal INTEGER NOT NULL, type TEXT NOT NULL, call_id TEXT, time_created INTEGER NOT NULL, time_updated INTEGER NOT NULL, data TEXT NOT NULL, PRIMARY KEY(message_id, ordinal))`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	created := time.Now().Add(-3 * time.Hour).UnixMilli()
	updA := time.Now().Add(-2 * time.Hour).UnixMilli()
	updB := time.Now().Add(-1 * time.Hour).UnixMilli() // B later: watermark ends on B
	must := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	partID := "ses_archivpart2"
	inlineID := "ses_archivinline2"
	must(`INSERT INTO session_v2 (id, directory, title, agent, model, time_created, time_updated) VALUES (?, '/home/test/archiv2', 'Part2', 'build', 'm', ?, ?)`, partID, created, updA)
	must(`INSERT INTO session_message (id, session_id, type, seq, time_created, time_updated, data) VALUES ('p2m_1', ?, 'user', 1, ?, ?, '{"text":"part2 prompt"}')`, partID, created+1, created+1)
	must(`INSERT INTO session_message (id, session_id, type, seq, time_created, time_updated, data) VALUES ('p2m_2', ?, 'assistant', 2, ?, ?, '{"content":[]}')`, partID, created+2, created+2)
	must(`INSERT INTO session_part (message_id, session_id, ordinal, type, call_id, time_created, time_updated, data) VALUES ('p2m_2', ?, 0, 'text', NULL, ?, ?, '{"type":"text","text":"part2 reply v1"}')`, partID, created+2, created+2)
	must(`INSERT INTO session_v2 (id, directory, title, agent, model, time_created, time_updated) VALUES (?, '/home/test/archiv2', 'Inline2', 'build', 'm', ?, ?)`, inlineID, created, updB)
	must(`INSERT INTO session_message (id, session_id, type, seq, time_created, time_updated, data) VALUES ('i2m_1', ?, 'user', 1, ?, ?, '{"text":"inline2 prompt"}')`, inlineID, created+1, created+1)
	must(`INSERT INTO session_message (id, session_id, type, seq, time_created, time_updated, data) VALUES ('i2m_2', ?, 'assistant', 2, ?, ?, '{"content":[{"type":"text","text":"inline2 reply"}]}')`, inlineID, created+2, created+2)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	store, err := storage.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	scanner := NewOpencodeScanner(ocDBPath, store, nil, nil, nil, nil)
	scanner.lastCheckAt = time.Now().Add(-2 * scanOpencodeInterval)
	if got := scanner.MaybeScan(); got != 2 {
		t.Fatalf("first scan must index 2 sessions, got %d", got)
	}
	normPart := models.NormalizeSessionID(models.SourceAgentOpencode, partID)
	normInline := models.NormalizeSessionID(models.SourceAgentOpencode, inlineID)
	before, err := store.GetMessagesBySession(normInline)
	if err != nil || len(before) == 0 {
		t.Fatalf("inline session missing after first scan: %+v err=%v", before, err)
	}

	// Append a turn to the part session only, with later time_updated.
	db, err = sql.Open("sqlite", ocDBPath)
	if err != nil {
		t.Fatal(err)
	}
	newUpd := time.Now().UnixMilli()
	must2 := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	must2(`UPDATE session_v2 SET time_updated = ? WHERE id = ?`, newUpd, partID)
	must2(`INSERT INTO session_message (id, session_id, type, seq, time_created, time_updated, data) VALUES ('p2m_3', ?, 'assistant', 3, ?, ?, '{"content":[]}')`, partID, newUpd, newUpd)
	must2(`INSERT INTO session_part (message_id, session_id, ordinal, type, call_id, time_created, time_updated, data) VALUES ('p2m_3', ?, 0, 'text', NULL, ?, ?, '{"type":"text","text":"part2 reply v2 second scan"}')`, partID, newUpd, newUpd)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	scanner.lastCheckAt = time.Now().Add(-2 * scanOpencodeInterval)
	if got := scanner.MaybeScan(); got != 1 {
		t.Fatalf("second scan must re-index exactly the grown session, got %d", got)
	}
	partMsgs, err := store.GetMessagesBySession(normPart)
	if err != nil {
		t.Fatal(err)
	}
	foundV2 := false
	for _, m := range partMsgs {
		if m.Content == "part2 reply v2 second scan" {
			foundV2 = true
		}
		if m.SessionID != normPart {
			t.Fatalf("part session row carries foreign session id %q, want %q", m.SessionID, normPart)
		}
	}
	if !foundV2 {
		t.Fatalf("second scan did not pick up the appended turn: %+v", partMsgs)
	}
	// Untouched session keeps identical rows (sequences, contents).
	after, err := store.GetMessagesBySession(normInline)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(before) {
		t.Fatalf("untouched session row count changed: %d -> %d", len(before), len(after))
	}
	for i := range before {
		if after[i].Sequence != before[i].Sequence || after[i].Content != before[i].Content || after[i].SessionID != before[i].SessionID {
			t.Fatalf("untouched session row %d changed across rescan: before=%+v after=%+v", i, before[i], after[i])
		}
	}
	// Sequences are per-session DB sequences: both sessions start at 0 and
	// the part session's grown tail continues 0,1,2 in its own keyspace.
	partSeqs := map[int]bool{}
	for _, m := range partMsgs {
		partSeqs[m.Sequence] = true
	}
	for _, want := range []int{0, 1, 2} {
		if !partSeqs[want] {
			t.Errorf("part session missing DB sequence %d after second scan (seqs=%v)", want, partSeqs)
		}
	}
}

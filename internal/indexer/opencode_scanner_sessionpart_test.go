package indexer

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/carsteneu/yesmem/internal/models"
	"github.com/carsteneu/yesmem/internal/storage"
)

// Newer opencode v2 builds keep assistant parts out of session_message.data
// (content is always []) and store them in session_part. The scanner must read
// those parts in ordinal order, and must keep working on databases where the
// table does not exist or a message still carries inline content.
func TestOpencodeScannerReadsSessionPart(t *testing.T) {
	tmpDir := t.TempDir()
	ocDBPath := filepath.Join(tmpDir, "opencode.db")

	db, err := sql.Open("sqlite", ocDBPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`CREATE TABLE session_v2 (
			id TEXT PRIMARY KEY, project_id TEXT, workspace_id TEXT, parent_id TEXT,
			fork_session_id TEXT, fork_boundary TEXT, slug TEXT, directory TEXT, path TEXT,
			title TEXT, version TEXT, metadata TEXT, agent TEXT, model TEXT,
			time_created INTEGER, time_updated INTEGER
		)`,
		`CREATE TABLE session_message (
			id TEXT PRIMARY KEY, session_id TEXT NOT NULL, type TEXT NOT NULL,
			seq INTEGER NOT NULL, time_created INTEGER, time_updated INTEGER, data TEXT NOT NULL
		)`,
		`CREATE TABLE session_part (
			message_id TEXT NOT NULL, session_id TEXT NOT NULL, ordinal INTEGER NOT NULL,
			type TEXT NOT NULL, call_id TEXT, time_created INTEGER NOT NULL,
			time_updated INTEGER NOT NULL, data TEXT NOT NULL,
			PRIMARY KEY(message_id, ordinal)
		)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}

	sessID := "ses_part001"
	created := time.Now().Add(-2 * time.Hour).UnixMilli()
	updated := time.Now().Add(-1 * time.Hour).UnixMilli()
	if _, err := db.Exec(`INSERT INTO session_v2
		(id, project_id, directory, title, agent, model, time_created, time_updated)
		VALUES (?, 'prj', '/home/test/partproject', 'Part Session', 'build', 'gd-flash', ?, ?)`,
		sessID, created, updated); err != nil {
		t.Fatal(err)
	}

	mustMsg := func(id, typ string, seq int, data string) {
		t.Helper()
		if _, err := db.Exec(`INSERT INTO session_message
			(id, session_id, type, seq, time_created, time_updated, data)
			VALUES (?, ?, ?, ?, ?, ?, ?)`, id, sessID, typ, seq, created+int64(seq), created+int64(seq), data); err != nil {
			t.Fatal(err)
		}
	}
	mustPart := func(msgID string, ordinal int, typ, data string) {
		t.Helper()
		if _, err := db.Exec(`INSERT INTO session_part
			(message_id, session_id, ordinal, type, call_id, time_created, time_updated, data)
			VALUES (?, ?, ?, ?, NULL, ?, ?, ?)`, msgID, sessID, ordinal, typ, created, created, data); err != nil {
			t.Fatal(err)
		}
	}

	// User turn: text stays inline in session_message data.
	mustMsg("sm_1", "user", 1, `{"time":{"created":1},"text":"hello parts"}`)
	// Assistant turn: content is [] inline; parts live in session_part.
	mustMsg("sm_2", "assistant", 2, `{"time":{"created":2},"agent":"build","model":{"id":"gd-flash","providerID":"gateway"},"content":[]}`)
	mustPart("sm_2", 0, "text", `{"type":"text","text":"I can help with parts"}`)
	mustPart("sm_2", 1, "reasoning", `{"type":"reasoning","text":"thinking about parts"}`)
	mustPart("sm_2", 2, "tool", `{"type":"tool","id":"call_a","name":"read","executed":true,"state":{"status":"completed","input":{"path":"a.txt"},"content":[{"type":"text","text":"file body"}]}}`)
	mustPart("sm_2", 3, "tool", `{"type":"tool","id":"call_b","name":"execute","executed":true,"state":{"status":"error","input":{"command":"false"},"error":{"type":"tool.execution","message":"exit code 1"}}}`)
	mustPart("sm_2", 4, "tool", `{"type":"tool","id":"call_c","name":"execute","executed":false,"state":{"status":"running","input":{"command":"sleep 1"}}}`)

	// Second session in the same DB: early-v2 inline content, no session_part
	// rows. The scanner must fall back to payload.Content for it.
	inlineID := "ses_inline001"
	if _, err := db.Exec(`INSERT INTO session_v2
		(id, project_id, directory, title, agent, model, time_created, time_updated)
		VALUES (?, 'prj', '/home/test/partproject', 'Inline Session', 'build', 'gd-flash', ?, ?)`,
		inlineID, updated+1000, updated+1000); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO session_message
		(id, session_id, type, seq, time_created, time_updated, data)
		VALUES ('sm_9', ?, 'user', 1, ?, ?, '{"text":"inline hello"}')`, inlineID, updated+1000, updated+1000); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO session_message
		(id, session_id, type, seq, time_created, time_updated, data)
		VALUES ('sm_10', ?, 'assistant', 2, ?, ?, '{"content":[{"type":"text","text":"inline reply"}]}')`, inlineID, updated+1001, updated+1001); err != nil {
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
	if len(msgs) == 0 {
		t.Fatal("session_part session was not indexed at all")
	}
	var texts, toolNames []string
	hasAssistant := false
	for _, m := range msgs {
		if m.Role == "assistant" {
			hasAssistant = true
		}
		switch m.MessageType {
		case "text":
			texts = append(texts, m.Content)
		case "tool_use":
			toolNames = append(toolNames, m.ToolName)
		}
	}
	if !hasAssistant {
		t.Fatalf("no assistant messages from session_part session, got roles/content: %+v", msgs)
	}
	foundText := false
	for _, tx := range texts {
		if tx == "I can help with parts" {
			foundText = true
		}
	}
	if !foundText {
		t.Fatalf("session_part text part not indexed, texts=%v", texts)
	}
	if len(toolNames) != 3 {
		t.Fatalf("expected 3 tool_use messages from session_part, got %v", toolNames)
	}

	// Inline fallback session in the same mixed database.
	inlineNorm := models.NormalizeSessionID(models.SourceAgentOpencode, inlineID)
	inlineMsgs, err := store.GetMessagesBySession(inlineNorm)
	if err != nil {
		t.Fatal(err)
	}
	foundInline := false
	for _, m := range inlineMsgs {
		if m.Content == "inline reply" {
			foundInline = true
		}
	}
	if !foundInline {
		t.Fatalf("inline-content session in mixed DB was not indexed, msgs=%+v", inlineMsgs)
	}
}

// A v2 database without a session_part table (older opencode builds) must scan
// exactly as before.
func TestOpencodeScannerV2WithoutSessionPartTable(t *testing.T) {
	tmpDir := t.TempDir()
	ocDBPath := filepath.Join(tmpDir, "opencode.db")

	db, err := sql.Open("sqlite", ocDBPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`CREATE TABLE session_v2 (
			id TEXT PRIMARY KEY, project_id TEXT, workspace_id TEXT, parent_id TEXT,
			fork_session_id TEXT, fork_boundary TEXT, slug TEXT, directory TEXT, path TEXT,
			title TEXT, version TEXT, metadata TEXT, agent TEXT, model TEXT,
			time_created INTEGER, time_updated INTEGER
		)`,
		`CREATE TABLE session_message (
			id TEXT PRIMARY KEY, session_id TEXT NOT NULL, type TEXT NOT NULL,
			seq INTEGER NOT NULL, time_created INTEGER, time_updated INTEGER, data TEXT NOT NULL
		)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}

	sessID := "ses_nopart001"
	created := time.Now().Add(-2 * time.Hour).UnixMilli()
	updated := time.Now().Add(-1 * time.Hour).UnixMilli()
	if _, err := db.Exec(`INSERT INTO session_v2
		(id, project_id, directory, title, agent, model, time_created, time_updated)
		VALUES (?, 'prj', '/home/test/nopart', 'No Part Session', 'build', 'gd-flash', ?, ?)`,
		sessID, created, updated); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO session_message
		(id, session_id, type, seq, time_created, time_updated, data)
		VALUES ('sm_1', ?, 'user', 1, ?, ?, '{"text":"hello old v2"}')`, sessID, created+1, created+1); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO session_message
		(id, session_id, type, seq, time_created, time_updated, data)
		VALUES ('sm_2', ?, 'assistant', 2, ?, ?, '{"content":[{"type":"text","text":"old reply"}]}')`, sessID, created+2, created+2); err != nil {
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
	found := false
	for _, m := range msgs {
		if m.Content == "old reply" {
			found = true
		}
	}
	if !found {
		t.Fatalf("v2-without-session_part session was not indexed, msgs=%+v", msgs)
	}
}

// A user turn whose prompt text sits only in the inline payload must survive
// even when the newer storage also wrote a part row for the message (cold
// review: part rows replaced the inline text via continue, losing the prompt).
func TestOpencodeScannerUserRowKeepsInlineTextDespiteParts(t *testing.T) {
	tmpDir := t.TempDir()
	ocDBPath := filepath.Join(tmpDir, "opencode.db")

	db, err := sql.Open("sqlite", ocDBPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`CREATE TABLE session_v2 (
			id TEXT PRIMARY KEY, project_id TEXT, workspace_id TEXT, parent_id TEXT,
			fork_session_id TEXT, fork_boundary TEXT, slug TEXT, directory TEXT, path TEXT,
			title TEXT, version TEXT, metadata TEXT, agent TEXT, model TEXT,
			time_created INTEGER, time_updated INTEGER
		)`,
		`CREATE TABLE session_message (
			id TEXT PRIMARY KEY, session_id TEXT NOT NULL, type TEXT NOT NULL,
			seq INTEGER NOT NULL, time_created INTEGER, time_updated INTEGER, data TEXT NOT NULL
		)`,
		`CREATE TABLE session_part (
			message_id TEXT NOT NULL, session_id TEXT NOT NULL, ordinal INTEGER NOT NULL,
			type TEXT NOT NULL, call_id TEXT, time_created INTEGER NOT NULL,
			time_updated INTEGER NOT NULL, data TEXT NOT NULL,
			PRIMARY KEY(message_id, ordinal)
		)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}

	sessID := "ses_userpart"
	created := time.Now().Add(-2 * time.Hour).UnixMilli()
	updated := time.Now().Add(-1 * time.Hour).UnixMilli()
	if _, err := db.Exec(`INSERT INTO session_v2
		(id, project_id, directory, title, agent, model, time_created, time_updated)
		VALUES (?, 'prj', '/home/test/userpart', 'User Part', 'build', '', ?, ?)`,
		sessID, created, updated); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO session_message
		(id, session_id, type, seq, time_created, time_updated, data)
		VALUES ('sm_u', ?, 'user', 1, ?, ?, '{"text":"please check the file"}')`,
		sessID, created+1, created+1); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO session_part
		(message_id, session_id, ordinal, type, call_id, time_created, time_updated, data)
		VALUES ('sm_u', ?, 0, 'tool-result', NULL, ?, ?, '{"type":"tool-result","id":"call_x","name":"read"}')`,
		sessID, created+1, created+1); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO session_message
		(id, session_id, type, seq, time_created, time_updated, data)
		VALUES ('sm_a', ?, 'assistant', 2, ?, ?, '{"content":[]}')`,
		sessID, created+2, created+2); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO session_part
		(message_id, session_id, ordinal, type, call_id, time_created, time_updated, data)
		VALUES ('sm_a', ?, 0, 'text', NULL, ?, ?, '{"type":"text","text":"assistant reply"}')`,
		sessID, created+2, created+2); err != nil {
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
	foundPrompt, foundReply := false, false
	for _, m := range msgs {
		if m.Content == "please check the file" {
			foundPrompt = true
		}
		if m.Content == "assistant reply" {
			foundReply = true
		}
	}
	if !foundPrompt {
		t.Fatalf("user prompt lost when a part row exists for the user message, msgs=%+v", msgs)
	}
	if !foundReply {
		t.Fatalf("assistant reply from session_part missing, msgs=%+v", msgs)
	}
}

// One corrupt session_part row must not abort the whole session (and with it
// the watermark): the offending part is skipped, the rest is indexed.
func TestOpencodeScannerSkipsCorruptSessionPartRow(t *testing.T) {
	tmpDir := t.TempDir()
	ocDBPath := filepath.Join(tmpDir, "opencode.db")

	db, err := sql.Open("sqlite", ocDBPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`CREATE TABLE session_v2 (
			id TEXT PRIMARY KEY, project_id TEXT, workspace_id TEXT, parent_id TEXT,
			fork_session_id TEXT, fork_boundary TEXT, slug TEXT, directory TEXT, path TEXT,
			title TEXT, version TEXT, metadata TEXT, agent TEXT, model TEXT,
			time_created INTEGER, time_updated INTEGER
		)`,
		`CREATE TABLE session_message (
			id TEXT PRIMARY KEY, session_id TEXT NOT NULL, type TEXT NOT NULL,
			seq INTEGER NOT NULL, time_created INTEGER, time_updated INTEGER, data TEXT NOT NULL
		)`,
		`CREATE TABLE session_part (
			message_id TEXT NOT NULL, session_id TEXT NOT NULL, ordinal INTEGER NOT NULL,
			type TEXT NOT NULL, call_id TEXT, time_created INTEGER NOT NULL,
			time_updated INTEGER NOT NULL, data TEXT NOT NULL,
			PRIMARY KEY(message_id, ordinal)
		)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}

	sessID := "ses_corrupt"
	created := time.Now().Add(-2 * time.Hour).UnixMilli()
	updated := time.Now().Add(-1 * time.Hour).UnixMilli()
	if _, err := db.Exec(`INSERT INTO session_v2
		(id, project_id, directory, title, agent, model, time_created, time_updated)
		VALUES (?, 'prj', '/home/test/corrupt', 'Corrupt Part', 'build', '', ?, ?)`,
		sessID, created, updated); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO session_message
		(id, session_id, type, seq, time_created, time_updated, data)
		VALUES ('sm_1', ?, 'user', 1, ?, ?, '{"text":"hello"}')`,
		sessID, created+1, created+1); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO session_message
		(id, session_id, type, seq, time_created, time_updated, data)
		VALUES ('sm_2', ?, 'assistant', 2, ?, ?, '{"content":[]}')`,
		sessID, created+2, created+2); err != nil {
		t.Fatal(err)
	}
	for _, p := range []struct {
		ord  int
		data string
	}{
		{0, `{"type":"text","text":"before corrupt"}`},
		{1, `not json at all`},
		{2, `{"type":"text","text":"after corrupt"}`},
	} {
		if _, err := db.Exec(`INSERT INTO session_part
			(message_id, session_id, ordinal, type, call_id, time_created, time_updated, data)
			VALUES ('sm_2', ?, ?, 'text', NULL, ?, ?, ?)`,
			sessID, p.ord, created+2, created+2, p.data); err != nil {
			t.Fatal(err)
		}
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
	var contents []string
	for _, m := range msgs {
		contents = append(contents, m.Content)
	}
	if len(contents) != 3 {
		t.Fatalf("expected hello + 2 surviving parts, got contents=%v", contents)
	}
}

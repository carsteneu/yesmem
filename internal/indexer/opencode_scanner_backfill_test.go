package indexer

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carsteneu/yesmem/internal/models"
	"github.com/carsteneu/yesmem/internal/storage"
)

// The backfill rewinds the scan watermark to before the oldest session_part
// session and resets extracted_at only on sessions that were indexed without
// assistant messages. Healthy sessions keep extracted_at (LLM budget), and a
// second run is a no-op.
func TestOpencodeScannerBackfillSessionParts(t *testing.T) {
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

	base := time.Now().Add(-48 * time.Hour).Truncate(time.Millisecond)
	incompleteID := "ses_bf_incomplete"
	completeID := "ses_bf_complete"
	for _, s := range []struct {
		id      string
		updated int64
	}{{incompleteID, base.UnixMilli()}, {completeID, base.Add(time.Hour).UnixMilli()}} {
		if _, err := db.Exec(`INSERT INTO session_v2
			(id, project_id, directory, title, agent, model, time_created, time_updated)
			VALUES (?, 'prj', '/home/test/backfill', ?, 'build', '', ?, ?)`,
			s.id, s.id, s.updated-1000, s.updated); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO session_message
			(id, session_id, type, seq, time_created, time_updated, data)
			VALUES (?, ?, 'user', 1, ?, ?, '{"text":"hello"}')`,
			s.id+"_u1", s.id, s.updated-1000, s.updated-1000); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO session_message
			(id, session_id, type, seq, time_created, time_updated, data)
			VALUES (?, ?, 'assistant', 2, ?, ?, '{"content":[]}')`,
			s.id+"_a1", s.id, s.updated-500, s.updated-500); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO session_part
			(message_id, session_id, ordinal, type, call_id, time_created, time_updated, data)
			VALUES (?, ?, 0, 'text', NULL, ?, ?, '{"type":"text","text":"assistant reply"}')`,
			s.id+"_a1", s.id, s.updated-500, s.updated-500); err != nil {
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

	incompleteNorm := models.NormalizeSessionID(models.SourceAgentOpencode, incompleteID)
	completeNorm := models.NormalizeSessionID(models.SourceAgentOpencode, completeID)

	// Seed both sessions as the broken scan left them: user-only messages for
	// the incomplete one, complete messages for the healthy one. Both carry
	// extracted_at (already processed).
	seed := func(normID string, withAssistant bool) {
		sess := &models.Session{
			ID: normID, Project: "/home/test/backfill", ProjectShort: "/home/test/backfill",
			MessageCount: 1, StartedAt: base, EndedAt: base.Add(time.Hour),
			IndexedAt: time.Now(), SourceAgent: models.SourceAgentOpencode,
		}
		if err := store.UpsertSession(sess); err != nil {
			t.Fatal(err)
		}
		if err := store.MarkSessionExtracted(normID); err != nil {
			t.Fatal(err)
		}
		msgs := []models.Message{{SessionID: normID, SourceAgent: models.SourceAgentOpencode, Role: "user", MessageType: "text", Content: "hello", Sequence: 0}}
		if withAssistant {
			msgs = append(msgs, models.Message{SessionID: normID, SourceAgent: models.SourceAgentOpencode, Role: "assistant", MessageType: "text", Content: "already complete", Sequence: 1})
		}
		if err := store.InsertMessages(msgs); err != nil {
			t.Fatal(err)
		}
	}
	seed(incompleteNorm, false)
	seed(completeNorm, true)

	// Watermark sits past both sessions: without the rewind the scanner would
	// never revisit them.
	if err := store.SetOpencodeScanState(filepath.Clean(ocDBPath), storage.OpencodeScanState{
		LastUpdatedMs: base.Add(2 * time.Hour).UnixMilli(), LastSessionID: completeID,
	}); err != nil {
		t.Fatal(err)
	}

	scanner := NewOpencodeScanner(ocDBPath, store, nil, nil, nil, nil)

	// Rewind: in-memory cursor sits before the oldest session_part session.
	if !scanner.lastScanAt.Before(base) {
		t.Fatalf("watermark not rewound: lastScanAt=%s, want before %s", scanner.lastScanAt, base)
	}
	if scanner.lastSessionID != "" {
		t.Fatalf("watermark session id = %q, want empty after rewind", scanner.lastSessionID)
	}
	state, found, err := store.GetOpencodeScanState(scanner.sourceKey)
	if err != nil || !found {
		t.Fatalf("rewound state not persisted: found=%v err=%v", found, err)
	}
	if state.LastUpdatedMs != base.UnixMilli()-1 || state.LastSessionID != "" {
		t.Fatalf("persisted rewind = %+v, want ms=%d session=%q", state, base.UnixMilli()-1, "")
	}

	// extracted_at: reset on the incomplete session only.
	inc, err := store.GetSession(incompleteNorm)
	if err != nil || inc == nil {
		t.Fatalf("incomplete session missing: %v", err)
	}
	if !inc.ExtractedAt.IsZero() {
		t.Fatalf("incomplete session extracted_at should be reset, got %v", inc.ExtractedAt)
	}
	comp, err := store.GetSession(completeNorm)
	if err != nil || comp == nil {
		t.Fatalf("complete session missing: %v", err)
	}
	if comp.ExtractedAt.IsZero() {
		t.Fatal("healthy session extracted_at must be preserved (LLM budget)")
	}

	// Idempotent: a second scanner construction does not rewind again or touch
	// the healthy session.
	before := scanner.lastScanAt
	scanner2 := NewOpencodeScanner(ocDBPath, store, nil, nil, nil, nil)
	if !scanner2.lastScanAt.Equal(before) {
		t.Fatalf("second run rewound again: %s -> %s", before, scanner2.lastScanAt)
	}

	// And the rewound cursor actually re-indexes the incomplete session with
	// its assistant part.
	scanner.lastCheckAt = time.Now().Add(-2 * scanOpencodeInterval)
	scanner.MaybeScan()
	msgs, err := store.GetMessagesBySession(incompleteNorm)
	if err != nil {
		t.Fatal(err)
	}
	foundAssistant := false
	for _, m := range msgs {
		if m.Role == "assistant" && m.Content == "assistant reply" {
			foundAssistant = true
		}
	}
	if !foundAssistant {
		t.Fatalf("re-scan did not restore the assistant reply, msgs=%+v", msgs)
	}
}

// A missing opencode database must not burn the backfill marker: the rewind
// has to happen once the database shows up.
func TestOpencodeScannerBackfillMissingDBDoesNotBurnMarker(t *testing.T) {
	tmpDir := t.TempDir()
	ocDBPath := filepath.Join(tmpDir, "opencode.db")

	store, err := storage.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	_ = NewOpencodeScanner(ocDBPath, store, nil, nil, nil, nil)

	// Now create the database with a session_part session far in the past and a
	// watermark past it: the next construction must still rewind.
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
	base := time.Now().Add(-24 * time.Hour).Truncate(time.Millisecond)
	if _, err := db.Exec(`INSERT INTO session_v2
		(id, project_id, directory, title, agent, model, time_created, time_updated)
		VALUES ('ses_late', 'prj', '/home/test/late', 'late', 'build', '', ?, ?)`,
		base.UnixMilli()-1000, base.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO session_message
		(id, session_id, type, seq, time_created, time_updated, data)
		VALUES ('sm_late_a', 'ses_late', 'assistant', 1, ?, ?, '{"content":[]}')`,
		base.UnixMilli(), base.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO session_part
		(message_id, session_id, ordinal, type, call_id, time_created, time_updated, data)
		VALUES ('sm_late_a', 'ses_late', 0, 'text', NULL, ?, ?, '{"type":"text","text":"late reply"}')`,
		base.UnixMilli(), base.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	if err := store.SetOpencodeScanState(filepath.Clean(ocDBPath), storage.OpencodeScanState{
		LastUpdatedMs: base.Add(time.Hour).UnixMilli(), LastSessionID: "ses_late",
	}); err != nil {
		t.Fatal(err)
	}

	scanner := NewOpencodeScanner(ocDBPath, store, nil, nil, nil, nil)
	if !scanner.lastScanAt.Before(base) {
		t.Fatalf("missing-DB run burned the marker: lastScanAt=%s, want before %s", scanner.lastScanAt, base)
	}
	if !strings.Contains(ocDBPath, "opencode.db") {
		t.Fatalf("unexpected path %s", ocDBPath)
	}
}

// A mixed database whose legacy table is still the newer one (storage v1)
// must not burn the backfill marker: session_part data exists, and when the
// host later flips to v2 the backfill has to run. It returns without marking.
func TestOpencodeScannerBackfillDefersWhileStorageIsV1(t *testing.T) {
	tmpDir := t.TempDir()
	ocDBPath := filepath.Join(tmpDir, "opencode.db")

	db, err := sql.Open("sqlite", ocDBPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`CREATE TABLE session (
			id TEXT PRIMARY KEY, project_id TEXT, parent_id TEXT,
			slug TEXT, directory TEXT, title TEXT, version TEXT,
			time_created INTEGER, time_updated INTEGER, agent TEXT, model TEXT
		)`,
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

	base := time.Now().Add(-48 * time.Hour).Truncate(time.Millisecond)
	// v1 table newer than v2 → storage decides v1.
	if _, err := db.Exec(`INSERT INTO session
		(id, directory, title, agent, model, time_created, time_updated)
		VALUES ('ses_v1new', '/home/test/v1new', 'v1', '', '', ?, ?)`,
		base.Add(2*time.Hour).UnixMilli(), base.Add(2*time.Hour).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	// v2 session with parts, older than the v1 row.
	if _, err := db.Exec(`INSERT INTO session_v2
		(id, project_id, directory, title, agent, model, time_created, time_updated)
		VALUES ('ses_v2part', 'prj', '/home/test/v1new', 'v2part', 'build', '', ?, ?)`,
		base.UnixMilli(), base.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO session_message
		(id, session_id, type, seq, time_created, time_updated, data)
		VALUES ('sm_v2a', 'ses_v2part', 'assistant', 1, ?, ?, '{"content":[]}')`,
		base.UnixMilli(), base.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO session_part
		(message_id, session_id, ordinal, type, call_id, time_created, time_updated, data)
		VALUES ('sm_v2a', 'ses_v2part', 0, 'text', NULL, ?, ?, '{"type":"text","text":"v2 reply"}')`,
		base.UnixMilli(), base.UnixMilli()); err != nil {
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

	// Watermark already past the v2 session: if the backfill ran it would
	// rewind; while storage is v1 it must defer WITHOUT marking applied.
	if err := store.SetOpencodeScanState(filepath.Clean(ocDBPath), storage.OpencodeScanState{
		LastUpdatedMs: base.Add(time.Hour).UnixMilli(), LastSessionID: "ses_v2part",
	}); err != nil {
		t.Fatal(err)
	}

	scanner := NewOpencodeScanner(ocDBPath, store, nil, nil, nil, nil)
	if scanner.lastScanAt.UnixMilli() != base.Add(time.Hour).UnixMilli() {
		t.Fatalf("v1-storage construction rewound the watermark: %s", scanner.lastScanAt)
	}
	applied, err := store.HasBackfill("opencode-session-part-v1")
	if err != nil {
		t.Fatal(err)
	}
	if applied {
		t.Fatal("backfill marker burned while storage is v1 with session_part rows present")
	}
}

// A session whose stored messages hold tool/thinking rows but no assistant
// text is truncated too: the incomplete check must look at text rows, not any
// assistant-role row (cold review finding 3).
func TestOpencodeScannerBackfillResetsToolOnlySession(t *testing.T) {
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

	base := time.Now().Add(-24 * time.Hour).Truncate(time.Millisecond)
	sessID := "ses_toolonly"
	if _, err := db.Exec(`INSERT INTO session_v2
		(id, project_id, directory, title, agent, model, time_created, time_updated)
		VALUES (?, 'prj', '/home/test/toolonly', 'tool only', 'build', '', ?, ?)`,
		sessID, base.UnixMilli()-1000, base.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO session_message
		(id, session_id, type, seq, time_created, time_updated, data)
		VALUES ('sm_t1', ?, 'assistant', 1, ?, ?, '{"content":[]}')`,
		sessID, base.UnixMilli(), base.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO session_part
		(message_id, session_id, ordinal, type, call_id, time_created, time_updated, data)
		VALUES ('sm_t1', ?, 0, 'tool', 'call_t', ?, ?, '{"type":"tool","name":"read","state":{"status":"completed","input":{"path":"x"},"content":[{"type":"text","text":"body"}]}}')`,
		sessID, base.UnixMilli(), base.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO session_part
		(message_id, session_id, ordinal, type, call_id, time_created, time_updated, data)
		VALUES ('sm_t1', ?, 1, 'text', NULL, ?, ?, '{"type":"text","text":"the reply"}')`,
		sessID, base.UnixMilli(), base.UnixMilli()); err != nil {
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

	normID := models.NormalizeSessionID(models.SourceAgentOpencode, sessID)
	sess := &models.Session{
		ID: normID, Project: "/home/test/toolonly", ProjectShort: "/home/test/toolonly",
		MessageCount: 2, StartedAt: base, EndedAt: base.Add(time.Hour),
		IndexedAt: time.Now(), SourceAgent: models.SourceAgentOpencode,
	}
	if err := store.UpsertSession(sess); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkSessionExtracted(normID); err != nil {
		t.Fatal(err)
	}
	// Stored as the broken scan left it: user text + tool_use only, no
	// assistant text row.
	if err := store.InsertMessages([]models.Message{
		{SessionID: normID, SourceAgent: models.SourceAgentOpencode, Role: "user", MessageType: "text", Content: "hello", Sequence: 0},
		{SessionID: normID, SourceAgent: models.SourceAgentOpencode, Role: "assistant", MessageType: "tool_use", ToolName: "read", Content: "path=x", Sequence: 1},
	}); err != nil {
		t.Fatal(err)
	}

	_ = NewOpencodeScanner(ocDBPath, store, nil, nil, nil, nil)

	got, err := store.GetSession(normID)
	if err != nil || got == nil {
		t.Fatalf("session missing: %v", err)
	}
	if !got.ExtractedAt.IsZero() {
		t.Fatalf("tool-only truncated session must be reset for re-extraction, extracted_at=%v", got.ExtractedAt)
	}
}

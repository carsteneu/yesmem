package storage

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/carsteneu/yesmem/internal/models"
)

// archiv_137214_abruf: storage-side chain. Stored vs findable vs fully
// retrievable must be separated. DB key is (session_id, sequence) UNIQUE —
// never a proxy index.

// archivLongBody mirrors the indexer fixture with a rune genuinely
// straddling each cut (first byte at limit-1, second at limit).
func archivLongBody() string {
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

// archivPreviewText is the UTF-8-safe 10240 preview the mapper stores: a
// strict prefix, at most 10240 bytes (10239 here because a rune straddles).
func archivPreviewText(full string) string {
	n := 10240
	for n > 0 && !utf8.ValidString(full[:n]) {
		n--
	}
	return full[:n]
}

func archivSeed(t *testing.T, s *Store) (string, string, string) {
	t.Helper()
	ts := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	sessA := "opencode:ses_archiv_a"
	sessB := "opencode:ses_archiv_b"
	for _, id := range []string{sessA, sessB} {
		if err := s.UpsertSession(&models.Session{ID: id, Project: "/archiv", StartedAt: ts}); err != nil {
			t.Fatal(err)
		}
	}
	full := archivLongBody()
	msgsA := []models.Message{
		{SessionID: sessA, SourceAgent: "opencode", Role: "user", MessageType: "text", Content: "archiv prompt A needle_archiv", Timestamp: ts, Sequence: 0},
		{SessionID: sessA, SourceAgent: "opencode", Role: "assistant", MessageType: "tool_use", ToolName: "execute", Content: "command=archiv-probe", Timestamp: ts, Sequence: 1},
		// tool_result shape the mapper produces for >10240 output:
		// UTF-8-safe preview in content, full text in blob.
		{SessionID: sessA, SourceAgent: "opencode", Role: "user", MessageType: "tool_result", Content: archivPreviewText(full), ContentBlob: []byte(full), Timestamp: ts, Sequence: 2},
		{SessionID: sessA, SourceAgent: "opencode", Role: "assistant", MessageType: "thinking", ContentBlob: []byte("archiv thinking needle_archiv"), Timestamp: ts, Sequence: 3},
	}
	if err := s.InsertMessages(msgsA); err != nil {
		t.Fatal(err)
	}
	// Session B reuses the same sequences — the key must not collide.
	msgsB := []models.Message{
		{SessionID: sessB, SourceAgent: "opencode", Role: "user", MessageType: "text", Content: "archiv prompt B", Timestamp: ts, Sequence: 0},
		{SessionID: sessB, SourceAgent: "opencode", Role: "assistant", MessageType: "text", Content: "archiv reply B", Timestamp: ts, Sequence: 1},
	}
	if err := s.InsertMessages(msgsB); err != nil {
		t.Fatal(err)
	}
	return sessA, sessB, full
}

func TestArchiv137214StorageRangeUniqueAndBlob(t *testing.T) {
	s := mustOpen(t)
	sessA, sessB, full := archivSeed(t, s)

	// Explicit range read returns exactly the DB-sequence window.
	ranged, err := s.GetMessagesBySessionRange(sessA, 2, 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(ranged) != 2 || ranged[0].Sequence != 2 || ranged[1].Sequence != 3 {
		t.Fatalf("range 2-3 must return seq 2,3, got %+v", ranged)
	}
	if string(ranged[0].ContentBlob) != full {
		t.Fatalf("range read blob must be full (%d bytes), got %d", len(full), len(ranged[0].ContentBlob))
	}
	if len(ranged[0].Content) != 10239 {
		t.Fatalf("UTF-8-safe preview must be 10239 bytes (rune straddles 10240), got %d", len(ranged[0].Content))
	}
	if !utf8.ValidString(ranged[0].Content) || strings.ContainsRune(ranged[0].Content, '\uFFFD') {
		t.Fatal("preview cut split a UTF-8 rune at the 10240 boundary")
	}
	if !strings.HasPrefix(full, ranged[0].Content) {
		t.Fatal("preview is not a strict prefix of the source before the cut")
	}
	if !strings.Contains(ranged[0].Content, "MARKbetween5000und10240") {
		t.Fatal("preview must contain the marker between 5000 and 10240")
	}

	// Same sequences in session B are independent rows.
	bRows, err := s.GetMessagesBySessionRange(sessB, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(bRows) != 2 || bRows[0].Content != "archiv prompt B" {
		t.Fatalf("session B range wrong: %+v", bRows)
	}

	// Duplicate (session_id, sequence) must be rejected by the UNIQUE index.
	dup := []models.Message{{SessionID: sessA, SourceAgent: "opencode", Role: "user", MessageType: "text", Content: "dupe", Sequence: 2}}
	if err := s.InsertMessages(dup); err == nil {
		t.Fatal("duplicate (session_id, sequence) must fail")
	}
	// Failed insert must have left the original row intact.
	after, err := s.GetMessagesBySessionRange(sessA, 2, 2)
	if err != nil || len(after) != 1 || string(after[0].ContentBlob) != full {
		t.Fatalf("original row corrupted by rejected dupe: %+v err=%v", after, err)
	}
}

func TestArchiv137214StorageReindexPreservesFullBlob(t *testing.T) {
	s := mustOpen(t)
	sessA, _, full := archivSeed(t, s)
	// Reindex path used by the scanner (delete+insert) and the transactional
	// replacement must both keep the full blob.
	replacement := []models.Message{
		{SessionID: sessA, SourceAgent: "opencode", Role: "user", MessageType: "tool_result", Content: archivPreviewText(full), ContentBlob: []byte(full), Sequence: 2},
	}
	if err := s.ReplaceMessagesBySession(sessA, replacement); err != nil {
		t.Fatal(err)
	}
	rows, err := s.GetMessagesBySession(sessA)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || string(rows[0].ContentBlob) != full {
		t.Fatalf("after replace, blob must stay full (%d bytes): %+v", len(full), rows)
	}
	// Second cycle via Delete+Insert (the scanner's current path).
	if err := s.DeleteMessagesBySession(sessA); err != nil {
		t.Fatal(err)
	}
	if err := s.InsertMessages(replacement); err != nil {
		t.Fatal(err)
	}
	rows, _ = s.GetMessagesBySession(sessA)
	if len(rows) != 1 || string(rows[0].ContentBlob) != full {
		t.Fatalf("after delete+insert, blob must stay full: %+v", rows)
	}
}

func TestArchiv137214StorageFindabilityVsRetrievability(t *testing.T) {
	s := mustOpen(t)
	sessA, _, full := archivSeed(t, s)

	// FTS indexes the content column copy (preview for tool_result, blob copy
	// for thinking): the end marker past 10240 must NOT be findable — that is
	// an indexing boundary, not a presentation one.
	hits, err := s.SearchMessagesCtx("ENDMARK137214", "", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 0 {
		t.Fatalf("end marker beyond preview must not be FTS-indexed, got %d hits", len(hits))
	}
	// The thinking body copied into FTS must be findable.
	hits, err = s.SearchMessagesCtx("needle_archiv", "", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) == 0 {
		t.Fatal("needle in text/thinking must be findable")
	}
	_ = sessA
	_ = full
}

// GetMessageContents is a batch loader (deep_search second stage per its
// doc comment). A grep over internal/ finds only test callers and its own
// definition — no productive caller is proven, so this is a CHARACTERIZATION
// of the current content-column-only behaviour, not a retrieval claim. Do
// not change it without a proven productive caller (orchestrator directive).
func TestArchiv137214GetMessageContentsCharacterization(t *testing.T) {
	s := mustOpen(t)
	sessA, _, full := archivSeed(t, s)
	rows, err := s.GetMessagesBySession(sessA)
	if err != nil || len(rows) != 4 {
		t.Fatalf("seed rows = %d err=%v", len(rows), err)
	}
	ids := []int64{rows[2].ID, rows[3].ID}
	contents, err := s.GetMessageContents(ids)
	if err != nil {
		t.Fatal(err)
	}
	// Ist (characterized, not demanded): only the content column is returned.
	// InsertMessages copies a blob-only body into content (messages.go:80-84),
	// so thinking loads from content; tool_result loads only the preview.
	if len(contents[rows[2].ID]) != 10239 {
		t.Fatalf("characterization: tool_result load must return the 10239 preview, got %d", len(contents[rows[2].ID]))
	}
	if contents[rows[2].ID] != archivPreviewText(full) {
		t.Fatal("characterization: tool_result load must equal the preview prefix")
	}
	if contents[rows[3].ID] != "archiv thinking needle_archiv" {
		t.Fatalf("characterization: thinking must load via the insert-time content copy, got %q", contents[rows[3].ID])
	}
	t.Logf("OPEN INTERFACE DECISION (not implemented): no proven productive caller for GetMessageContents; whether it gains a blob fallback is an orchestrator decision, not part of A1.")
}

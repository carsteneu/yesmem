package storage

import (
	"strings"
	"testing"
	"time"

	"github.com/carsteneu/yesmem/internal/models"
	"github.com/carsteneu/yesmem/internal/textutil"
)

// legacyLearning inserts a learning and then rewrites it into the shape a row had
// before the annotation existed: unannotated content, a vector already computed.
func legacyLearning(t *testing.T, s *Store, content string) int64 {
	t.Helper()
	id, err := s.InsertLearning(&models.Learning{
		Category:  "gotcha",
		Content:   content,
		CreatedAt: time.Now(),
		Source:    "test",
	})
	if err != nil {
		t.Fatalf("InsertLearning: %v", err)
	}
	if _, err := s.DB().Exec(
		`UPDATE learnings SET content = ?, content_hash = ?, embedding_vector = X'00', embedding_text = 'legacy',
			embedding_status = 'done', embedding_content_hash = 'stale', embedded_at = '2026-01-01T00:00:00Z' WHERE id = ?`,
		content, textutil.ContentHash(content), id,
	); err != nil {
		t.Fatalf("rewrite to legacy shape: %v", err)
	}
	return id
}

func TestBackfillToolParamNamesRewritesActiveLearning(t *testing.T) {
	s := mustOpen(t)
	resetToolParamBackfill(t, s)
	id := legacyLearning(t, s, "opencode-edit verwarf old_string")

	n, err := s.BackfillToolParamNames()
	if err != nil {
		t.Fatalf("BackfillToolParamNames: %v", err)
	}
	if n != 1 {
		t.Fatalf("updated = %d, want 1", n)
	}

	l, err := s.GetLearning(id)
	if err != nil {
		t.Fatalf("GetLearning: %v", err)
	}
	if !strings.Contains(l.Content, annotatedOldString) {
		t.Errorf("content = %q, want it to contain %q", l.Content, annotatedOldString)
	}
}

// The backfill runs on every Open, so a second pass over migrated data has to be
// a no-op — no second pair of names, no second update.
func TestBackfillToolParamNamesIsIdempotent(t *testing.T) {
	s := mustOpen(t)
	resetToolParamBackfill(t, s)
	id := legacyLearning(t, s, "opencode-edit verwarf old_string")

	if _, err := s.BackfillToolParamNames(); err != nil {
		t.Fatalf("first BackfillToolParamNames: %v", err)
	}
	l, err := s.GetLearning(id)
	if err != nil {
		t.Fatalf("GetLearning after first run: %v", err)
	}

	n, err := s.BackfillToolParamNames()
	if err != nil {
		t.Fatalf("second BackfillToolParamNames: %v", err)
	}
	if n != 0 {
		t.Errorf("second run updated = %d, want 0", n)
	}
	again, err := s.GetLearning(id)
	if err != nil {
		t.Fatalf("GetLearning after second run: %v", err)
	}
	if again.Content != l.Content {
		t.Errorf("content changed on second run:\nfirst:  %q\nsecond: %q", l.Content, again.Content)
	}
}

// A rewritten learning no longer matches its vector, and the embedding worker
// selects on "embedding_vector IS NULL" — that column decides the re-embed.
func TestBackfillToolParamNamesResetsEmbeddingState(t *testing.T) {
	s := mustOpen(t)
	resetToolParamBackfill(t, s)
	id := legacyLearning(t, s, "old_string fehlte")

	if _, err := s.BackfillToolParamNames(); err != nil {
		t.Fatalf("BackfillToolParamNames: %v", err)
	}

	var status, embeddingText, embeddingHash string
	var vector, embeddedAt, storedHash, content any
	if err := s.DB().QueryRow(`SELECT embedding_status, embedding_text, embedding_content_hash, embedding_vector, embedded_at, content_hash, content FROM learnings WHERE id = ?`, id).
		Scan(&status, &embeddingText, &embeddingHash, &vector, &embeddedAt, &storedHash, &content); err != nil {
		t.Fatalf("query embedding state: %v", err)
	}
	if vector != nil {
		t.Errorf("embedding_vector = %v, want NULL (that is what the embed worker selects)", vector)
	}
	if status != "pending" {
		t.Errorf("embedding_status = %q, want pending", status)
	}
	if embeddedAt != nil {
		t.Errorf("embedded_at = %v, want NULL", embeddedAt)
	}
	if embeddingText != "" {
		t.Errorf("embedding_text = %q, want empty", embeddingText)
	}
	if embeddingHash != "" {
		t.Errorf("embedding_content_hash = %q, want empty (unknown until the re-embed)", embeddingHash)
	}
	contentStr, _ := content.(string)
	if want := textutil.ContentHash(contentStr); storedHash != want {
		t.Errorf("content_hash = %v, want %q for content %q", storedHash, want, contentStr)
	}
}

// Superseded rows are history: they reach no model, so the migration leaves them
// alone instead of paying a re-embed for them.
func TestBackfillToolParamNamesLeavesSupersededRows(t *testing.T) {
	s := mustOpen(t)
	resetToolParamBackfill(t, s)
	oldID := legacyLearning(t, s, "alter Stand: old_string fehlte")

	newID, err := s.InsertLearning(&models.Learning{
		Category:  "gotcha",
		Content:   "neuer Stand ohne Parameternamen",
		CreatedAt: time.Now(),
		Source:    "test",
	})
	if err != nil {
		t.Fatalf("InsertLearning replacement: %v", err)
	}
	if err := s.SupersedeLearning(oldID, newID, "replaced"); err != nil {
		t.Fatalf("SupersedeLearning: %v", err)
	}

	n, err := s.BackfillToolParamNames()
	if err != nil {
		t.Fatalf("BackfillToolParamNames: %v", err)
	}
	if n != 0 {
		t.Errorf("updated = %d, want 0 (superseded row must stay untouched)", n)
	}

	var content string
	if err := s.DB().QueryRow(`SELECT content FROM learnings WHERE id = ?`, oldID).Scan(&content); err != nil {
		t.Fatalf("query superseded content: %v", err)
	}
	if content != "alter Stand: old_string fehlte" {
		t.Errorf("superseded content = %q, want it unchanged", content)
	}
}

// BM25 reads the FTS row, so the migrated text has to be indexed too.
func TestBackfillToolParamNamesUpdatesFTS(t *testing.T) {
	s := mustOpen(t)
	resetToolParamBackfill(t, s)
	id := legacyLearning(t, s, "old_string fehlte")

	if _, err := s.BackfillToolParamNames(); err != nil {
		t.Fatalf("BackfillToolParamNames: %v", err)
	}

	var text string
	if err := s.DB().QueryRow(`SELECT content FROM learnings_fts WHERE rowid = ?`, id).Scan(&text); err != nil {
		t.Fatalf("query learnings_fts: %v", err)
	}
	if !strings.Contains(text, annotatedOldString) {
		t.Errorf("fts content = %q, want it to contain %q", text, annotatedOldString)
	}
}

// A candidate is read outside the transaction (a 0.25s window on the live DB), so
// another process can rewrite the row before the update lands. The update is
// guarded on the hash that was read: a row that moved on is left alone instead of
// being overwritten with the annotation of the stale text.
func TestRewriteToolParamCandidatesSkipsRowsChangedSinceTheRead(t *testing.T) {
	s := mustOpen(t)
	resetToolParamBackfill(t, s)
	id := legacyLearning(t, s, "alter Stand: old_string fehlte")

	candidates, err := s.toolParamCandidates()
	if err != nil {
		t.Fatalf("toolParamCandidates: %v", err)
	}
	if len(candidates) != 1 {
		t.Fatalf("candidates = %d, want 1", len(candidates))
	}

	const concurrent = "evolution hat die Zeile inzwischen umgeschrieben"
	if _, err := s.DB().Exec(`UPDATE learnings SET content = ?, content_hash = ? WHERE id = ?`,
		concurrent, textutil.ContentHash(concurrent), id); err != nil {
		t.Fatalf("simulate concurrent write: %v", err)
	}

	n, err := s.rewriteToolParamCandidates(candidates)
	if err != nil {
		t.Fatalf("rewriteToolParamCandidates: %v", err)
	}
	if n != 0 {
		t.Errorf("updated = %d, want 0 (a row that changed since the read must be skipped)", n)
	}

	var content string
	if err := s.DB().QueryRow(`SELECT content FROM learnings WHERE id = ?`, id).Scan(&content); err != nil {
		t.Fatalf("query content: %v", err)
	}
	if content != concurrent {
		t.Errorf("content = %q, want the concurrent write %q", content, concurrent)
	}
}

// createSchema fills learnings_fts with content plus trigger_rule. A reinsert that
// carries only the content silently drops that searchable text.
// resetToolParamBackfill clears the applied marker, so a test can exercise the
// migration body: Open has already marked it on a fresh store.
func resetToolParamBackfill(t *testing.T, s *Store) {
	t.Helper()
	if _, err := s.DB().Exec(`DELETE FROM schema_backfills WHERE name = ?`, toolParamBackfillName); err != nil {
		t.Fatalf("reset backfill marker: %v", err)
	}
}

func TestBackfillToolParamNamesKeepsTriggerRuleInFTS(t *testing.T) {
	s := mustOpen(t)
	resetToolParamBackfill(t, s)
	id := legacyLearning(t, s, "old_string fehlte")

	// The row carries a trigger rule, and the index holds it the way createSchema
	// fills it: content plus trigger_rule.
	if _, err := s.DB().Exec(`UPDATE learnings SET trigger_rule = 'validationgate' WHERE id = ?`, id); err != nil {
		t.Fatalf("set trigger_rule: %v", err)
	}
	if _, err := s.DB().Exec(
		`UPDATE learnings_fts SET content = (SELECT content || ' ' || trigger_rule FROM learnings WHERE id = ?) WHERE rowid = ?`,
		id, id,
	); err != nil {
		t.Fatalf("seed fts with trigger_rule text: %v", err)
	}

	if _, err := s.BackfillToolParamNames(); err != nil {
		t.Fatalf("BackfillToolParamNames: %v", err)
	}

	var hits int
	if err := s.DB().QueryRow(`SELECT COUNT(*) FROM learnings_fts WHERE learnings_fts MATCH 'validationgate' AND rowid = ?`, id).Scan(&hits); err != nil {
		t.Fatalf("match fts: %v", err)
	}
	if hits != 1 {
		t.Errorf("trigger_rule text is no longer searchable (hits = %d, want 1)", hits)
	}
}

// Open runs on the PreToolUse hook path, so the rewrite must not rescan the table
// on every call. The marker is what leaves a later legacy row unmigrated — rows
// written from now on are annotated at insert.
func TestBackfillToolParamNamesRunsOncePerDatabase(t *testing.T) {
	s := mustOpen(t)
	resetToolParamBackfill(t, s)
	if _, err := s.BackfillToolParamNames(); err != nil {
		t.Fatalf("first BackfillToolParamNames: %v", err)
	}

	id := legacyLearning(t, s, "nach dem Lauf eingefuegt: old_string fehlte")

	n, err := s.BackfillToolParamNames()
	if err != nil {
		t.Fatalf("second BackfillToolParamNames: %v", err)
	}
	if n != 0 {
		t.Errorf("updated = %d, want 0 once the marker is set", n)
	}

	var content string
	if err := s.DB().QueryRow(`SELECT content FROM learnings WHERE id = ?`, id).Scan(&content); err != nil {
		t.Fatalf("query content: %v", err)
	}
	if strings.Contains(content, "Claude Code") {
		t.Errorf("content = %q, want the second run to skip the scan entirely", content)
	}
}

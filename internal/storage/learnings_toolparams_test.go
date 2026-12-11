package storage

import (
	"strings"
	"testing"
	"time"

	"github.com/carsteneu/yesmem/internal/models"
	"github.com/carsteneu/yesmem/internal/textutil"
)

const annotatedOldString = "old_string (Claude Code) / oldString (opencode)"

// Evolution and dedup rewrite an existing learning through UpdateLearningContent.
// Without the annotation there, a later evolve run would overwrite the spellings
// that the insert path just added.
func TestUpdateLearningContentAnnotatesClaudeCodeParamNames(t *testing.T) {
	s := mustOpen(t)

	id, err := s.InsertLearning(&models.Learning{
		Category:  "gotcha",
		Content:   "erster Stand",
		CreatedAt: time.Now(),
		Source:    "test",
	})
	if err != nil {
		t.Fatalf("InsertLearning: %v", err)
	}

	if err := s.UpdateLearningContent(id, "evolve: edit scheiterte an old_string"); err != nil {
		t.Fatalf("UpdateLearningContent: %v", err)
	}

	l, err := s.GetLearning(id)
	if err != nil {
		t.Fatalf("GetLearning: %v", err)
	}
	if !strings.Contains(l.Content, annotatedOldString) {
		t.Errorf("content = %q, want it to contain %q", l.Content, annotatedOldString)
	}
	var storedHash string
	if err := s.DB().QueryRow(`SELECT content_hash FROM learnings WHERE id = ?`, id).Scan(&storedHash); err != nil {
		t.Fatalf("query content_hash: %v", err)
	}
	if want := textutil.ContentHash(l.Content); storedHash != want {
		t.Errorf("content_hash = %q, want %q for content %q", storedHash, want, l.Content)
	}
}

// The cap-proposal flow rewrites a learning's content when a proposal is
// accepted or rejected. It is a third content writer and must annotate too,
// including the hash it stores.
func TestUpdateLearningCategoryAndContentAnnotatesClaudeCodeParamNames(t *testing.T) {
	s := mustOpen(t)

	id, err := s.InsertLearning(&models.Learning{
		Category:  "cap_proposed",
		Content:   "proposal body",
		CreatedAt: time.Now(),
		Source:    "test",
	})
	if err != nil {
		t.Fatalf("InsertLearning: %v", err)
	}

	const decision = "rejected: der Schritt nutzt old_string statt oldString"
	if err := s.UpdateLearningCategoryAndContent(id, "cap_proposed_rejected", decision); err != nil {
		t.Fatalf("UpdateLearningCategoryAndContent: %v", err)
	}

	var content, storedHash string
	if err := s.DB().QueryRow(`SELECT content, content_hash FROM learnings WHERE id = ?`, id).Scan(&content, &storedHash); err != nil {
		t.Fatalf("query content: %v", err)
	}
	if !strings.Contains(content, annotatedOldString) {
		t.Errorf("content = %q, want it to contain %q", content, annotatedOldString)
	}
	if want := textutil.ContentHash(content); storedHash != want {
		t.Errorf("content_hash = %q, want %q for content %q", storedHash, want, content)
	}
}

// remember() and import preset the hash before the insert. If the annotation
// changed the content, that hash describes text the row no longer holds, and
// exact dedup compares hashes across write paths.
func TestInsertLearningRecomputesPresetHashAfterAnnotation(t *testing.T) {
	s := mustOpen(t)

	const raw = "old_string fehlte beim edit"
	id, err := s.InsertLearning(&models.Learning{
		Category:    "gotcha",
		Content:     raw,
		ContentHash: textutil.ContentHash(raw),
		CreatedAt:   time.Now(),
		Source:      "test",
	})
	if err != nil {
		t.Fatalf("InsertLearning: %v", err)
	}

	var content, storedHash string
	if err := s.DB().QueryRow(`SELECT content, content_hash FROM learnings WHERE id = ?`, id).Scan(&content, &storedHash); err != nil {
		t.Fatalf("query content_hash: %v", err)
	}
	if !strings.Contains(content, annotatedOldString) {
		t.Fatalf("content = %q, want the annotated form", content)
	}
	if storedHash == textutil.ContentHash(raw) {
		t.Errorf("content_hash still describes the raw text, want a hash over %q", content)
	}
	if want := textutil.ContentHash(content); storedHash != want {
		t.Errorf("content_hash = %q, want %q", storedHash, want)
	}
}

// A learning that already carries its hash is left alone when nothing is
// annotated — import fidelity depends on it.
func TestInsertLearningKeepsPresetHashWhenNothingChanges(t *testing.T) {
	s := mustOpen(t)

	const raw = "kein Parameterwerkzeug im Text"
	preset := textutil.ContentHash(raw)
	id, err := s.InsertLearning(&models.Learning{
		Category:    "gotcha",
		Content:     raw,
		ContentHash: preset,
		CreatedAt:   time.Now(),
		Source:      "test",
	})
	if err != nil {
		t.Fatalf("InsertLearning: %v", err)
	}

	var storedHash string
	if err := s.DB().QueryRow(`SELECT content_hash FROM learnings WHERE id = ?`, id).Scan(&storedHash); err != nil {
		t.Fatalf("query content_hash: %v", err)
	}
	if storedHash != preset {
		t.Errorf("content_hash = %q, want the preset %q", storedHash, preset)
	}
}

// Evolution rewrites content through UpdateLearningContent. A vector that still
// describes the old text would keep the row in vector search with stale meaning.
func TestUpdateLearningContentDropsTheStaleVector(t *testing.T) {
	s := mustOpen(t)

	id, err := s.InsertLearning(&models.Learning{
		Category:  "gotcha",
		Content:   "erster Stand",
		CreatedAt: time.Now(),
		Source:    "test",
	})
	if err != nil {
		t.Fatalf("InsertLearning: %v", err)
	}
	if _, err := s.DB().Exec(`UPDATE learnings SET embedding_vector = X'00' WHERE id = ?`, id); err != nil {
		t.Fatalf("seed embedding vector: %v", err)
	}

	if err := s.UpdateLearningContent(id, "evolve: neuer Stand"); err != nil {
		t.Fatalf("UpdateLearningContent: %v", err)
	}

	var vector any
	if err := s.DB().QueryRow(`SELECT embedding_vector FROM learnings WHERE id = ?`, id).Scan(&vector); err != nil {
		t.Fatalf("query embedding_vector: %v", err)
	}
	if vector != nil {
		t.Errorf("embedding_vector = %v, want NULL so the embed worker picks the row up", vector)
	}
}

// The remember path (InsertLearning) and the extraction path (InsertLearningBatch)
// both land in the same content column; a learning stored through either of them
// must name the opencode parameter as well.
func TestInsertLearningAnnotatesClaudeCodeParamNames(t *testing.T) {
	s := mustOpen(t)

	id, err := s.InsertLearning(&models.Learning{
		Category:  "gotcha",
		Content:   "opencode-edit verwarf old_string: Missing key",
		CreatedAt: time.Now(),
		Source:    "test",
	})
	if err != nil {
		t.Fatalf("InsertLearning: %v", err)
	}

	l, err := s.GetLearning(id)
	if err != nil {
		t.Fatalf("GetLearning: %v", err)
	}
	if !strings.Contains(l.Content, annotatedOldString) {
		t.Errorf("content = %q, want it to contain %q", l.Content, annotatedOldString)
	}
}

func TestInsertLearningBatchAnnotatesClaudeCodeParamNames(t *testing.T) {
	s := mustOpen(t)

	learnings := []*models.Learning{
		{Category: "gotcha", Content: "edit braucht new_string, nicht new_string aus Claude Code", CreatedAt: time.Now(), Source: "test"},
		{Category: "decision", Content: "file_path heisst in opencode anders", CreatedAt: time.Now(), Source: "test"},
	}
	ids, err := s.InsertLearningBatch(learnings)
	if err != nil {
		t.Fatalf("InsertLearningBatch: %v", err)
	}

	wantSubstrings := []string{
		"new_string (Claude Code) / newString (opencode)",
		"file_path (Claude Code) / path (opencode)",
	}
	for i, id := range ids {
		l, err := s.GetLearning(id)
		if err != nil {
			t.Fatalf("GetLearning(%d): %v", id, err)
		}
		if !strings.Contains(l.Content, wantSubstrings[i]) {
			t.Errorf("content = %q, want it to contain %q", l.Content, wantSubstrings[i])
		}
	}
}

// The hash has to describe what is stored. A hash over the pre-rewrite text
// would break exact dedup against the same learning on its next save.
func TestInsertLearningHashesAnnotatedContent(t *testing.T) {
	s := mustOpen(t)

	id, err := s.InsertLearning(&models.Learning{
		Category:  "gotcha",
		Content:   "old_string fehlte",
		CreatedAt: time.Now(),
		Source:    "test",
	})
	if err != nil {
		t.Fatalf("InsertLearning: %v", err)
	}

	var content, storedHash string
	if err := s.DB().QueryRow(`SELECT content, content_hash FROM learnings WHERE id = ?`, id).Scan(&content, &storedHash); err != nil {
		t.Fatalf("query content_hash: %v", err)
	}
	if want := textutil.ContentHash(content); storedHash != want {
		t.Errorf("content_hash = %q, want %q for content %q", storedHash, want, content)
	}
}

// Search reads the FTS row, so the alias has to be there too — that is the text
// a model sees in a hybrid_search hit.
func TestInsertLearningPutsAnnotatedContentIntoFTS(t *testing.T) {
	s := mustOpen(t)

	id, err := s.InsertLearning(&models.Learning{
		Category:  "gotcha",
		Content:   "old_string fehlte",
		CreatedAt: time.Now(),
		Source:    "test",
	})
	if err != nil {
		t.Fatalf("InsertLearning: %v", err)
	}

	var text string
	if err := s.DB().QueryRow(`SELECT content FROM learnings_fts WHERE rowid = ?`, id).Scan(&text); err != nil {
		t.Fatalf("query learnings_fts: %v", err)
	}
	if !strings.Contains(text, annotatedOldString) {
		t.Errorf("fts content = %q, want it to contain %q", text, annotatedOldString)
	}
}

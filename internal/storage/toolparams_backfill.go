package storage

import (
	"fmt"
	"log"
	"time"

	"github.com/carsteneu/yesmem/internal/textutil"
)

// toolParamBackfillName records that the rewrite ran. Without the marker the
// candidate scan would repeat at every Open, and Open sits on the PreToolUse
// hook path, where a second per tool call is not affordable.
const toolParamBackfillName = "tool-param-names-v1"

// toolParamCandidates selects the active learnings that can mention a Claude Code
// tool parameter. Underscore is a LIKE wildcard, so the pattern over-selects;
// AnnotateToolParamNames decides per row whether anything actually changes.
const toolParamCandidates = `SELECT id, content, content_hash, COALESCE(trigger_rule, '')
	FROM learnings
	WHERE superseded_by IS NULL
	AND (content LIKE '%old_string%' OR content LIKE '%new_string%'
		OR content LIKE '%replace_all%' OR content LIKE '%file_path%')`

type toolParamCandidate struct {
	id          int64
	content     string
	contentHash string
	triggerRule string
}

func (s *Store) toolParamCandidates() ([]toolParamCandidate, error) {
	rows, err := s.db.Query(toolParamCandidates)
	if err != nil {
		return nil, fmt.Errorf("select tool param candidates: %w", err)
	}
	defer rows.Close()

	var candidates []toolParamCandidate
	for rows.Next() {
		var c toolParamCandidate
		if err := rows.Scan(&c.id, &c.content, &c.contentHash, &c.triggerRule); err != nil {
			return nil, fmt.Errorf("scan tool param candidate: %w", err)
		}
		candidates = append(candidates, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read tool param candidates: %w", err)
	}
	return candidates, nil
}

func (s *Store) backfillApplied(name string) (bool, error) {
	var found int
	err := s.readerDB().QueryRow(`SELECT COUNT(*) FROM schema_backfills WHERE name = ?`, name).Scan(&found)
	if err != nil {
		return false, fmt.Errorf("check backfill marker %s: %w", name, err)
	}
	return found > 0, nil
}

func (s *Store) markBackfillApplied(name string) error {
	_, err := s.db.Exec(`INSERT OR IGNORE INTO schema_backfills (name, applied_at) VALUES (?, ?)`,
		name, fmtTime(time.Now()))
	if err != nil {
		return fmt.Errorf("mark backfill %s: %w", name, err)
	}
	return nil
}

// rewriteToolParamCandidates applies the annotation to the candidates handed in.
// The update is guarded on the hash that was read: candidates are collected
// outside the transaction, and another process can rewrite or supersede a row in
// between. A row that moved on is skipped rather than overwritten with the
// annotation of stale text — the competing writer annotates its own content.
func (s *Store) rewriteToolParamCandidates(candidates []toolParamCandidate) (int64, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, fmt.Errorf("begin tool param backfill: %w", err)
	}
	defer tx.Rollback()

	update, err := tx.Prepare(`UPDATE learnings
		SET content = ?, content_hash = ?, embedding_text = '', embedding_status = 'pending',
			embedding_content_hash = '', embedded_at = NULL, embedding_vector = NULL
		WHERE id = ? AND superseded_by IS NULL AND content_hash = ?`)
	if err != nil {
		return 0, fmt.Errorf("prepare tool param update: %w", err)
	}
	defer update.Close()
	deleteFTS, err := tx.Prepare(`DELETE FROM learnings_fts WHERE rowid = ?`)
	if err != nil {
		return 0, fmt.Errorf("prepare tool param fts delete: %w", err)
	}
	defer deleteFTS.Close()
	insertFTS, err := tx.Prepare(`INSERT INTO learnings_fts(rowid, content) VALUES (?, ?)`)
	if err != nil {
		return 0, fmt.Errorf("prepare tool param fts insert: %w", err)
	}
	defer insertFTS.Close()

	var updated int64
	for _, c := range candidates {
		annotated := textutil.AnnotateToolParamNames(c.content)
		if annotated == c.content {
			continue
		}
		res, err := update.Exec(annotated, textutil.ContentHash(annotated), c.id, c.contentHash)
		if err != nil {
			return updated, fmt.Errorf("update learning %d: %w", c.id, err)
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return updated, fmt.Errorf("rows affected for learning %d: %w", c.id, err)
		}
		if affected == 0 {
			// The row moved on or was superseded since the read; leave it be.
			continue
		}
		// learnings_fts carries content plus trigger_rule (see the fill in
		// createSchema); a reinsert with the content alone would drop that text.
		if _, err := deleteFTS.Exec(c.id); err != nil {
			return updated, fmt.Errorf("delete fts row %d: %w", c.id, err)
		}
		if _, err := insertFTS.Exec(c.id, annotated+" "+c.triggerRule); err != nil {
			return updated, fmt.Errorf("insert fts row %d: %w", c.id, err)
		}
		updated++
	}

	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit tool param backfill: %w", err)
	}
	return updated, nil
}

// BackfillToolParamNames rewrites stored learnings into the annotated form, so
// rows written before the annotation existed name the opencode spelling too. It
// runs once per database and superseded rows are left alone: they reach no model
// and would only cost a re-embed.
//
// A rewritten row loses its vector on purpose: the embed worker selects rows with
// `embedding_vector IS NULL`, so that column is what schedules the new embedding.
// embedding_content_hash is cleared rather than set, because the honest hash is
// one over the text the embedder will build, and that text is only known then.
func (s *Store) BackfillToolParamNames() (int64, error) {
	applied, err := s.backfillApplied(toolParamBackfillName)
	if err != nil {
		return 0, err
	}
	if applied {
		return 0, nil
	}
	candidates, err := s.toolParamCandidates()
	if err != nil {
		return 0, err
	}
	updated, err := s.rewriteToolParamCandidates(candidates)
	if err != nil {
		return updated, err
	}
	if err := s.markBackfillApplied(toolParamBackfillName); err != nil {
		return updated, err
	}
	return updated, nil
}

// backfillToolParamNames runs the rewrite at Open and reports what it changed.
func (s *Store) backfillToolParamNames() {
	n, err := s.BackfillToolParamNames()
	if err != nil {
		// A silent failure here would look exactly like "nothing to do" and
		// retry on every Open without ever leaving a trace.
		log.Printf("warn: tool parameter name backfill not applied: %v", err)
		return
	}
	if n > 0 {
		log.Printf("Backfilled tool parameter names for %d learnings", n)
	}
}

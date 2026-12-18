package storage

import (
	"fmt"
	"strings"
	"time"

	"github.com/carsteneu/yesmem/internal/models"
)

// GetSessionFlavorsForSession returns the phase prose of a single session in
// chronological order. Unlike GetSessionFlavorsSince (which groups by
// session_id for a multi-session overview), this shows the session's own
// evolution: consecutive identical flavors collapse into one run, but a
// flavor that returns after a different one (A-B-A) appears again. Equal
// created_at values keep insertion order via id, so the result is
// reproducible.
//
// The session id is matched in the forms the store actually carries: the
// proxy queries with the "opencode:<ses>" thread id, while learnings
// extracted from the indexer carry the bare ses_ id. A bare ses_ lookup
// therefore also matches rows stored under the opencode: prefix (and the
// reverse), mirroring stripAgentPrefix's tolerance. Stored ids are echoed
// back unchanged.
func (s *Store) GetSessionFlavorsForSession(sessionID string) ([]map[string]any, error) {
	ids := sessionIDForms(sessionID)
	placeholders := make([]string, len(ids))
	args := make([]any, 0, len(ids)+1)
	// Placeholder order in the query below: the expiry bound first, then the
	// session ids. RecallableLearningSQL carries no placeholder of its own.
	args = append(args, fmtTime(time.Now()))
	for i, id := range ids {
		placeholders[i] = "?"
		args = append(args, id)
	}
	query := fmt.Sprintf(`SELECT session_flavor, created_at, session_id
		FROM learnings
		WHERE `+models.RecallableLearningSQL+`
		AND (expires_at IS NULL OR julianday(expires_at) > julianday(?))
		AND session_id IN (%s)
		AND length(session_flavor) > 0
		ORDER BY created_at ASC, id ASC`, strings.Join(placeholders, ","))

	rows, err := s.readerDB().Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("get session flavors for session: %w", err)
	}
	defer rows.Close()

	var results []map[string]any
	previous := ""
	for rows.Next() {
		var flavor, createdAt, storedSessionID string
		if err := rows.Scan(&flavor, &createdAt, &storedSessionID); err != nil {
			continue
		}
		if len(results) > 0 && flavor == previous {
			continue
		}
		previous = flavor
		results = append(results, map[string]any{
			"session_flavor": flavor,
			"created_at":     createdAt,
			"session_id":     storedSessionID,
		})
	}
	return results, nil
}

// sessionIDForms lists the stored-id spellings that can name one session:
// the id as given, plus its bare form when a backend prefix is present and
// its opencode: form when a bare ses_ id is given. A widened form is added
// only when it is a complete ses_ id (bare != "" and len >= sesIDLength) —
// a truncated or foreign id must not silently widen the lookup to rows it
// does not name. "opencode:" alone therefore stays a single-form lookup.
func sessionIDForms(sessionID string) []string {
	forms := []string{sessionID}
	if bare := stripAgentPrefix(sessionID); bare != sessionID &&
		strings.HasPrefix(bare, "ses_") && len(bare) >= sesIDLength {
		return append(forms, bare)
	}
	if strings.HasPrefix(sessionID, "ses_") && len(sessionID) >= sesIDLength {
		forms = append(forms, "opencode:"+sessionID)
	}
	return forms
}

// UpdateSessionFlavorOnlyEmpty sets session_flavor only on learnings that don't already have one.
// This preserves earlier phase flavors when extraction runs multiple times on long sessions.
// Also stores the learnings_count on the session for flavor grounding checks.
func (s *Store) UpdateSessionFlavorOnlyEmpty(sessionID, flavor string, learningsCount int64) (int64, error) {
	result, err := s.db.Exec(`UPDATE learnings SET session_flavor = ?
		WHERE session_id = ? AND superseded_by IS NULL
		AND (session_flavor = '' OR session_flavor IS NULL)`, flavor, sessionID)
	if err != nil {
		return 0, fmt.Errorf("update session flavor only empty: %w", err)
	}

	// Persist learnings count on session for grounding checks
	if learningsCount >= 0 {
		if _, err := s.db.Exec(`UPDATE sessions SET flavor_learnings_count = ? WHERE id = ?`, learningsCount, sessionID); err != nil {
			return 0, fmt.Errorf("persist flavor_learnings_count for session %s: %w", sessionID, err)
		}
	}

	return result.RowsAffected()
}

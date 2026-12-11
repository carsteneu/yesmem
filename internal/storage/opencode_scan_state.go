package storage

import (
	"database/sql"
	"errors"
	"fmt"
)

// OpencodeScanState is the durable cursor for one OpenCode database.
// Session ID disambiguates sessions that share the same update timestamp.
type OpencodeScanState struct {
	LastUpdatedMs int64
	LastSessionID string
}

// GetOpencodeScanState returns the durable scanner cursor for sourcePath.
func (s *Store) GetOpencodeScanState(sourcePath string) (OpencodeScanState, bool, error) {
	var state OpencodeScanState
	err := s.db.QueryRow(`SELECT last_updated_ms, last_session_id
		FROM opencode_scan_state WHERE source_path = ?`, sourcePath).
		Scan(&state.LastUpdatedMs, &state.LastSessionID)
	if errors.Is(err, sql.ErrNoRows) {
		return OpencodeScanState{}, false, nil
	}
	if err != nil {
		return OpencodeScanState{}, false, fmt.Errorf("get opencode scan state: %w", err)
	}
	return state, true, nil
}

// SetOpencodeScanState persists the scanner cursor for sourcePath.
func (s *Store) SetOpencodeScanState(sourcePath string, state OpencodeScanState) error {
	_, err := s.db.Exec(`INSERT INTO opencode_scan_state
		(source_path, last_updated_ms, last_session_id, updated_at)
		VALUES (?, ?, ?, CURRENT_TIMESTAMP)
		ON CONFLICT(source_path) DO UPDATE SET
			last_updated_ms = excluded.last_updated_ms,
			last_session_id = excluded.last_session_id,
			updated_at = CURRENT_TIMESTAMP`,
		sourcePath, state.LastUpdatedMs, state.LastSessionID)
	if err != nil {
		return fmt.Errorf("set opencode scan state: %w", err)
	}
	return nil
}

// HasBackfill reports whether the one-time backfill named name already ran.
// It is the schema_backfills marker the scanner's session_part backfill gates
// on; the marker is only set after the rewind and resets succeeded.
func (s *Store) HasBackfill(name string) (bool, error) {
	return s.backfillApplied(name)
}

// MarkBackfill records that the one-time backfill named name ran.
func (s *Store) MarkBackfill(name string) error {
	return s.markBackfillApplied(name)
}

// SessionHasAssistantMessage reports whether the stored messages of a session
// contain at least one assistant text row. Tool and thinking rows do not
// count: a session indexed while only tool parts survived reads as truncated
// even though it carries assistant-role rows. The session_part backfill uses
// this to tell truncated sessions from healthy ones.
func (s *Store) SessionHasAssistantMessage(sessionID string) (bool, error) {
	var n int
	err := s.MessagesDB().QueryRow(`SELECT count(*) FROM messages
		WHERE session_id = ? AND role = 'assistant' AND message_type = 'text'`, sessionID).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("count assistant messages for %s: %w", sessionID, err)
	}
	return n > 0, nil
}

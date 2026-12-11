package storage

import (
	"database/sql"
	"errors"
	"time"
)

// The persisted half of a rework reset.
//
// The DONE gate re-derives its decision from the report on the next tick, but "this
// DONE was replaced by a rework instruction" is not derivable from anything the next
// tick can read: the report still reads the same. Without a row that outlives the
// process, a restart in the middle of the rework puts the gate back in front of the
// closed report, and the rounds start again for work the orchestrator asked for
// (Learning #130204).
type DONEReworkReset struct {
	AgentID string `json:"agent_id"`
	// ReportDigest is the report the rework superseded. While that report still
	// stands, its DONE is closed; the first report that differs is a new attempt.
	ReportDigest string `json:"report_digest"`
	ResetAt      string `json:"reset_at"` // RFC3339
}

const tableDONEReworkResets = `CREATE TABLE IF NOT EXISTS done_rework_resets (
	agent_id      TEXT PRIMARY KEY,
	report_digest TEXT NOT NULL,
	reset_at      TEXT NOT NULL
)`

// SaveDONEReworkReset binds one agent to the report a rework instruction superseded.
// A later instruction during the same attempt overwrites the row: the newest
// superseded report is the one the gate has to stay away from.
func (s *Store) SaveDONEReworkReset(reset DONEReworkReset) error {
	if reset.AgentID == "" || reset.ReportDigest == "" {
		return errors.New("a rework reset needs an agent id and the report it supersedes")
	}
	if reset.ResetAt == "" {
		reset.ResetAt = time.Now().Format(time.RFC3339)
	}
	_, err := s.db.Exec(`INSERT INTO done_rework_resets (agent_id, report_digest, reset_at)
		VALUES (?, ?, ?)
		ON CONFLICT(agent_id) DO UPDATE SET
			report_digest = excluded.report_digest,
			reset_at      = excluded.reset_at`,
		reset.AgentID, reset.ReportDigest, reset.ResetAt)
	return err
}

// DONEReworkReset reads the binding of one agent: the digest of the report its DONE
// attempt was reset for. found is false when no reset is on record.
func (s *Store) DONEReworkReset(agentID string) (DONEReworkReset, bool, error) {
	var reset DONEReworkReset
	err := s.db.QueryRow(
		`SELECT agent_id, report_digest, reset_at FROM done_rework_resets WHERE agent_id = ?`,
		agentID).Scan(&reset.AgentID, &reset.ReportDigest, &reset.ResetAt)
	if errors.Is(err, sql.ErrNoRows) {
		return DONEReworkReset{}, false, nil
	}
	if err != nil {
		return DONEReworkReset{}, false, err
	}
	return reset, true, nil
}

// DONEReworkResets returns every binding on record. The prune pass needs the rows
// whose agent is gone; a binding without a row is a leftover.
func (s *Store) DONEReworkResets() ([]DONEReworkReset, error) {
	rows, err := s.db.Query(`SELECT agent_id, report_digest, reset_at FROM done_rework_resets`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var resets []DONEReworkReset
	for rows.Next() {
		var reset DONEReworkReset
		if err := rows.Scan(&reset.AgentID, &reset.ReportDigest, &reset.ResetAt); err != nil {
			return nil, err
		}
		resets = append(resets, reset)
	}
	return resets, rows.Err()
}

// DeleteDONEReworkReset drops the binding. The report it named was replaced, so the
// next DONE is a new attempt and is judged on its own.
func (s *Store) DeleteDONEReworkReset(agentID string) error {
	_, err := s.db.Exec(`DELETE FROM done_rework_resets WHERE agent_id = ?`, agentID)
	return err
}

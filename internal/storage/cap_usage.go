package storage

import "time"

// capUsageErrorMax bounds the stored text: a cap can fail with a whole stderr,
// and the row exists to say that it failed, not to archive the output.
const capUsageErrorMax = 200

const tableCapUsage = `CREATE TABLE IF NOT EXISTS cap_usage (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	cap_name    TEXT NOT NULL,
	fn          TEXT,
	session_id  TEXT,
	started_at  TEXT NOT NULL,
	duration_ms INTEGER,
	ok          INTEGER NOT NULL,
	error       TEXT,
	args_hash   TEXT,
	args_len    INTEGER
)`

const indexCapUsageName = `CREATE INDEX IF NOT EXISTS idx_cap_usage_name_started
	ON cap_usage(cap_name, started_at)`

// CapUsageEntry is one execute_cap call. Arguments are kept as hash and length
// only: cap arguments routinely carry secrets.
type CapUsageEntry struct {
	CapName   string
	Fn        string
	SessionID string
	StartedAt time.Time
	Duration  time.Duration
	OK        bool
	Error     string
	ArgsHash  string
	ArgsLen   int
}

// LogCapUsage appends one row. It runs after the cap returned, so an error here
// must never fail the call itself.
func (s *Store) LogCapUsage(e CapUsageEntry) error {
	errText := e.Error
	if len(errText) > capUsageErrorMax {
		errText = errText[:capUsageErrorMax]
	}
	ok := 0
	if e.OK {
		ok = 1
	}
	_, err := s.db.Exec(`INSERT INTO cap_usage
		(cap_name, fn, session_id, started_at, duration_ms, ok, error, args_hash, args_len)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		e.CapName, e.Fn, e.SessionID, e.StartedAt.UTC().Format(time.RFC3339),
		e.Duration.Milliseconds(), ok, errText, e.ArgsHash, e.ArgsLen)
	return err
}

// CapUsageSince answers whether a cap is still alive: how often it ran inside
// the window and when it last did. A cap nobody called returns zeroes, not an
// error — "no use" is the answer to the question, not a failure to answer it.
func (s *Store) CapUsageSince(capName string, since time.Time) (calls, failures int, last time.Time, err error) {
	var lastText string
	row := s.db.QueryRow(`SELECT COUNT(*),
			COALESCE(SUM(CASE WHEN ok = 0 THEN 1 ELSE 0 END), 0),
			COALESCE(MAX(started_at), '')
		FROM cap_usage WHERE cap_name = ? AND started_at >= ?`,
		capName, since.UTC().Format(time.RFC3339))
	if err := row.Scan(&calls, &failures, &lastText); err != nil {
		return 0, 0, time.Time{}, err
	}
	if lastText != "" {
		last, err = time.Parse(time.RFC3339, lastText)
	}
	return calls, failures, last, err
}

// CapUsageStat is one cap's liveness inside the queried window.
type CapUsageStat struct {
	Calls    int
	Failures int
	Last     time.Time
}

// CapUsageSummary answers the inventory's question — does anyone still call
// these caps — in one grouped query instead of one query per cap.
func (s *Store) CapUsageSummary(since time.Time) (map[string]CapUsageStat, error) {
	rows, err := s.db.Query(`SELECT cap_name,
			COUNT(*),
			COALESCE(SUM(CASE WHEN ok = 0 THEN 1 ELSE 0 END), 0),
			COALESCE(MAX(started_at), '')
		FROM cap_usage WHERE started_at >= ? GROUP BY cap_name`,
		since.UTC().Format(time.RFC3339))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[string]CapUsageStat)
	for rows.Next() {
		var name, lastText string
		var stat CapUsageStat
		if err := rows.Scan(&name, &stat.Calls, &stat.Failures, &lastText); err != nil {
			return nil, err
		}
		if lastText != "" {
			stat.Last, _ = time.Parse(time.RFC3339, lastText)
		}
		out[name] = stat
	}
	return out, rows.Err()
}

// PruneCapUsage drops the rows older than the cutoff and reports how many it
// removed. Without it the table keeps every cap call forever.
func (s *Store) PruneCapUsage(cutoff time.Time) (int64, error) {
	res, err := s.db.Exec(`DELETE FROM cap_usage WHERE started_at < ?`, cutoff.UTC().Format(time.RFC3339))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

package indexer

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/carsteneu/yesmem/internal/archive"
	"github.com/carsteneu/yesmem/internal/models"
	"github.com/carsteneu/yesmem/internal/storage"

	_ "modernc.org/sqlite"
)

const scanOpencodeInterval = 5 * time.Minute

type OpencodeScanner struct {
	dbPath         string
	sourceKey      string
	store          *storage.Store
	archiver       *archive.Archiver
	scanMu         sync.Mutex
	lastScanAt     time.Time
	lastSessionID  string
	lastCheckAt    time.Time
	logger         *log.Logger
	notifyCh       chan<- struct{}
	excludeProject map[string]bool
}

func NewOpencodeScanner(dbPath string, store *storage.Store, logger *log.Logger, notifyCh chan<- struct{}, excludeProjects []string, arch *archive.Archiver) *OpencodeScanner {
	exclude := normalizeExcludedProjects(excludeProjects)
	sourceKey, err := filepath.Abs(dbPath)
	if err != nil {
		sourceKey = filepath.Clean(dbPath)
	}
	scanner := &OpencodeScanner{
		dbPath:         dbPath,
		sourceKey:      sourceKey,
		store:          store,
		archiver:       arch,
		lastCheckAt:    time.Now(),
		logger:         logger,
		notifyCh:       notifyCh,
		excludeProject: exclude,
	}
	state, found, err := store.GetOpencodeScanState(sourceKey)
	if err != nil {
		scanner.logf("opencode scanner: load watermark: %v", err)
	} else if found {
		scanner.lastScanAt = time.UnixMilli(state.LastUpdatedMs)
		scanner.lastSessionID = state.LastSessionID
	}
	scanner.maybeBackfillSessionParts()
	return scanner
}

func (s *OpencodeScanner) logf(format string, args ...any) {
	if s.logger != nil {
		s.logger.Printf(format, args...)
	}
}

// sessionExportFormat marks the document written for a session that has no JSONL
// file of its own, so a later reader can tell layouts apart.
const sessionExportFormat = "yesmem-session-export/1"

// sessionExport is one session's archived record: the indexed row plus its
// messages, which is everything yesmem knows about the session.
type sessionExport struct {
	Format   string           `json:"format"`
	Session  *models.Session  `json:"session"`
	Messages []models.Message `json:"messages"`
}

// writeSessionExport writes the session into the archive. Opencode sessions live
// in opencode.db, a database the archive exists to outlive, so they are exported
// as one document per session instead of being copied file by file. The encoder
// writes straight to the file: a long session would otherwise be materialised as
// one buffer before anything reaches the disk.
//
// It is a package function so the catch-up path (ArchiveMissingSessions) writes
// byte-identical documents; a session that arrives through either path must not
// be recognisable by its shape.
func writeSessionExport(arch *archive.Archiver, sess *models.Session, msgs []models.Message) error {
	return arch.WriteSessionDoc(
		archive.ProjectDirName(sess.Project),
		archiveDocumentName(sess.ID),
		func(w io.Writer) error {
			enc := json.NewEncoder(w)
			enc.SetIndent("", "  ")
			return enc.Encode(sessionExport{
				Format:   sessionExportFormat,
				Session:  sess,
				Messages: msgs,
			})
		},
	)
}

// archiveDocumentName turns a session id into a file name. Normalized ids carry
// the source agent as a prefix ("opencode:ses_..."); the colon is legal on disk
// but not portable, and separators would escape the project folder.
func archiveDocumentName(sessionID string) string {
	name := strings.NewReplacer(":", "-", "/", "-", "\\", "-").Replace(sessionID)
	switch name {
	case "", ".", "..":
		return "session.json"
	}
	return name + ".json"
}

// openOpencodeDB opens the opencode session database. The file belongs to another
// application: the scanner only reads it (querySessions, queryMessages), so the
// handle is opened read-only and refuses writes. SQLite still keeps its own WAL
// bookkeeping files beside a WAL-mode database; that is the driver's business, the
// point here is that no statement of ours can modify the foreign database. It is a
// function of its own so the handle the scanner works with can be tested directly.
func openOpencodeDB(path string) (*sql.DB, error) {
	return storage.OpenSQLiteReadOnly(path)
}

// fileExists reports whether path names an existing regular file. The sqlite
// driver creates a missing file on open even in read-only mode variants, so a
// missing opencode database needs this explicit check before any query.
func fileExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir()
}

func (s *OpencodeScanner) MaybeScan() int {
	// MaybeScan is called both by the daemon ticker and idle ticks. Do not make
	// either caller wait behind a potentially long full scan.
	if !s.scanMu.TryLock() {
		return 0
	}
	defer s.scanMu.Unlock()

	if time.Since(s.lastCheckAt) < scanOpencodeInterval {
		return 0
	}
	// Rate-limit from completion, not start. Otherwise a scan taking longer
	// than the interval can be followed immediately by another scan.
	defer func() { s.lastCheckAt = time.Now() }()

	db, err := openOpencodeDB(s.dbPath)
	if err != nil {
		s.logf("opencode scanner: open db: %v", err)
		return 0
	}
	defer db.Close()

	db.SetMaxOpenConns(1)

	sessions, err := s.querySessions(db)
	if err != nil {
		s.logf("opencode scanner: query sessions: %v", err)
		return 0
	}

	if len(sessions) == 0 {
		return 0
	}

	var newlyIndexed int
	watermarkAt := s.lastScanAt
	watermarkSessionID := s.lastSessionID
	watermarkBlocked := false
	advanceWatermark := func(sess opencodeDBSession) {
		if watermarkBlocked {
			return
		}
		watermarkAt = sess.Updated
		watermarkSessionID = sess.ID
	}
	for _, sess := range sessions {
		dbMsgs, err := s.queryMessages(db, sess.ID)
		if err != nil {
			s.logf("opencode scanner: session %q messages: %v", sess.ID, err)
			watermarkBlocked = true
			continue
		}

		msgs := mapOpencodeMessages(dbMsgs)
		for i := range msgs {
			msgs[i].Model = sess.Model
		}
		if isExtractionPipelineSession(msgs) {
			advanceWatermark(sess)
			continue
		}
		yesSess := buildOpencodeSession(sess, msgs)

		// Skip projects on the exclusion list
		if projectExcluded(s.excludeProject, yesSess.Project, yesSess.ProjectShort) {
			advanceWatermark(sess)
			continue
		}

		if err := s.store.UpsertSession(yesSess); err != nil {
			s.logf("opencode scanner: upsert session %q: %v", yesSess.ID, err)
			watermarkBlocked = true
			continue
		}

		s.normalizeMessages(msgs, yesSess.ID)

		if err := s.store.DeleteMessagesBySession(yesSess.ID); err != nil {
			s.logf("opencode scanner: delete old messages %q: %v", yesSess.ID, err)
			watermarkBlocked = true
			continue
		}
		if len(msgs) > 0 {
			if err := s.store.InsertMessages(msgs); err != nil {
				s.logf("opencode scanner: insert messages %q: %v", yesSess.ID, err)
				watermarkBlocked = true
				continue
			}
		}

		newlyIndexed++
		advanceWatermark(sess)
		if s.archiver != nil {
			if err := writeSessionExport(s.archiver, yesSess, msgs); err != nil {
				// The archive is a second copy, not the index: a failure there must
				// not keep the session out of the search path.
				s.logf("opencode scanner: archive session %q: %v", yesSess.ID, err)
			}
		}
	}

	if !watermarkAt.Equal(s.lastScanAt) || watermarkSessionID != s.lastSessionID {
		state := storage.OpencodeScanState{
			LastUpdatedMs: watermarkAt.UnixMilli(),
			LastSessionID: watermarkSessionID,
		}
		if err := s.store.SetOpencodeScanState(s.sourceKey, state); err != nil {
			s.logf("opencode scanner: persist watermark: %v", err)
		} else {
			s.lastScanAt = watermarkAt
			s.lastSessionID = watermarkSessionID
		}
	}

	if newlyIndexed > 0 {
		s.logf("opencode scanner: indexed %d sessions", newlyIndexed)
		if s.notifyCh != nil {
			select {
			case s.notifyCh <- struct{}{}:
			default:
			}
		}
	}
	return newlyIndexed
}

func (s *OpencodeScanner) normalizeMessages(msgs []models.Message, sessionID string) {
	for i := range msgs {
		msgs[i].SessionID = sessionID
		msgs[i].SourceAgent = models.SourceAgentOpencode
	}
}

// hasV2Tables reports whether the database carries the v2 session storage. The
// fork moved sessions to session_v2/session_message (migration #40723) and
// stopped writing the legacy session/message/part tables; reading the legacy
// names then yields a database frozen at the migration.
func hasV2Tables(db *sql.DB) bool {
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM sqlite_master
		WHERE type = 'table' AND name IN ('session_v2', 'session_message')`).Scan(&n); err != nil {
		return false
	}
	return n == 2
}

// newestTime returns the newest time_updated of a table, 0 when the table is
// missing or empty. It exists to choose between the two session storages by
// their content rather than by their presence.
func newestTime(db *sql.DB, table string) int64 {
	var newest sql.NullInt64
	if err := db.QueryRow(`SELECT MAX(time_updated) FROM ` + table).Scan(&newest); err != nil {
		return 0
	}
	if !newest.Valid {
		return 0
	}
	return newest.Int64
}

// hasSessionParts reports whether the database carries the session_part table
// that newer opencode v2 builds write assistant parts into. Presence is a
// generation marker only: older databases have no such table, and a migrated
// database can carry the table while individual messages still keep their
// parts inline, so the per-message check in queryMessagesV2 decides.
func hasSessionParts(db *sql.DB) bool {
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM sqlite_master
		WHERE type = 'table' AND name = 'session_part'`).Scan(&n); err != nil {
		return false
	}
	return n > 0
}

// sessionStorage decides which session tables this database really uses. Both
// generations can be present at once: a migrated database keeps the legacy
// tables, and the fork stops writing them. Deciding by the newer timestamp
// covers v1-only, v2-only, and the mixed case where a host still writes v1.
func sessionStorage(db *sql.DB) string {
	if !hasV2Tables(db) {
		return "v1"
	}
	if newestTime(db, "session_v2") >= newestTime(db, "session") {
		return "v2"
	}
	return "v1"
}

func (s *OpencodeScanner) querySessions(db *sql.DB) ([]opencodeDBSession, error) {
	table := "session"
	if sessionStorage(db) == "v2" {
		table = "session_v2"
	}
	var rows *sql.Rows
	var err error

	if s.lastScanAt.IsZero() {
		rows, err = db.Query(`
			SELECT id, COALESCE(directory, ''), COALESCE(title, ''),
				time_created, time_updated, parent_id,
				COALESCE(model, ''), COALESCE(agent, '')
			FROM ` + table + `
			ORDER BY time_updated, id
		`)
	} else {
		rows, err = db.Query(`
			SELECT id, COALESCE(directory, ''), COALESCE(title, ''),
				time_created, time_updated, parent_id,
				COALESCE(model, ''), COALESCE(agent, '')
			FROM `+table+`
			WHERE time_updated > ? OR (time_updated = ? AND id > ?)
			ORDER BY time_updated, id
		`, s.lastScanAt.UnixMilli(), s.lastScanAt.UnixMilli(), s.lastSessionID)
	}
	if err != nil {
		return nil, fmt.Errorf("query sessions: %w", err)
	}
	defer rows.Close()

	var sessions []opencodeDBSession
	for rows.Next() {
		var sess opencodeDBSession
		var createdMs, updatedMs int64
		var parentID sql.NullString
		var model, agent string
		if err := rows.Scan(&sess.ID, &sess.Directory, &sess.Title,
			&createdMs, &updatedMs, &parentID,
			&model, &agent); err != nil {
			return nil, fmt.Errorf("scan session: %w", err)
		}
		if parentID.Valid {
			sess.ParentID = parentID.String
		}
		sess.Created = time.UnixMilli(createdMs)
		sess.Updated = time.UnixMilli(updatedMs)
		sess.Model = model
		sess.Agent = agent
		sessions = append(sessions, sess)
	}
	return sessions, rows.Err()
}

func (s *OpencodeScanner) queryMessages(db *sql.DB, sessionID string) ([]opencodeDBMessage, error) {
	if v2 := sessionStorage(db) == "v2"; v2 {
		return s.queryMessagesV2(db, sessionID)
	}
	rows, err := db.Query(`
		SELECT m.id, m.session_id,
			json_extract(m.data, '$.role') as role,
			m.time_created,
			p.data as part_data
		FROM message m
		JOIN part p ON p.message_id = m.id
		WHERE m.session_id = ?
		ORDER BY m.time_created, m.id, p.id
	`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("query messages: %w", err)
	}
	defer rows.Close()

	var msgs []opencodeDBMessage
	for rows.Next() {
		var msg opencodeDBMessage
		var createdMs int64
		var partJSON string
		if err := rows.Scan(&msg.ID, &msg.SessionID, &msg.Role, &createdMs, &partJSON); err != nil {
			return nil, fmt.Errorf("scan message: %w", err)
		}
		msg.CreatedMs = createdMs
		if err := json.Unmarshal([]byte(partJSON), &msg.Part); err != nil {
			return nil, fmt.Errorf("parse part: %w", err)
		}
		msgs = append(msgs, msg)
	}
	sort.Slice(msgs, func(i, j int) bool {
		if msgs[i].CreatedMs != msgs[j].CreatedMs {
			return msgs[i].CreatedMs < msgs[j].CreatedMs
		}
		return msgs[i].ID < msgs[j].ID
	})
	return msgs, rows.Err()
}

var extractionPromptSignatures = storage.ExtractionSessionSignatures

func isExtractionPipelineSession(msgs []models.Message) bool {
	for _, m := range msgs {
		if m.Role == "user" {
			for _, sig := range extractionPromptSignatures {
				if strings.Contains(m.Content, sig) {
					return true
				}
			}
		}
	}
	return false
}

// queryMessagesV2 reads the v2 message rows: one row per turn, with the parts in
// data.content for an assistant turn and a plain text for a user or system turn.
// Newer builds write assistant parts into session_part instead (data.content is
// then always []), so a message with session_part rows emits those parts in
// ordinal order and a message without them falls back to the inline content.
// The mapper works one part per entry, so a turn becomes as many entries as it
// carries parts. Row types that are not conversation (idle, compaction,
// model-switched, ...) produce no messages.
func (s *OpencodeScanner) queryMessagesV2(db *sql.DB, sessionID string) ([]opencodeDBMessage, error) {
	// Checked before the session_message query: with the pool pinned to one
	// connection, any query issued while a rows iterator is open deadlocks.
	withParts := hasSessionParts(db)

	rows, err := db.Query(`
		SELECT id, type, time_created, data
		FROM session_message
		WHERE session_id = ?
		ORDER BY seq
	`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("query session_message: %w", err)
	}
	defer rows.Close()

	// Buffer the session_message rows before issuing any session_part query:
	// MaybeScan pins the pool to one connection, so a nested query while the
	// outer iterator is open would wait forever for that connection. The
	// buffer holds one session's raw rows (bounded by the session's own size,
	// written by the same user's opencode); the parsed messages are
	// materialized the same way by mapOpencodeMessages and the archive export.
	type msgRow struct {
		id        string
		typ       string
		createdMs int64
		data      string
	}
	var rowsBuf []msgRow
	for rows.Next() {
		var r msgRow
		if err := rows.Scan(&r.id, &r.typ, &r.createdMs, &r.data); err != nil {
			return nil, fmt.Errorf("scan session_message: %w", err)
		}
		rowsBuf = append(rowsBuf, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read session_message: %w", err)
	}
	rows.Close()

	var msgs []opencodeDBMessage
	for _, r := range rowsBuf {
		id, typ, createdMs, data := r.id, r.typ, r.createdMs, r.data
		var payload struct {
			Text    string           `json:"text"`
			Content []opencodeDBPart `json:"content"`
		}
		if err := json.Unmarshal([]byte(data), &payload); err != nil {
			return nil, fmt.Errorf("parse %s row: %w", typ, err)
		}
		if withParts && typ == "assistant" {
			partMsgs, err := s.querySessionParts(db, id, sessionID, typ, createdMs)
			if err != nil {
				return nil, err
			}
			if len(partMsgs) > 0 {
				msgs = append(msgs, partMsgs...)
				continue
			}
		}
		switch typ {
		case "user", "system":
			if payload.Text == "" {
				continue
			}
			msgs = append(msgs, opencodeDBMessage{
				ID: id, SessionID: sessionID, Role: typ, CreatedMs: createdMs,
				Part: opencodeDBPart{Type: "text", Text: payload.Text},
			})
		case "assistant":
			for i, part := range payload.Content {
				msgs = append(msgs, opencodeDBMessage{
					ID: fmt.Sprintf("%s-%d", id, i), SessionID: sessionID, Role: typ,
					CreatedMs: createdMs, Part: part,
				})
			}
		}
	}
	return msgs, nil
}

// querySessionParts reads one message's parts from session_part in ordinal
// order. An empty result means the message keeps its parts inline (or carries
// none) and the caller falls back to the inline payload. A part whose JSON
// does not parse is skipped with a log line: one corrupt foreign row must not
// abort the session read (and with it the watermark for every later session).
func (s *OpencodeScanner) querySessionParts(db *sql.DB, messageID, sessionID, role string, createdMs int64) ([]opencodeDBMessage, error) {
	rows, err := db.Query(`
		SELECT data, COALESCE(call_id, '')
		FROM session_part
		WHERE message_id = ? AND session_id = ?
		ORDER BY ordinal
	`, messageID, sessionID)
	if err != nil {
		return nil, fmt.Errorf("query session_part for %s: %w", messageID, err)
	}
	defer rows.Close()

	var msgs []opencodeDBMessage
	ord := 0
	for rows.Next() {
		var data, callID string
		if err := rows.Scan(&data, &callID); err != nil {
			return nil, fmt.Errorf("scan session_part for %s: %w", messageID, err)
		}
		var part opencodeDBPart
		if err := json.Unmarshal([]byte(data), &part); err != nil {
			s.logf("opencode scanner: skip unparseable session_part for %s ordinal %d: %v", messageID, ord, err)
			ord++
			continue
		}
		if part.CallID == "" && callID != "" {
			part.CallID = callID
		}
		msgs = append(msgs, opencodeDBMessage{
			ID:        fmt.Sprintf("%s-%d", messageID, ord),
			SessionID: sessionID,
			Role:      role,
			CreatedMs: createdMs,
			Part:      part,
		})
		ord++
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read session_part for %s: %w", messageID, err)
	}
	return msgs, nil
}

// sessionPartBackfillName is the schema_backfills marker prefix for the
// one-time session_part backfill below. The marker is keyed per opencode
// database (name + sourceKey): the scan watermark is per-sourceKey too, so
// pointing yesmem at a different opencode.db must not skip its backfill
// because another database's already ran.
const sessionPartBackfillName = "opencode-session-part-v1"

// maybeBackfillSessionParts rewinds the scan watermark and resets extraction
// state for opencode sessions that were indexed while assistant parts lived in
// session_part unread. It runs once per yesmem database, gated by the
// schema_backfills marker, which is only set after the rewind and the resets
// succeeded. A missing opencode database, or one without a session_part table,
// has nothing to backfill — but a transient open/query error must not burn the
// marker, so the backfill retries on the next scanner construction.
//
// The ordering is load-bearing: this runs in NewOpencodeScanner, before the
// first MaybeScan. The incomplete-session check reads the stored messages,
// which MaybeScan is about to replace with complete ones; after that the
// truncated sessions would be indistinguishable from healthy ones.
func (s *OpencodeScanner) maybeBackfillSessionParts() {
	if s.store == nil {
		return
	}
	applied, err := s.store.HasBackfill(sessionPartBackfillName + ":" + s.sourceKey)
	if err != nil {
		s.logf("opencode scanner: check session_part backfill marker: %v", err)
		return
	}
	if applied {
		return
	}

	// A database that does not exist yet must not burn the marker. Opening it
	// would succeed (the driver creates the file) and read as an empty schema,
	// which hasSessionParts reports as "no session_part table" — so the
	// existence check runs before any open, and the backfill retries on the
	// next scanner construction once the file appears.
	if !fileExists(s.dbPath) {
		s.logf("opencode scanner: session_part backfill skipped (no db file %s)", s.dbPath)
		return
	}

	db, err := openOpencodeDB(s.dbPath)
	if err != nil {
		// No readable database yet: nothing to rewind, and the marker must
		// survive until the database appears.
		s.logf("opencode scanner: session_part backfill skipped (open): %v", err)
		return
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	// No session_part table yet: the host has not migrated. Do not burn the
	// marker — a later migration must still get its backfill.
	if !hasSessionParts(db) {
		s.logf("opencode scanner: session_part backfill deferred (no session_part table yet)")
		return
	}
	// Storage still follows the legacy tables (v1 newer): the v2 sessions
	// holding parts are not being read yet. Defer without marking — when the
	// host flips to v2, the backfill runs then.
	if sessionStorage(db) != "v2" {
		s.logf("opencode scanner: session_part backfill deferred (storage still v1)")
		return
	}

	// Sessions that have session_part parts, with their update time: the
	// rewind target is the oldest of them, so the next scan re-indexes every
	// one. Resumed pre-migration sessions also gained parts, so the oldest can
	// be far in the past — that is the point: those were indexed truncated too.
	// The rewind necessarily re-scans the tail from that point (watermark is a
	// single cursor, not per-session): one-time, marker-gated, and the rescan
	// restores identical content for untouched sessions.
	rows, err := db.Query(`SELECT DISTINCT sv.id, sv.time_updated
		FROM session_v2 sv
		JOIN session_message sm ON sm.session_id = sv.id
		JOIN session_part sp ON sp.message_id = sm.id AND sp.session_id = sv.id
		ORDER BY sv.time_updated, sv.id`)
	if err != nil {
		s.logf("opencode scanner: session_part backfill query: %v", err)
		return
	}
	defer rows.Close()

	type partSession struct {
		id      string
		updated int64
	}
	var partSessions []partSession
	for rows.Next() {
		var ps partSession
		if err := rows.Scan(&ps.id, &ps.updated); err != nil {
			s.logf("opencode scanner: session_part backfill scan: %v", err)
			return
		}
		partSessions = append(partSessions, ps)
	}
	if err := rows.Err(); err != nil {
		s.logf("opencode scanner: session_part backfill read: %v", err)
		return
	}
	rows.Close()

	if len(partSessions) == 0 {
		if err := s.store.MarkBackfill(sessionPartBackfillName + ":" + s.sourceKey); err != nil {
			s.logf("opencode scanner: mark session_part backfill: %v", err)
		}
		return
	}

	// Reset extraction only where the stored messages lack assistant rows:
	// those sessions were extracted from user-only content. Healthy sessions
	// keep extracted_at so the LLM budget is not spent re-extracting them.
	for _, ps := range partSessions {
		normID := models.NormalizeSessionID(models.SourceAgentOpencode, ps.id)
		sess, err := s.store.GetSession(normID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				// Never indexed: nothing to reset; the rewind below still
				// schedules its first indexing.
				continue
			}
			// A real store error must not be swallowed into a burned marker:
			// abort without marking so the next construction retries.
			s.logf("opencode scanner: backfill session %q: %v", normID, err)
			return
		}
		if sess == nil {
			continue
		}
		hasAssistant, err := s.store.SessionHasAssistantMessage(normID)
		if err != nil {
			s.logf("opencode scanner: backfill session %q assistant check: %v", normID, err)
			return
		}
		if !hasAssistant {
			if err := s.store.ResetSessionExtracted(normID); err != nil {
				s.logf("opencode scanner: backfill reset %q: %v", normID, err)
				return
			}
		}
	}

	// Rewind the durable cursor (and the in-memory copy) to just before the
	// oldest session_part session, if the cursor sits at or past it.
	minUpdatedMs := partSessions[0].updated
	if s.lastScanAt.UnixMilli() >= minUpdatedMs {
		rewoundMs := minUpdatedMs - 1
		if err := s.store.SetOpencodeScanState(s.sourceKey, storage.OpencodeScanState{
			LastUpdatedMs: rewoundMs, LastSessionID: "",
		}); err != nil {
			s.logf("opencode scanner: backfill rewind persist: %v", err)
			return
		}
		s.lastScanAt = time.UnixMilli(rewoundMs)
		s.lastSessionID = ""
	}

	if err := s.store.MarkBackfill(sessionPartBackfillName + ":" + s.sourceKey); err != nil {
		s.logf("opencode scanner: mark session_part backfill: %v", err)
		return
	}
	s.logf("opencode scanner: session_part backfill rewound watermark to %d for %d sessions", minUpdatedMs-1, len(partSessions))
}

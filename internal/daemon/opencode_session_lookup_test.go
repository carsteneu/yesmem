package daemon

import (
	"fmt"
	"testing"
	"time"
)

// The reply pipeline resumes a stored opencode session and stores the id of the
// session a fresh call created. Both lookups read the opencode database, and
// since the v2 fork writes `session_v2` while `session` stays frozen at
// 2026-10-12, a lookup that knows only `session` silently returns nothing —
// the cap then keeps resuming an ever older session until that one is gone and
// every call fails with exit 1 and an empty stderr. These tests pin both tables.
func TestOpencodeSessionLookupV2Only(t *testing.T) {
	created := time.Now().UnixMilli()
	seedSessionDB(t, fmt.Sprintf(
		"CREATE TABLE session_v2 (id TEXT PRIMARY KEY, time_created INTEGER);"+
			"INSERT INTO session_v2 VALUES ('ses_v2_old', %d);"+
			"INSERT INTO session_v2 VALUES ('ses_v2_new', %d);",
		created-5000, created))

	if got := opencodeLatestSessionTS(); got != created {
		t.Errorf("opencodeLatestSessionTS() = %d, want %d (newest session_v2 row)", got, created)
	}
	if got := opencodeSessionAfter(created - 6000); got != "ses_v2_new" {
		t.Errorf("opencodeSessionAfter() = %q, want %q", got, "ses_v2_new")
	}
	if got := opencodeSessionAfter(created); got != "" {
		t.Errorf("opencodeSessionAfter(after newest) = %q, want empty", got)
	}
}

// A v1 database has no session_v2 at all; the legacy table must still answer.
func TestOpencodeSessionLookupV1Fallback(t *testing.T) {
	created := time.Now().UnixMilli()
	seedSessionDB(t, fmt.Sprintf(
		"CREATE TABLE session (id TEXT PRIMARY KEY, time_created INTEGER);"+
			"INSERT INTO session VALUES ('ses_v1', %d);", created))

	if got := opencodeLatestSessionTS(); got != created {
		t.Errorf("opencodeLatestSessionTS() = %d, want %d", got, created)
	}
	if got := opencodeSessionAfter(created - 1000); got != "ses_v1" {
		t.Errorf("opencodeSessionAfter() = %q, want %q", got, "ses_v1")
	}
}

// Both tables present and populated: the answer is the newest row of either,
// not "whichever table is listed first".
func TestOpencodeSessionLookupSpansBothTables(t *testing.T) {
	created := time.Now().UnixMilli()
	seedSessionDB(t, fmt.Sprintf(
		"CREATE TABLE session (id TEXT PRIMARY KEY, time_created INTEGER);"+
			"CREATE TABLE session_v2 (id TEXT PRIMARY KEY, time_created INTEGER);"+
			"INSERT INTO session VALUES ('ses_v1_newest', %d);"+
			"INSERT INTO session_v2 VALUES ('ses_v2_older', %d);",
		created, created-5000))

	if got := opencodeLatestSessionTS(); got != created {
		t.Errorf("opencodeLatestSessionTS() = %d, want %d (newest across both tables)", got, created)
	}
	if got := opencodeSessionAfter(created - 6000); got != "ses_v1_newest" {
		t.Errorf("opencodeSessionAfter() = %q, want %q", got, "ses_v1_newest")
	}
}

// A stored session id outlives its session. `opencode --session <gone>` exits 1
// with an empty stderr, so llm_complete (and with it every cap that resumes a
// session) fails until someone clears the id by hand. The guard drops an id the
// store does not know — but only when the store actually answered, because a
// schema we cannot read is not proof that the session is gone.
func TestOpencodeSessionExists(t *testing.T) {
	t.Run("v2 row", func(t *testing.T) {
		seedSessionDB(t, "CREATE TABLE session_v2 (id TEXT PRIMARY KEY);INSERT INTO session_v2 VALUES ('ses_live');")
		if !opencodeSessionExists("ses_live") {
			t.Error("a session in session_v2 must count as known")
		}
	})
	t.Run("legacy row", func(t *testing.T) {
		seedSessionDB(t, "CREATE TABLE session (id TEXT PRIMARY KEY);INSERT INTO session VALUES ('ses_old');")
		if !opencodeSessionExists("ses_old") {
			t.Error("a session in the legacy table must count as known")
		}
	})
	t.Run("store answered, id absent", func(t *testing.T) {
		seedSessionDB(t, "CREATE TABLE session_v2 (id TEXT PRIMARY KEY);INSERT INTO session_v2 VALUES ('ses_other');")
		if opencodeSessionExists("ses_gone") {
			t.Error("an id the store does not carry must be dropped")
		}
	})
	t.Run("no store at all", func(t *testing.T) {
		isolateHomeAt(t, t.TempDir())
		if !opencodeSessionExists("ses_unknown") {
			t.Error("without a readable session store the caller's session must be kept, not silently replaced")
		}
	})
}

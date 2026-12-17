package storage

import (
	"testing"
	"time"

	"github.com/carsteneu/yesmem/internal/models"
)

func insertFlavorRunLearning(t *testing.T, s *Store, sessionID, flavor, content string, at time.Time) {
	t.Helper()
	if _, err := s.InsertLearning(&models.Learning{
		SessionID: sessionID, Category: "gotcha", Content: content,
		CreatedAt: at, ModelUsed: "haiku", SessionFlavor: flavor,
	}); err != nil {
		t.Fatalf("insert %q/%q: %v", sessionID, content, err)
	}
}

func flavorRunNames(flavors []map[string]any) []string {
	out := make([]string, 0, len(flavors))
	for _, f := range flavors {
		name, _ := f["session_flavor"].(string)
		out = append(out, name)
	}
	return out
}

func assertFlavorRuns(t *testing.T, flavors []map[string]any, want []string) {
	t.Helper()
	got := flavorRunNames(flavors)
	if len(got) != len(want) {
		t.Fatalf("flavor runs: got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("flavor runs: got %v, want %v", got, want)
		}
	}
}

// TestGetSessionFlavorsForSessionPreservesABA is the A2 core case: a session
// that returns to an earlier phase text must keep both occurrences, in
// chronological order — GROUP BY flavor + MIN(created_at) collapsed A-B-A to
// A-B.
func TestGetSessionFlavorsForSessionPreservesABA(t *testing.T) {
	s := mustOpen(t)
	base := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
	insertFlavorRunLearning(t, s, "sess-aba", "Phase A", "a1", base)
	insertFlavorRunLearning(t, s, "sess-aba", "Phase B", "b1", base.Add(time.Minute))
	insertFlavorRunLearning(t, s, "sess-aba", "Phase A", "a2", base.Add(2*time.Minute))

	flavors, err := s.GetSessionFlavorsForSession("sess-aba")
	if err != nil {
		t.Fatalf("GetSessionFlavorsForSession: %v", err)
	}
	assertFlavorRuns(t, flavors, []string{"Phase A", "Phase B", "Phase A"})
}

// TestGetSessionFlavorsForSessionCollapsesConsecutiveDuplicates: immediately
// consecutive identical texts form one run and appear once.
func TestGetSessionFlavorsForSessionCollapsesConsecutiveDuplicates(t *testing.T) {
	s := mustOpen(t)
	base := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
	insertFlavorRunLearning(t, s, "sess-aa", "Phase A", "a1", base)
	insertFlavorRunLearning(t, s, "sess-aa", "Phase A", "a2", base.Add(time.Minute))
	insertFlavorRunLearning(t, s, "sess-aa", "Phase A", "a3", base.Add(2*time.Minute))
	insertFlavorRunLearning(t, s, "sess-aa", "Phase B", "b1", base.Add(3*time.Minute))
	insertFlavorRunLearning(t, s, "sess-aa", "Phase B", "b2", base.Add(4*time.Minute))

	flavors, err := s.GetSessionFlavorsForSession("sess-aa")
	if err != nil {
		t.Fatalf("GetSessionFlavorsForSession: %v", err)
	}
	assertFlavorRuns(t, flavors, []string{"Phase A", "Phase B"})
}

// TestGetSessionFlavorsForSessionIsolatesSessions: identical times in two
// sessions never mix, and each session returns only its own prose.
func TestGetSessionFlavorsForSessionIsolatesSessions(t *testing.T) {
	s := mustOpen(t)
	base := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
	for _, tc := range []struct {
		session, flavor, content string
		at                       time.Time
	}{
		{"sess-one", "One A", "one-a", base},
		{"sess-two", "Two A", "two-a", base},
		{"sess-one", "One B", "one-b", base.Add(time.Minute)},
		{"sess-two", "Two B", "two-b", base.Add(time.Minute)},
		{"sess-one", "One A", "one-a2", base.Add(2 * time.Minute)},
	} {
		insertFlavorRunLearning(t, s, tc.session, tc.flavor, tc.content, tc.at)
	}

	one, err := s.GetSessionFlavorsForSession("sess-one")
	if err != nil {
		t.Fatalf("sess-one: %v", err)
	}
	assertFlavorRuns(t, one, []string{"One A", "One B", "One A"})

	two, err := s.GetSessionFlavorsForSession("sess-two")
	if err != nil {
		t.Fatalf("sess-two: %v", err)
	}
	assertFlavorRuns(t, two, []string{"Two A", "Two B"})
}

// TestGetSessionFlavorsForSessionEqualTimestampsDeterministic: rows sharing
// one created_at keep insertion (id) order, reproducibly.
func TestGetSessionFlavorsForSessionEqualTimestampsDeterministic(t *testing.T) {
	s := mustOpen(t)
	base := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
	insertFlavorRunLearning(t, s, "sess-eq", "First", "f1", base)
	insertFlavorRunLearning(t, s, "sess-eq", "Second", "s1", base)
	insertFlavorRunLearning(t, s, "sess-eq", "First", "f2", base)
	insertFlavorRunLearning(t, s, "sess-eq", "First", "f3", base)

	for run := 0; run < 2; run++ {
		flavors, err := s.GetSessionFlavorsForSession("sess-eq")
		if err != nil {
			t.Fatalf("run %d: %v", run, err)
		}
		assertFlavorRuns(t, flavors, []string{"First", "Second", "First"})
	}
}

// TestGetSessionFlavorsForSessionSkipsEmptyAndMissingFlavor: empty flavor is
// orientation gap, not a phase; NULL flavor rows are excluded too.
func TestGetSessionFlavorsForSessionSkipsEmptyAndMissingFlavor(t *testing.T) {
	s := mustOpen(t)
	base := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
	insertFlavorRunLearning(t, s, "sess-gap", "Phase A", "a1", base)
	insertFlavorRunLearning(t, s, "sess-gap", "", "no flavor", base.Add(time.Minute))
	insertFlavorRunLearning(t, s, "sess-gap", "Phase A", "a2", base.Add(2*time.Minute))
	insertFlavorRunLearning(t, s, "sess-gap", "Phase B", "b1", base.Add(3*time.Minute))
	if _, err := s.db.Exec(`UPDATE learnings SET session_flavor = NULL WHERE session_id = ? AND content = ?`, "sess-gap", "b1"); err != nil {
		t.Fatalf("null flavor: %v", err)
	}
	insertFlavorRunLearning(t, s, "sess-gap", "Phase B", "b2", base.Add(4*time.Minute))

	flavors, err := s.GetSessionFlavorsForSession("sess-gap")
	if err != nil {
		t.Fatalf("GetSessionFlavorsForSession: %v", err)
	}
	assertFlavorRuns(t, flavors, []string{"Phase A", "Phase B"})
}

// TestGetSessionFlavorsForSessionExcludesExpiredAndSuperseded keeps the
// existing exclusion rules when flattening runs to rows.
func TestGetSessionFlavorsForSessionExcludesExpiredAndSuperseded(t *testing.T) {
	s := mustOpen(t)
	base := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
	insertFlavorRunLearning(t, s, "sess-excl", "Live A", "live-a", base)
	insertFlavorRunLearning(t, s, "sess-excl", "Expired B", "expired-b", base.Add(time.Minute))
	insertFlavorRunLearning(t, s, "sess-excl", "Live A", "live-a2", base.Add(2*time.Minute))
	insertFlavorRunLearning(t, s, "sess-excl", "Superseded C", "sup-c", base.Add(3*time.Minute))

	if _, err := s.db.Exec(`UPDATE learnings SET expires_at = ? WHERE content = ?`,
		fmtTime(base.Add(-time.Hour)), "expired-b"); err != nil {
		t.Fatalf("expire: %v", err)
	}
	if _, err := s.db.Exec(`UPDATE learnings SET superseded_by = 999999 WHERE content = ?`, "sup-c"); err != nil {
		t.Fatalf("supersede: %v", err)
	}

	flavors, err := s.GetSessionFlavorsForSession("sess-excl")
	if err != nil {
		t.Fatalf("GetSessionFlavorsForSession: %v", err)
	}
	assertFlavorRuns(t, flavors, []string{"Live A"})
}

// TestGetSessionFlavorsForSessionExcludesQuarantined: quarantined prose must
// not surface in a session's phase list (parity with GetSessionFlavorsSince).
func TestGetSessionFlavorsForSessionExcludesQuarantined(t *testing.T) {
	s := mustOpen(t)
	base := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
	insertFlavorRunLearning(t, s, "sess-quar", "Calm A", "calm-a", base)
	insertFlavorRunLearning(t, s, "sess-quar", "Panicked B", "panic-b", base.Add(time.Minute))

	if _, err := s.QuarantineSession("sess-quar"); err != nil {
		t.Fatalf("quarantine: %v", err)
	}
	// Unquarantine only the calm row by clearing its marker directly.
	if _, err := s.db.Exec(`UPDATE learnings SET quarantined_at = NULL WHERE content = ?`, "calm-a"); err != nil {
		t.Fatalf("unquarantine one row: %v", err)
	}

	flavors, err := s.GetSessionFlavorsForSession("sess-quar")
	if err != nil {
		t.Fatalf("GetSessionFlavorsForSession: %v", err)
	}
	assertFlavorRuns(t, flavors, []string{"Calm A"})
}

// TestGetSessionFlavorsForSessionBareOpencodeID: the proxy queries with the
// "opencode:<ses>" thread id while learnings may carry the bare ses_ id; a
// bare lookup must still find the prose, and a prefixed lookup against
// prefixed rows must keep working.
func TestGetSessionFlavorsForSessionBareOpencodeID(t *testing.T) {
	s := mustOpen(t)
	base := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
	// Short test ids: no widening between forms (sesIDLength gate) — each
	// stored spelling is found by its own exact query form.
	insertFlavorRunLearning(t, s, "ses_bare123", "Bare A", "bare-a", base)
	insertFlavorRunLearning(t, s, "ses_bare123", "Bare B", "bare-b", base.Add(time.Minute))
	insertFlavorRunLearning(t, s, "opencode:ses_pref123", "Pref A", "pref-a", base)
	insertFlavorRunLearning(t, s, "opencode:ses_pref123", "Pref B", "pref-b", base.Add(time.Minute))

	bare, err := s.GetSessionFlavorsForSession("ses_bare123")
	if err != nil {
		t.Fatalf("bare: %v", err)
	}
	assertFlavorRuns(t, bare, []string{"Bare A", "Bare B"})

	prefixed, err := s.GetSessionFlavorsForSession("opencode:ses_pref123")
	if err != nil {
		t.Fatalf("prefixed: %v", err)
	}
	assertFlavorRuns(t, prefixed, []string{"Pref A", "Pref B"})

	if bareID, _ := bare[0]["session_id"].(string); bareID != "ses_bare123" {
		t.Errorf("session_id echo for bare lookup = %q, want the bare id", bareID)
	}
	if prefID, _ := prefixed[0]["session_id"].(string); prefID != "opencode:ses_pref123" {
		t.Errorf("session_id echo for prefixed lookup = %q, want the stored prefixed id", prefID)
	}
}

// TestGetSessionFlavorsForSessionCompleteIDForms proves the widening gate:
// only a complete ses_ id (len >= sesIDLength) crosses between the bare and
// the opencode: spelling; a truncated id or a bare prefix must not widen.
func TestGetSessionFlavorsForSessionCompleteIDForms(t *testing.T) {
	s := mustOpen(t)
	base := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
	full := "ses_0123456789abcdefghijklmnop" // 30 chars, a complete backend id
	if len(full) < sesIDLength {
		t.Fatalf("fixture id too short: %d < %d", len(full), sesIDLength)
	}

	insertFlavorRunLearning(t, s, full, "Full A", "full-a", base)
	insertFlavorRunLearning(t, s, full, "Full B", "full-b", base.Add(time.Minute))
	insertFlavorRunLearning(t, s, "opencode:"+full, "PrefFull A", "pref-full-a", base.Add(2*time.Minute))
	insertFlavorRunLearning(t, s, "opencode:"+full, "PrefFull B", "pref-full-b", base.Add(3*time.Minute))
	insertFlavorRunLearning(t, s, "", "EmptySessionFlavor", "empty-session", base)

	bare, err := s.GetSessionFlavorsForSession(full)
	if err != nil {
		t.Fatalf("bare complete: %v", err)
	}
	assertFlavorRuns(t, bare, []string{"Full A", "Full B", "PrefFull A", "PrefFull B"})

	prefixed, err := s.GetSessionFlavorsForSession("opencode:" + full)
	if err != nil {
		t.Fatalf("prefixed complete: %v", err)
	}
	assertFlavorRuns(t, prefixed, []string{"Full A", "Full B", "PrefFull A", "PrefFull B"})

	// Truncated ids must not widen: they match only their exact stored form.
	truncated, err := s.GetSessionFlavorsForSession("ses_0123456789")
	if err != nil {
		t.Fatalf("truncated: %v", err)
	}
	if len(truncated) != 0 {
		t.Errorf("truncated id widened: got %v, want no rows", flavorRunNames(truncated))
	}

	// A bare prefix must not widen to empty-session rows.
	empty, err := s.GetSessionFlavorsForSession("opencode:")
	if err != nil {
		t.Fatalf("bare prefix: %v", err)
	}
	if len(empty) != 0 {
		t.Errorf("bare prefix widened to empty session: got %v, want no rows", flavorRunNames(empty))
	}
}

// TestGetSessionFlavorsForSessionCrossFormInterleaving pins the ordering when
// bare and prefixed rows of the same complete session interleave in time:
// the merged chronological sequence is run-collapsed on flavor alone.
func TestGetSessionFlavorsForSessionCrossFormInterleaving(t *testing.T) {
	s := mustOpen(t)
	base := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
	full := "ses_0123456789abcdefghijklmnop"
	prefixed := "opencode:" + full

	insertFlavorRunLearning(t, s, full, "Phase A", "x-a-bare", base)
	insertFlavorRunLearning(t, s, prefixed, "Phase B", "x-b-pref", base.Add(time.Minute))
	insertFlavorRunLearning(t, s, full, "Phase A", "x-a-bare-2", base.Add(2*time.Minute))
	insertFlavorRunLearning(t, s, prefixed, "Phase A", "x-a-pref-2", base.Add(3*time.Minute))

	for _, query := range []string{full, prefixed} {
		flavors, err := s.GetSessionFlavorsForSession(query)
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		assertFlavorRuns(t, flavors, []string{"Phase A", "Phase B", "Phase A"})
	}
}

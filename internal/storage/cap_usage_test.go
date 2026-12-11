package storage

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newCapUsageStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestLogCapUsage_CountsCallsInAWindow(t *testing.T) {
	s := newCapUsageStore(t)
	start := time.Date(2026, 11, 26, 6, 30, 0, 0, time.UTC)

	for _, e := range []CapUsageEntry{
		{CapName: "code_map", StartedAt: start, OK: true},
		{CapName: "code_map", StartedAt: start.Add(time.Hour), OK: false, Error: "boom"},
		{CapName: "profiler", StartedAt: start, OK: true},
	} {
		if err := s.LogCapUsage(e); err != nil {
			t.Fatalf("log: %v", err)
		}
	}

	calls, failures, last, err := s.CapUsageSince("code_map", start.Add(-time.Minute))
	if err != nil {
		t.Fatalf("since: %v", err)
	}
	if calls != 2 || failures != 1 {
		t.Fatalf("want 2 calls / 1 failure, got %d / %d", calls, failures)
	}
	if !last.Equal(start.Add(time.Hour)) {
		t.Fatalf("last use = %s, want %s", last, start.Add(time.Hour))
	}

	// The window is the point of the query: an older baseline must not count.
	calls, _, _, err = s.CapUsageSince("code_map", start.Add(30*time.Minute))
	if err != nil {
		t.Fatalf("since: %v", err)
	}
	if calls != 1 {
		t.Fatalf("want 1 call inside the later window, got %d", calls)
	}
}

// A cap nobody called is not an error: the caller wants "no use", not a failure.
func TestCapUsageSince_UnknownCapIsEmptyNotAnError(t *testing.T) {
	s := newCapUsageStore(t)

	calls, failures, last, err := s.CapUsageSince("never_used", time.Time{})
	if err != nil {
		t.Fatalf("since: %v", err)
	}
	if calls != 0 || failures != 0 || !last.IsZero() {
		t.Fatalf("want an empty result, got %d / %d / %s", calls, failures, last)
	}
}

// Cap arguments routinely carry secrets, so only a hash and the length are kept.
func TestLogCapUsage_StoresNoArgumentPlaintext(t *testing.T) {
	s := newCapUsageStore(t)

	entry := CapUsageEntry{
		CapName:   "secret_cap",
		ArgsHash:  "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08",
		ArgsLen:   17,
		StartedAt: time.Date(2026, 11, 26, 6, 30, 0, 0, time.UTC),
		OK:        true,
	}
	if err := s.LogCapUsage(entry); err != nil {
		t.Fatalf("log: %v", err)
	}

	var stored string
	if err := s.db.QueryRow(`SELECT args_hash FROM cap_usage WHERE cap_name = 'secret_cap'`).Scan(&stored); err != nil {
		t.Fatalf("read: %v", err)
	}
	if stored != entry.ArgsHash {
		t.Fatalf("stored hash = %q, want %q", stored, entry.ArgsHash)
	}
}

func TestLogCapUsage_TruncatesLongError(t *testing.T) {
	s := newCapUsageStore(t)

	if err := s.LogCapUsage(CapUsageEntry{
		CapName: "c", StartedAt: time.Now(), Error: strings.Repeat("x", 500),
	}); err != nil {
		t.Fatalf("log: %v", err)
	}

	var stored string
	if err := s.db.QueryRow(`SELECT error FROM cap_usage WHERE cap_name = 'c'`).Scan(&stored); err != nil {
		t.Fatalf("read: %v", err)
	}
	if len(stored) != capUsageErrorMax {
		t.Fatalf("stored error is %d chars, want %d", len(stored), capUsageErrorMax)
	}
}

// PruneCapUsage keeps the table bounded; without it every cap call is kept
// forever, which is the growth pattern the journal already fell into once.
func TestPruneCapUsage_DeletesOnlyRowsOlderThanTheCutoff(t *testing.T) {
	s := newCapUsageStore(t)
	old := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	recent := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)

	for _, e := range []CapUsageEntry{
		{CapName: "old", StartedAt: old, OK: true},
		{CapName: "recent", StartedAt: recent, OK: true},
	} {
		if err := s.LogCapUsage(e); err != nil {
			t.Fatalf("log: %v", err)
		}
	}

	removed, err := s.PruneCapUsage(recent.Add(-24 * time.Hour))
	if err != nil {
		t.Fatalf("prune: %v", err)
	}
	if removed != 1 {
		t.Fatalf("want 1 row removed, got %d", removed)
	}

	calls, _, _, err := s.CapUsageSince("recent", time.Time{})
	if err != nil {
		t.Fatalf("since: %v", err)
	}
	if calls != 1 {
		t.Fatalf("recent row must survive the prune, got %d calls", calls)
	}
}

// The inventory asks about every cap at once, so the summary is one grouped
// query, not one query per cap.
func TestCapUsageSummary_GroupsByCapInsideTheWindow(t *testing.T) {
	s := newCapUsageStore(t)
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)

	for _, e := range []CapUsageEntry{
		{CapName: "a", StartedAt: now.Add(-48 * time.Hour), OK: true},
		{CapName: "a", StartedAt: now.Add(-2 * time.Hour), OK: true},
		{CapName: "a", StartedAt: now.Add(-time.Hour), OK: false, Error: "boom"},
		{CapName: "b", StartedAt: now.Add(-time.Hour), OK: true},
	} {
		if err := s.LogCapUsage(e); err != nil {
			t.Fatalf("log: %v", err)
		}
	}

	sum, err := s.CapUsageSummary(now.Add(-24 * time.Hour))
	if err != nil {
		t.Fatalf("summary: %v", err)
	}
	if got := sum["a"]; got.Calls != 2 || got.Failures != 1 {
		t.Fatalf("cap a: want 2 calls / 1 failure inside the window, got %d / %d", got.Calls, got.Failures)
	}
	if !sum["a"].Last.Equal(now.Add(-time.Hour)) {
		t.Fatalf("cap a last use = %s", sum["a"].Last)
	}
	if got := sum["b"]; got.Calls != 1 || got.Failures != 0 {
		t.Fatalf("cap b: want 1 call / 0 failures, got %d / %d", got.Calls, got.Failures)
	}
}

package daemon

import (
	"testing"
	"time"

	"github.com/carsteneu/yesmem/internal/storage"
)

// An orphan comes from the restart that interrupted a running agent, so its stop
// time is days old at most. The window is four weeks wide: a long outage, a
// vacation or an illness must not leave the work abandoned. Rows older than that
// are a backlog, and resuming one would start a process per row.
func TestOrphanStoppedRecently(t *testing.T) {
	now := time.Date(2026, 12, 7, 17, 0, 0, 0, time.UTC)

	cases := []struct {
		name    string
		stopped string
		want    bool
	}{
		{"minutes ago", now.Add(-4 * time.Minute).Format(time.RFC3339), true},
		{"after a weekend", now.Add(-72 * time.Hour).Format(time.RFC3339), true},
		{"after two weeks of vacation", now.Add(-14 * 24 * time.Hour).Format(time.RFC3339), true},
		{"four weeks minus a day", now.Add(-27 * 24 * time.Hour).Format(time.RFC3339), true},
		{"past four weeks", now.Add(-29 * 24 * time.Hour).Format(time.RFC3339), false},
		{"from October", "2026-10-18T18:55:18+02:00", false},
		{"no stop time", "", false},
		{"unreadable", "yesterday-ish", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := orphanStoppedRecently(storage.Agent{StoppedAt: tc.stopped}, now)
			if got != tc.want {
				t.Fatalf("orphanStoppedRecently(%q) = %v, want %v", tc.stopped, got, tc.want)
			}
		})
	}
}

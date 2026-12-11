package daemon

import (
	"testing"
	"time"
)

// A daemon restart must not fire an interval job that ran moments before.
// lastFire starts empty, so the job was due at the first tick and the catch-up
// run became the new reference point, shifting the schedule permanently.
func TestScheduler_RestartDoesNotFireIntervalJobEarly(t *testing.T) {
	ran := time.Date(2026, 11, 26, 10, 35, 6, 0, time.UTC)
	const interval = 900 * time.Second

	s := newScheduler(nil, nil)
	if err := s.AddJob(ScheduledJob{
		ID: "pulse", Name: "pulse", Enabled: true, Recurring: true,
		IntervalSeconds: int(interval / time.Second), LastRun: ran,
	}); err != nil {
		t.Fatal(err)
	}

	for _, now := range []time.Time{ran.Add(44 * time.Second), ran.Add(interval - time.Second)} {
		if due := s.dueJobs(now); len(due) != 0 {
			t.Fatalf("at %s: job fired %s after its last run", now.Format("15:04:05"), now.Sub(ran))
		}
	}

	next := ran.Add(interval)
	if due := s.dueJobs(next); len(due) != 1 {
		t.Fatalf("at %s: want the job due on its original phase, got %d", next.Format("15:04:05"), len(due))
	}
}

// The seed must not swallow the catch-up: a job that genuinely missed its
// interval is still due after the restart.
func TestScheduler_RestartStillFiresOverdueIntervalJob(t *testing.T) {
	ran := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)

	s := newScheduler(nil, nil)
	if err := s.AddJob(ScheduledJob{
		ID: "pulse", Enabled: true, IntervalSeconds: 900, LastRun: ran,
	}); err != nil {
		t.Fatal(err)
	}

	if due := s.dueJobs(ran.Add(2 * time.Hour)); len(due) != 1 {
		t.Fatalf("want the overdue job due, got %d", len(due))
	}
}

// A job without a last run has nothing to seed: a freshly created job fires on
// the first tick, as before.
func TestScheduler_JobWithoutLastRunFiresOnFirstTick(t *testing.T) {
	s := newScheduler(nil, nil)
	if err := s.AddJob(ScheduledJob{ID: "new", Enabled: true, IntervalSeconds: 900}); err != nil {
		t.Fatal(err)
	}

	if due := s.dueJobs(time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)); len(due) != 1 {
		t.Fatalf("want the fresh job due, got %d", len(due))
	}
}

package storage

import (
	"path/filepath"
	"testing"
	"time"
)

// The section is the only handle that ties a scheduled job to the agents it
// spawns: agents carry one, jobs did not. Without it a restart cannot tell
// whether an orphaned agent still has a schedule behind it.
func TestSaveScheduledJob_KeepsTheSection(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })

	job := ScheduledJobRow{
		ID: "j-section", Name: "wake pulse", Prompt: "continue", Enabled: true,
		Recurring: true, IntervalSeconds: 900, Mode: "agent",
		Section: "sched-wake-pulse", CreatedAt: time.Now(),
	}
	if err := s.SaveScheduledJob(job); err != nil {
		t.Fatalf("save: %v", err)
	}

	rows, err := s.ListScheduledJobs()
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("want 1 job, got %d", len(rows))
	}
	if rows[0].Section != "sched-wake-pulse" {
		t.Fatalf("section = %q, want %q", rows[0].Section, "sched-wake-pulse")
	}
}

// A job created without a section keeps an empty one rather than a fabricated
// value: an unmatched job must look unmatched.
func TestSaveScheduledJob_LeavesTheSectionEmptyWhenNoneIsGiven(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })

	if err := s.SaveScheduledJob(ScheduledJobRow{
		ID: "j-plain", Name: "plain", Prompt: "go", Enabled: true,
		Recurring: true, IntervalSeconds: 60, CreatedAt: time.Now(),
	}); err != nil {
		t.Fatalf("save: %v", err)
	}

	rows, err := s.ListScheduledJobs()
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(rows) != 1 || rows[0].Section != "" {
		t.Fatalf("want an empty section, got %q", rows[0].Section)
	}
}

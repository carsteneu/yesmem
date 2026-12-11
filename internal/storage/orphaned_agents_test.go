package storage

import (
	"path/filepath"
	"testing"
)

// seedOrphanRow creates an agent row and sets the two fields the resume step
// reads: the orphan marker and the restart budget already spent.
func seedOrphanRow(t *testing.T, s *Store, id, status string, marked bool, restarts int) {
	t.Helper()
	if err := s.AgentCreate(Agent{
		ID: id, Project: "proj", Section: "sec-" + id, SessionID: "uuid-" + id,
		Status: status, Backend: "claude", RestartCount: restarts, MaxRestarts: 3,
	}); err != nil {
		t.Fatalf("seed %s: %v", id, err)
	}
	if marked {
		// The marker is not in agentAllowedFields on purpose: only the recovery
		// sweep and ClearOrphanReattachable write it, never a generic update.
		if _, err := s.DB().Exec(`UPDATE agents SET orphan_reattachable = 1 WHERE id = ?`, id); err != nil {
			t.Fatalf("mark %s: %v", id, err)
		}
	}
}

// After a restart the sweep keeps every row whose session still exists, but
// nothing resumes them. The list is what a resume step needs: the rows it may
// continue, with the budget and the section they carry.
func TestOrphanedAgents_ReturnsOnlyTheMarkedStoppedRows(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })

	seedOrphanRow(t, s, "agent-live", "running", false, 0)
	seedOrphanRow(t, s, "agent-orphan", "stopped", true, 2)
	seedOrphanRow(t, s, "agent-closed", "stopped", false, 0)

	orphans, err := s.OrphanedAgents()
	if err != nil {
		t.Fatalf("orphans: %v", err)
	}
	if len(orphans) != 1 {
		t.Fatalf("want 1 orphan, got %d", len(orphans))
	}
	if orphans[0].ID != "agent-orphan" {
		t.Fatalf("got %q, want agent-orphan", orphans[0].ID)
	}
	if orphans[0].RestartCount != 2 {
		t.Fatalf("restart_count = %d, want 2 (the budget travels with the row)", orphans[0].RestartCount)
	}
	if orphans[0].Section != "sec-agent-orphan" {
		t.Fatalf("section = %q", orphans[0].Section)
	}
}

// The marker is the durable statement "no process owns this row". Once a resume
// worked, it is no longer true and must not survive.
func TestClearOrphanReattachable_DropsTheMarkerOfOneRowOnly(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })

	seedOrphanRow(t, s, "agent-a", "stopped", true, 0)
	seedOrphanRow(t, s, "agent-b", "stopped", true, 0)

	if err := s.ClearOrphanReattachable("agent-a"); err != nil {
		t.Fatalf("clear: %v", err)
	}

	orphans, err := s.OrphanedAgents()
	if err != nil {
		t.Fatalf("orphans: %v", err)
	}
	if len(orphans) != 1 || orphans[0].ID != "agent-b" {
		t.Fatalf("want only agent-b left marked, got %+v", orphans)
	}
}

package daemon

import (
	"log"
	"time"

	"github.com/carsteneu/yesmem/internal/storage"
)

// orphanResumeWindow bounds how far back a resume looks: four weeks, so a
// weekend outage, a vacation or a sick leave does not leave interrupted work
// abandoned. It is not unlimited on purpose — the live table carried forty
// marked rows from weeks earlier, and resuming a backlog starts one process per
// row. An unreadable stop time is not evidence of a fresh orphan.
const orphanResumeWindow = 28 * 24 * time.Hour

func orphanStoppedRecently(a storage.Agent, now time.Time) bool {
	stopped, err := time.Parse(time.RFC3339, a.StoppedAt)
	if err != nil {
		return false
	}
	return now.Sub(stopped) <= orphanResumeWindow
}

// resumeOrphanedAgents continues what a restart interrupted. The startup sweep
// keeps every row whose backend session still exists and resumes nothing, so the
// work waits for an operator until this runs.
//
// Every orphan inside the window is attempted; the restart budget is not a gate.
// A failed attempt is recorded on the row and logged, but the next start tries
// again: nothing else retries an orphaned agent, and a resume that failed once
// says more about the moment than about the agent.
func (h *Handler) resumeOrphanedAgents() {
	orphans, err := h.store.OrphanedAgents()
	if err != nil {
		log.Printf("[agent-recovery] list orphans: %v", err)
		return
	}
	now := time.Now()
	tooOld := 0
	for _, a := range orphans {
		if !orphanStoppedRecently(a, now) {
			tooOld++
			continue
		}
		if resp := h.handleResumeAgent(map[string]any{"to": a.ID, "project": a.Project}); resp.Error != "" {
			if err := h.store.AgentUpdate(a.ID, map[string]any{"restart_count": a.RestartCount + 1}); err != nil {
				log.Printf("[agent-recovery] count failed resume of %s: %v", a.ID, err)
			}
			log.Printf("[agent-recovery] resume %s failed: %s", a.ID, resp.Error)
			continue
		}
		if err := h.store.ClearOrphanReattachable(a.ID); err != nil {
			log.Printf("[agent-recovery] resumed %s but could not clear the marker: %v", a.ID, err)
			continue
		}
		log.Printf("[agent-recovery] resumed %s (section %q)", a.ID, a.Section)
	}
	if tooOld > 0 {
		log.Printf("[agent-recovery] left %d orphans alone: they stopped more than %s ago", tooOld, orphanResumeWindow)
	}
}

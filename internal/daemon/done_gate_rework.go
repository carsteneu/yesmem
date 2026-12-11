package daemon

import (
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/carsteneu/yesmem/internal/storage"
)

// The DONE attempt an agent collected belongs to the report it wrote and to the work
// that report names. A rework instruction after a DONE ends that attempt: the
// orchestrator asked for work the closed report does not describe. Judged against it,
// every edit becomes a blocked round and the gate escalates an agent that is doing
// exactly what it was told (Learning #130204, live twice on 2026-11-25 and
// 2026-12-01).
//
// The reset below is the one place that ends an attempt. It is driven by the two
// operator channels — relay_agent and resume_agent — and by nothing else: those are
// the moments somebody takes the case back. The agent's own phase updates are
// deliberately not a trigger: they fire from inside the attempt and would erase the
// escalation bound that exists for a correction loop. The daemon's own guards relay
// over their own sockets rather than this handler, so no guard can reset an attempt;
// the scheduler's relay lands on a row that has no attempt to end.
//
// What counts as a NEW DONE is the report's own text, not a phase marker: the gate
// and the ladder stay silent for the report the rework superseded, and the first
// report that differs is judged exactly as before.
//
// The binding is persisted (storage.DONEReworkReset), because it is the one fact the
// next tick cannot re-derive: the report still reads the same, so nothing else tells
// a restarted daemon that this DONE was closed on purpose.
//
// Like every operator lever beside it (stop_agent, resume_agent, relay_agent), the
// reset carries no credential: the daemon trusts its own UID. A relay can therefore
// clear another agent's round counter and lift its escalation — no release, because
// the binding keeps the gate and the delivery away from the closed report, but the
// correction loop can be kept running. That is the same reach a relay already has
// (it can instruct the agent to do anything); it is named here rather than guarded
// with a caller check that `caller_session` could not back.

// verifyReportDigest is the report's fingerprint, and false for a section without
// text. An empty report has no claim to judge: binding it would silence the presence
// check that is supposed to ask for the shape.
func verifyReportDigest(report string) (string, bool) {
	if strings.TrimSpace(report) == "" {
		return "", false
	}
	return digestText(report), true
}

// doneReworkBinding is the digest of the report the agent's DONE attempt was reset
// for. An unreadable store answers "no binding": the gate then judges the report on
// its own evidence, which is the pre-fix behaviour and not a silent suppression.
func (h *Handler) doneReworkBinding(agentID string) (string, bool) {
	if h.store == nil || agentID == "" {
		return "", false
	}
	reset, found, err := h.store.DONEReworkReset(agentID)
	if err != nil {
		log.Printf("[done-verify] agent %s: reading the rework reset failed: %v",
			safeAgentText(agentID), safeAgentText(err.Error()))
		return "", false
	}
	if !found {
		return "", false
	}
	return reset.ReportDigest, true
}

// forgetDONEReworkReset drops the binding once a report other than the superseded one
// is in front of the gate: the new attempt is judged normally, and a binding that
// stayed on record would suppress a DONE nobody reset.
func (h *Handler) forgetDONEReworkReset(agentID string) {
	if h.store == nil {
		return
	}
	if err := h.store.DeleteDONEReworkReset(agentID); err != nil {
		log.Printf("[done-verify] agent %s: dropping the rework reset failed: %v",
			safeAgentText(agentID), safeAgentText(err.Error()))
	}
}

// resetDONEAttempt ends an agent's DONE attempt because a rework instruction
// superseded it. It is idempotent: a second instruction during the same rework
// re-asserts the reset instead of taking effect twice.
func (h *Handler) resetDONEAttempt(agent storage.Agent, trigger string) {
	if h.store == nil || agent.ID == "" {
		return
	}
	// The cheap facts first: most relays land on an agent without a DONE attempt, and
	// reading the report section for those would be a store call with nothing hanging
	// on it.
	if !h.hasDONEAttempt(agent) {
		return
	}
	report, readErr := h.verifyReport(agent)
	reportDigest := ""
	if readErr == nil {
		reportDigest, _ = verifyReportDigest(report)
	}

	// The binding is written before anything is forgotten: a gate tick that runs
	// between the two finds the report already closed and stays quiet, instead of
	// writing a hold that this reset no longer sees.
	if reportDigest != "" {
		if err := h.store.SaveDONEReworkReset(storage.DONEReworkReset{
			AgentID:      agent.ID,
			ReportDigest: reportDigest,
		}); err != nil {
			log.Printf("[done-verify] agent %s: persisting the rework reset failed: %v",
				safeAgentText(agent.ID), safeAgentText(err.Error()))
		}
	}
	// The verdict the old attempt was released with must not be handed out again: an
	// accepted one would release the next DONE of the same text without a run, which
	// is the one thing this reset has to make impossible.
	h.forgetReportVerdicts(agent, reportDigest)
	h.forgetDoneGateVerifyState(agent.ID)
	forgetDoneVerifyLadder(agent.ID)
	// The hold the gate placed belongs to the attempt that just ended. The write is
	// conditional on the row still carrying exactly that pause: a resume that has
	// already moved the row to pending keeps its newer line instead of being told it
	// is running again. A row without a process is not revived here — crashRecovery
	// owns that transition.
	if (heldByVerify(agent) || escalatedHold(agent)) && !agentProcessGone(agent) {
		changed, err := h.store.AgentUpdateIfMatches(agent.ID, "paused", agent.Progress, map[string]any{
			"status": "running",
			"progress": fmt.Sprintf(
				"recovered by DONE-VERIFY-REWORK at %s: a rework instruction after the DONE reset the attempt; the agent works again",
				time.Now().Format("2006-01-02 15:04:05")),
		})
		if err != nil {
			log.Printf("[done-verify] agent %s: lifting the rework hold failed: %v",
				safeAgentText(agent.ID), safeAgentText(err.Error()))
		} else if !changed {
			log.Printf("[done-verify] agent %s: lifting the rework hold skipped: the row moved during the reset",
				safeAgentText(agent.ID))
		}
		resetIdleProtocol(agent.ID)
	}
	log.Printf("[done-verify] agent %s (%s): rework after DONE, DONE attempt reset (%s)",
		safeAgentText(agent.ID), safeAgentText(agent.Section), safeAgentText(trigger))
}

// hasDONEAttempt reports whether there is an attempt for the reset to end: a decision
// the gate reached, a ladder that tracked a DONE claim, the gate's own hold on the
// row, or a binding already on record (a second instruction during the same rework is
// a re-assertion, not a no-op).
func (h *Handler) hasDONEAttempt(agent storage.Agent) bool {
	if h.doneGateVerifyStateFor(agent.ID) != nil {
		return true
	}
	if heldByVerify(agent) || escalatedHold(agent) {
		return true
	}
	if doneVerifyHasState(agent.ID) {
		return true
	}
	_, bound := h.doneReworkBinding(agent.ID)
	return bound
}

// forgetDoneGateVerifyState drops the per-agent attempt state together with the hold
// persisted for it. Both writers stay where they are: the map is the fast path, the
// persisted row is what a restart reads, and a reset that cleared only one of them
// would come back as a hold without a decision.
func (h *Handler) forgetDoneGateVerifyState(agentID string) {
	doneGateVerifyStatesMu.Lock()
	delete(doneGateVerifyStates, agentID)
	doneGateVerifyStatesMu.Unlock()
	h.persistDONEHold(agentID, nil)
}

// forgetReportVerdicts drops every judgement about the report a rework instruction
// superseded. The verdicts were earned for work that has since been replaced, and the
// report text alone would find them again if the tree ever came back to the state
// they judged. The key is the report and the session that has to prove it, and a
// session belongs to one agent, so the delete reaches this agent's judgements.
func (h *Handler) forgetReportVerdicts(agent storage.Agent, reportDigest string) {
	if reportDigest == "" {
		return
	}
	session := agentReportSession(agent)
	doneGateVerifyStatesMu.Lock()
	defer doneGateVerifyStatesMu.Unlock()
	for key, verdict := range doneGateVerdicts {
		if verdict.ReportDigest == reportDigest && verdict.ReportSession == session {
			delete(doneGateVerdicts, key)
		}
	}
}

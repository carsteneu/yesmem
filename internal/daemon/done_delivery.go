package daemon

import (
	"fmt"
	"log"
	"strings"

	"github.com/carsteneu/yesmem/internal/storage"
	"github.com/carsteneu/yesmem/internal/verify"
)

// The delivery side of the DONE contract.
//
// The gate (done_gate_verify.go) keeps an agent from keeping a DONE claim it has not
// proven. This file is the counterpart on the wire, and its first rule is that the
// judgement may hold the verdict back but never the message: a send_to that
// announces DONE is stored and delivered like every other message. What the verdict
// decides is the line the payload arrives with — "verdict: accepted (pre-check)" for
// a release, "verdict: WITHHELD (...)" with the reason and the command for anything
// else.
//
// The earlier shape of this contract dropped the payload and answered the sender with
// a refusal, which read like a failed send and lost the handoff whenever the agent
// had already stopped (a loop agent's fourth round, 2026-11-19: its DONE sat in the
// scratchpad and never reached the orchestrator). Nothing is dropped now. A message
// that does not announce DONE still costs one prefix test and passes untouched, and
// the decision itself is a lookup, never a run: the expensive check belongs to
// verify_claims, whose judgement this path reuses.

// doneDeliveryMarkers are the two shapes a Phase 6 announcement takes: the marker
// line the skill prescribes ("[DONE] [DEPLOY: ...]") and the plain sentence the
// spawn prompt asks for ("DONE: Section '...' is complete."). They are matched
// case-sensitively, at the front of the message and nowhere else: prose that
// mentions the word is not a DONE claim, and a lowercase "done:" is not one
// either. A DONE this test misses is still caught by the gate's next tick, which
// reads the scratchpad; the delivery path is the fast lane, not the only one.
var doneDeliveryMarkers = []string{"[DONE]", "DONE:"}

// doneDeliveryVerdictLine is what a released DONE carries besides the sender's own
// text. The orchestrator reads the DONE and the fact that a verdict backs it in one
// delivery, which is why the release needs no second message.
const doneDeliveryVerdictLine = "verdict: accepted (pre-check)"

// isDONEPayload reports whether a message body announces DONE. The marker has to
// sit at the front of the trimmed text: blank lines in front of it are still a
// DONE, prose that mentions the word is not, and a lowercase "done:" is not one
// either. The trim covers the Unicode spaces a copy-paste or a rich editor
// leaves in front of a line (NBSP, BOM, zero-width space), because those are
// invisible to the sender who thinks the marker is at the front.
func isDONEPayload(content string) bool {
	trimmed := strings.TrimLeft(content, " \t\r\n\u00a0\ufeff\u200b")
	for _, marker := range doneDeliveryMarkers {
		if strings.HasPrefix(trimmed, marker) {
			return true
		}
	}
	return false
}

// doneDelivery is the outcome for one send_to: the payload as it leaves the daemon,
// and what the sender has to read about its own DONE.
type doneDelivery struct {
	content string
	// withheld marks a DONE whose verdict did not release it. The payload travels
	// anyway; the flag only tells handleSendTo that the sender is owed more than the
	// plain delivery receipt.
	withheld bool
	// notice is the sender-facing answer for a withheld verdict: what arrived, what
	// is missing, and the command that produces it.
	notice string
}

// settleDONEDelivery is the hook handleSendTo runs before it stores anything. It
// returns the payload to deliver — annotated, never dropped — and the notice the
// sender reads instead of a plain receipt.
func (h *Handler) settleDONEDelivery(resolved, caller, content string) doneDelivery {
	delivered := doneDelivery{content: content}
	agent := h.agentForDONEDelivery(resolved, caller, content)
	if agent == nil {
		return delivered
	}

	// The verdict is looked up before anything else, escalation included: a row that
	// already left the loop is released by a verdict for the state in front of it,
	// and only a case without one is delivered under the escalation marker.
	repo := agent.WorkDir
	if repo == "" {
		repo = agent.Project
	}
	report, readErr := h.verifyReport(*agent)
	if readErr != nil {
		// The report is unknown rather than absent. That is the infrastructure gap
		// the gate reports as such, and it is no licence to release a DONE that
		// nothing was checked against. The key is the gate's own for the same read
		// error, so its next tick recognises the block instead of placing another.
		context := h.verifyContextFor(*agent, repo, "")
		context.key = verifyFingerprint(repo, readErr.Error(), context.reportSession, "",
			context.head, context.worktree, context.planRevision, context.branch)
		return h.refuseDONE(*agent, context, doneRefusal{
			kind:     "environment",
			reason:   fmt.Sprintf("the report section %s could not be read: %v", verifyReportSection(agent.Section), readErr),
			decision: "environment",
		}, content)
	}

	context := h.verifyContextFor(*agent, repo, report)
	// The report a rework instruction superseded is closed: its DONE is neither
	// released nor counted, because the work the orchestrator asked for is not
	// described by it. The payload still leaves — with a line that says so — and the
	// sender learns it owes a new report. Without this the delivery path would hand
	// the old report its old release (or a fresh defect round) while the gate stays
	// silent about the same text.
	if binding, bound := h.doneReworkBinding(agent.ID); bound {
		if digest, hasText := verifyReportDigest(report); hasText && binding == digest {
			return h.deliverSupersededDONE(*agent, content)
		}
	}
	if len(verify.ParseReport(report)) == 0 {
		// A report without a claim has nothing a verdict could be about, so no
		// lookup would ever match it. Answering the shape is the whole help.
		empty := strings.TrimSpace(report) == ""
		reason := "the report states no claim, so there is nothing to verify"
		if empty {
			reason = "the report section carries no text, so there is nothing to verify"
		}
		return h.refuseDONE(*agent, context, doneRefusal{
			kind:        "defect",
			reason:      reason,
			reportEmpty: empty,
			noClaims:    !empty,
			decision:    presenceDecision(context),
		}, content)
	}

	verdict, inFlight := h.verdictAndRun(context.key)
	if verdict == nil && inFlight {
		// The pre-check is running right now. That is not a rejected attempt: the
		// gate holds the agent on the same state without counting a round, and this
		// path answers the same way, so three impatient sends cannot escalate a
		// report nobody has judged yet.
		return h.withholdDONEForRunningPrecheck(*agent, context, content)
	}
	if verdict == nil {
		return h.refuseDONE(*agent, context, doneRefusal{
			kind:     "defect",
			reason:   "no verdict exists for this report: a DONE is delivered only after the pre-check",
			stale:    h.staleReasonFor(*agent, context),
			decision: verdictDecision(nil),
		}, content)
	}
	switch {
	case verdict.Mode != doneVerifyRequiredMode():
		// A judgement under a weaker rule set judged fewer classes, so its
		// acceptance proves less than the DONE gate promises.
		return h.refuseDONE(*agent, context, doneRefusal{
			kind:     "defect",
			reason:   fmt.Sprintf("the pre-check judged this report as %s, the DONE gate needs %s", verdict.Mode, doneVerifyRequiredMode()),
			decision: verdictDecision(verdict),
			basis:    verdict,
		}, content)
	case verdict.Status != doneVerifyAccepted:
		// The run said no. Its class and findings are what the sender has to act
		// on, so they travel with the notice instead of a summary of them.
		reason := verdict.Reason
		if reason == "" {
			reason = fmt.Sprintf("the pre-check refused this report as %s", verdict.Kind)
		}
		return h.refuseDONE(*agent, context, doneRefusal{
			kind:     verdict.Kind,
			reason:   reason,
			decision: verdictDecision(verdict),
			basis:    verdict,
		}, content)
	}

	h.recordDONEDelivered(*agent, context, verdict)
	delivered.content = content + "\n" + doneDeliveryVerdictLine
	return delivered
}

// withholdDONEForRunningPrecheck delivers a DONE whose pre-check is still running.
// The run is not a rejection, so no round is counted; the note says the verdict is
// on its way, and the payload is already in the orchestrator's hands.
func (h *Handler) withholdDONEForRunningPrecheck(agent storage.Agent, context verifyContext, content string) doneDelivery {
	state := h.pendingPrecheckState(agent, context, h.doneGateVerifyStateFor(agent.ID))
	recordVerdictNotice(state)
	h.replaceDoneGateVerifyState(agent.ID, state)
	h.pauseAgent(agent.ID, doneVerifyPendingHoldReason)
	return doneDelivery{
		content:  content + "\n" + withheldVerdictNote(state),
		withheld: true,
		notice:   doneVerifyDeliveredWithheldMessage(agent, state),
	}
}

// doneSupersededNote is the line a DONE carries when the report it speaks about was
// closed by a rework instruction. It names what happened instead of a verdict, so no
// reader mistakes the message for a release or for a refusal of the work.
const doneSupersededNote = "verdict: SUPERSEDED (rework) — this report was closed by a rework instruction, so nothing was verified for it and nothing was counted"

// deliverSupersededDONE answers a DONE about the report a rework instruction closed.
// It counts no round and places no hold: the agent is already working on that
// instruction, and the next report is judged on its own. The sender still learns that
// the message arrived and the verdict did not.
func (h *Handler) deliverSupersededDONE(agent storage.Agent, content string) doneDelivery {
	return doneDelivery{
		content:  content + "\n" + doneSupersededNote,
		withheld: true,
		notice: fmt.Sprintf(
			"DONE delivered under verdict: SUPERSEDED (rework): the report section %s is the one a rework instruction closed. Nothing was counted and no hold was placed; report again after the work and the new report is judged on its own.",
			safeAgentText(verifyReportSection(agent.Section))),
	}
}

// staleReasonFor names the fact that moved since the last judgement, so a block
// can say what to look at instead of claiming nothing was ever checked. The
// agent's own last state is the closest witness; a verdict about this same report
// may exist without one (the plan, the tree or the branch moved before the first
// DONE), and then the registry is.
func (h *Handler) staleReasonFor(agent storage.Agent, context verifyContext) string {
	basis := h.doneGateVerifyStateFor(agent.ID)
	if basis == nil {
		basis = h.verdictForSameReport(context)
	}
	return staleBecause(basis, context)
}

// doneRefusal is one answer of the delivery check: why the DONE was not released and
// the decision the gate would reach for the same report. Carrying the decision
// keeps the two entry points on one verdict: a tick that lands afterwards finds
// its own decision already stored, so it pauses and announces nothing again.
type doneRefusal struct {
	kind        string
	reason      string
	stale       string
	reportEmpty bool
	noClaims    bool
	decision    string
	basis       *doneGateVerifyState
}

// refuseDONE records the refusal on the agent's row and renders both answers: the
// payload leaves with the reason written into it, and the sender reads what the
// orchestrator has and what it still owes. The agent stays held either way.
func (h *Handler) refuseDONE(agent storage.Agent, context verifyContext, refusal doneRefusal, content string) doneDelivery {
	previous := h.doneGateVerifyStateFor(agent.ID)
	state := &doneGateVerifyState{
		Fingerprint:     context.key,
		Status:          doneVerifyBlocked,
		Kind:            refusal.kind,
		Reason:          refusal.reason,
		StaleBecause:    refusal.stale,
		ReportEmpty:     refusal.reportEmpty,
		NoClaims:        refusal.noClaims,
		AwaitingVerdict: refusal.basis == nil,
		DecisionSig:     refusal.decision,
		ReportDigest:    context.reportDigest,
		Head:            context.head,
		Worktree:        context.worktree,
		Branch:          context.branch,
		PlanRevision:    context.planRevision,
		ReportSession:   context.reportSession,
		Precondition:    verifyClaimsCommand(agent, context.repo),
	}
	if state.Kind == "" {
		state.Kind = "defect"
	}
	if refusal.basis != nil {
		state.Findings = refusal.basis.Findings
		state.ProfileInitHint = refusal.basis.ProfileInitHint
		state.Bound = refusal.basis.Bound
		state.Consumed = refusal.basis.Consumed
	}
	// The escalation survives the state map: after a restart the status line is the
	// only witness, so a row that still carries the marker is delivered under it and
	// not counted as a fresh first round. It does not survive the orchestrator: a row
	// this gate no longer holds was released, and a release is the orchestrator
	// answering — the same rule attemptRounds applies to the round count.
	escalated := escalatedHold(agent) ||
		(previous != nil && previous.Escalated && heldByVerify(agent))
	switch {
	case previous != nil && previous.Fingerprint == context.key && previous.DecisionSig == state.DecisionSig:
		// The round belongs to the decision, not to the message: the same refusal
		// about the same report is one rejected attempt however often it is sent, and
		// the gate would count it once on its own tick. Without this, one failed
		// correction escalated the case because both entry points counted it.
		state.BlockedRounds = previous.BlockedRounds
		state.ProfileMissingRounds = previous.ProfileMissingRounds
		state.RoundNotes = previous.RoundNotes
		state.Escalated = previous.Escalated
	case escalated:
		// The case already left the loop. A correction that earned no accepted
		// verdict is delivered under the escalation, not counted as a fourth round:
		// the orchestrator decides, and a count past the escalation limit would say
		// it had not.
		if previous != nil {
			state.BlockedRounds = previous.BlockedRounds
			state.ProfileMissingRounds = previous.ProfileMissingRounds
			state.RoundNotes = previous.RoundNotes
		} else if state.Kind == doneVerifyKindProfileMissing {
			// Only the status line is left after a restart. It says the attempt
			// escalated, so the counter that applies reads its limit and no extra
			// round is invented.
			state.ProfileMissingRounds = profileMissingEscalateAfter
		} else {
			// Only the status line is left after a restart. It says the attempt
			// escalated, so the count is the limit and no fourth round is invented.
			state.BlockedRounds = doneVerifyEscalateAfter
		}
		state.Escalated = true
	default:
		countBlockedRound(state, attemptRounds(agent, previous))
	}
	// The verdict travels inside the DONE, so the notice is paid by that delivery:
	// the state is marked as told and the gate's next tick finds nothing to announce.
	recordVerdictNotice(state)
	h.replaceDoneGateVerifyState(agent.ID, state)
	h.holdWithheldDONE(agent, state)
	return doneDelivery{
		content:  content + "\n" + withheldVerdictNote(state),
		withheld: true,
		notice:   doneVerifyDeliveredWithheldMessage(agent, state),
	}
}

// holdWithheldDONE keeps the attempt held after its DONE left under a note. The
// message is delivered, the judgement is not: the agent stays paused until a verdict
// releases it, and the status line is what a restart reads.
func (h *Handler) holdWithheldDONE(agent storage.Agent, state *doneGateVerifyState) {
	if state.Escalated {
		// The delivery path and the gate's third round reach the same place; the log
		// line is what makes a case traceable whichever entry point escalated it.
		log.Printf("[done-verify] agent %s (%s) ESCALATED after %d blocked rounds", safeAgentText(agent.ID), safeAgentText(agent.Section), roundsUsed(state))
		h.pauseAgent(agent.ID, fmt.Sprintf(
			"DONE-VERIFY-BLOCKED (%s, escalated): %d blocked rounds on the same attempt; the orchestrator decides, the agent waits",
			safeAgentText(state.Kind), state.BlockedRounds))
		return
	}
	h.pauseAgent(agent.ID, fmt.Sprintf("DONE-VERIFY-BLOCKED (%s): %s", safeAgentText(state.Kind), safeAgentText(state.Reason)))
}

// withheldVerdictMarker names the withheld verdict in one bracketed phrase, the
// shape the skill documents: class, escalation, round.
func withheldVerdictMarker(state *doneGateVerifyState) string {
	kind := state.Kind
	if kind == "" {
		kind = doneVerifyPending
	}
	parts := []string{safeAgentText(kind)}
	if state.Escalated {
		parts = append(parts, "escalated")
	}
	used, limit := roundsOf(state)
	parts = append(parts, fmt.Sprintf("Runde %d/%d", used, limit))
	return "WITHHELD (" + strings.Join(parts, ", ") + ")"
}

// withheldVerdictNote is the annotation a withheld DONE carries into the
// orchestrator's inbox. It replaces the separate DONE-WITHHELD notice: the reader
// has the DONE and the reason it was not released in one message, and never a second
// report about it. The findings and the command are printed in full, because the
// reader has to be able to act on this message itself.
func withheldVerdictNote(state *doneGateVerifyState) string {
	// The reason the reader can act on: a running pre-check is not a rejection, and a
	// verdict that no longer applies is not a missing one — naming what moved is the
	// difference between "run the check again" and "nothing was ever checked".
	reason := state.Reason
	switch {
	case state.Status == doneVerifyPending:
		reason = "the pre-check for this report is running; the verdict decides"
	case state.StaleBecause != "":
		reason = "the stored verdict does not apply: " + state.StaleBecause
	}
	var builder strings.Builder
	builder.WriteString("verdict: ")
	builder.WriteString(withheldVerdictMarker(state))
	builder.WriteString(": ")
	builder.WriteString(safeAgentText(reason))
	builder.WriteString("\nthe agent is held until a verdict releases it; the orchestrator decides.")
	if state.Escalated {
		// The rounds are the escalation's substance: without them the note would say
		// "escalated" and hide what was tried.
		for index, note := range state.RoundNotes {
			builder.WriteString(fmt.Sprintf("\n  %d. %s", index+1, safeAgentText(note)))
		}
		builder.WriteString("\n  " + escalateOpenQuestion(state))
	}
	builder.WriteString(findingLines(state.Findings))
	if state.Precondition != "" {
		// The command is built from the agent row, whose work directory is not
		// filtered at spawn time (done_hold_watchdog.go does the same for the same
		// reason): a newline in it would open a second line in the reader's inbox.
		builder.WriteString("\n  " + safeAgentText(state.Precondition))
	}
	return builder.String()
}

// doneVerifyDeliveredWithheldMessage is the sender-facing answer of a withheld DONE.
// The first line is the honest part the old refusal got wrong: the payload left. The
// rest is what the agent is held for — the findings and the command that produces the
// verdict, the same text the gate prints, so the agent does not have to be told
// twice in two shapes.
func doneVerifyDeliveredWithheldMessage(agent storage.Agent, state *doneGateVerifyState) string {
	head := "Zugestellt mit Vermerk " + withheldVerdictMarker(state) + ". Der Orchestrator hat den DONE; "
	switch {
	case state.Escalated:
		// The case left the loop: nothing is asked of the agent but waiting.
		head += "er entscheidet. Warte. Kein sleep, kein Polling."
		return head + "\n" + doneVerifyBlockedMessage(agent, state)
	case state.Status == doneVerifyPending:
		// The run is still working, so the instruction is the one the hold gives.
		head += "der Halt bleibt, bis das Urteil da ist."
		return head + "\n" + doneVerifyFrozenPrompt
	}
	head += "der Halt bleibt, bis ein Urteil ihn loest."
	return head + "\n" + doneVerifyBlockedMessage(agent, state)
}

// findingLines renders the verdict's findings as the numbered list both notices
// carry. Empty findings are no line at all: a header without a finding reads as
// a truncated message.
func findingLines(findings []verifyClaimFinding) string {
	if len(findings) == 0 {
		return ""
	}
	var builder strings.Builder
	for index, finding := range findings {
		if index == maxReportedFindings {
			break
		}
		builder.WriteString(fmt.Sprintf("\n  %d. %s %s: %s",
			index+1, safeAgentText(finding.Kind), safeAgentText(finding.Status), safeAgentText(finding.Reason)))
		if finding.Command != "" {
			builder.WriteString(fmt.Sprintf("\n     check (from the report): %s", safeAgentText(finding.Command)))
		}
	}
	return builder.String()
}

// recordDONEDelivered stores the released verdict on the agent row the same way
// the gate does when it reads an accepted verdict. The tick that follows finds the
// decision taken and its notice paid, so it releases nothing twice: the
// orchestrator has the DONE with its verdict line, and the status line is the
// second half of the state change.
func (h *Handler) recordDONEDelivered(agent storage.Agent, context verifyContext, verdict *doneGateVerifyState) {
	state := *verdict
	state.Fingerprint = context.key
	state.ReportDigest = context.reportDigest
	state.Head = context.head
	state.Worktree = context.worktree
	state.Branch = context.branch
	state.PlanRevision = context.planRevision
	state.ReportSession = context.reportSession
	state.Precondition = ""
	state.StaleBecause = ""
	state.AwaitingVerdict = false
	state.Reused = true
	state.DecisionSig = verdictDecision(verdict)
	state.BlockedRounds = 0
	state.ProfileMissingRounds = 0
	state.RoundNotes = nil
	state.Escalated = false
	recordVerdictNotice(&state)
	h.replaceDoneGateVerifyState(agent.ID, &state)
	if agent.Status == "paused" && heldByVerify(agent) && !agentProcessGone(agent) {
		// Only this gate's own hold is lifted. Another guard's pause (idle,
		// stagnation, done-guard) has its own reason and its own recovery, and a
		// row whose process is gone belongs to crashRecovery: flipping it to
		// running would announce a live agent that nothing backs.
		h.unpauseAgent(agent.ID, "done-delivery", "the DONE payload was delivered on the pre-check's verdict")
	}
}

// agentForDONEDelivery resolves the row a DONE payload can be judged against, or
// nil when this message is not the loop's DONE.
//
// The identity is the daemon's proven caller, the same one the implicit ACK uses.
// It is asserted by the client: the socket is same-UID and send_to's sender label
// never was a credential, so a caller that knows another agent's session can act on
// that agent's row here exactly as it could elsewhere on this socket. This function
// takes the free `sender` parameter into no decision at all, and a caller that
// proves nothing is not judged; the gate's tick remains the backstop.
func (h *Handler) agentForDONEDelivery(resolved, caller, content string) *storage.Agent {
	if h.store == nil || !isDONEPayload(content) {
		return nil
	}
	if !h.doneVerifyEnabled() {
		return nil
	}
	if caller == "" {
		log.Printf("[done-delivery] DONE payload for %q not settled: the caller proved no session", safeAgentText(resolved))
		return nil
	}
	agent, err := h.store.AgentGetAnyBySession(caller)
	if err != nil || agent == nil {
		return nil
	}
	if !isLoopSection(agent.Section) {
		// Every spawned agent announces its handover in this shape, and a report
		// section is what makes a verdict possible. Judging a section the loop never
		// writes would put a verdict note on a working handover.
		return nil
	}
	if !sameChannelAddress(resolved, agent.CallerSession) {
		// The orchestrator is the reader this judges. A DONE addressed to a peer is
		// not the delivery the contract is about.
		return nil
	}
	return agent
}

// isLoopSection reports whether a section belongs to the loop family whose DONE
// contract this is. yesresearch sections share the verify contract (the skill has
// them write a <section>-verify report) while having no gate tick of their own.
func isLoopSection(section string) bool {
	return strings.HasPrefix(section, loopSectionPrefix) || strings.HasPrefix(section, "yesresearch-")
}

// sameChannelAddress compares two addresses in their stored form.
func sameChannelAddress(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	return storage.CanonicalAddress(a) == storage.CanonicalAddress(b)
}

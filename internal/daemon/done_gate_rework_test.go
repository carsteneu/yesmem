package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carsteneu/yesmem/internal/storage"
)

// claudeProcCmdlineStub attributes a claude cmdline to the test's own PID: the row
// has to pass isAgentProcess, or the gate reads it as a dead process and skips the
// release it is supposed to perform.
const claudeProcCmdlineStub = "/home/tester/.local/bin/claude\x00--resume\x00sess-rework"

// reworkAgent is the row shape the rework tests need: a yesloop agent whose report
// claims a DONE. The backend is claude on purpose — resuming an opencode row binds
// a session from opencode's own database, which a test must not touch.
func reworkAgent(t *testing.T, s *storage.Store, id, repo, report string) storage.Agent {
	t.Helper()
	const project = "testproj"
	section := "yesloop-" + id
	if err := s.AgentCreate(storage.Agent{
		ID:            id,
		Project:       project,
		Section:       section,
		SessionID:     "sess-" + id,
		PID:           testPID,
		Status:        "running",
		Backend:       "claude",
		SockPath:      "/nonexistent/" + id + ".sock",
		CallerSession: "caller-" + id,
		WorkDir:       repo,
	}); err != nil {
		t.Fatalf("AgentCreate: %v", err)
	}
	content := doneClaimContent(t, s, project, section, report)
	if err := s.ScratchpadWrite(project, section, content, ""); err != nil {
		t.Fatalf("ScratchpadWrite: %v", err)
	}
	stubProcCmdline(t, claudeProcCmdlineStub)
	agent, err := s.AgentGet(id)
	if err != nil {
		t.Fatalf("AgentGet: %v", err)
	}
	return *agent
}

// releaseTheDone drives the gate until the report's accepted verdict released the
// agent, which is the state a rework instruction arrives in.
func releaseTheDone(t *testing.T, h *Handler, s *storage.Store, agent storage.Agent, report string) storage.Agent {
	t.Helper()
	acceptedVerdict(t, h, agent, report)
	if !h.gateDoneVerify(agent, h.readAgentScratchpad(agent)) {
		t.Fatal("gateDoneVerify = false, want true: the DONE claim is in scope")
	}
	released, err := s.AgentGet(agent.ID)
	if err != nil {
		t.Fatalf("AgentGet: %v", err)
	}
	if released.Status != "running" {
		t.Fatalf("status = %q, want running: the accepted verdict releases the agent", released.Status)
	}
	return *released
}

// A rework instruction after a DONE starts a new attempt. The work the orchestrator
// asked for is not the report the DONE closed, so the gate does not judge that
// report again, counts no blocked round for the rework and never escalates the agent
// away from the work it was just given (Learning #130204, live twice).
func TestReworkRelayAfterDoneDoesNotCountBlockedRounds(t *testing.T) {
	resetDoneGuardState()
	resetDoneGateVerifyStates()
	resetGateSelfRuns()
	h, s := mustHandler(t)
	repo, _, _ := claimsRepo(t)
	report := "[COMMIT: " + strings.Repeat("0", 40) + "]\n"

	const id = "rework-relay"
	agent := reworkAgent(t, s, id, repo, report)
	startFakeInjectSocket(t, los24dAgentSock(t, h, id)+".inject")
	agent = releaseTheDone(t, h, s, agent, report)
	notices := orchestratorNotices(t, s, agent.CallerSession)

	if resp := h.handleRelayAgent(map[string]any{"to": id, "content": "add the missing test"}); resp.Error != "" {
		t.Fatalf("relay: %s", resp.Error)
	}

	// Every edit moves the working tree, which is a state the old verdict never
	// judged. Three of them is exactly what used to escalate.
	row := agent
	for i := 0; i < doneVerifyEscalateAfter; i++ {
		name := filepath.Join(repo, fmt.Sprintf("rework-%d.go", i))
		if err := os.WriteFile(name, []byte("package rework\n"), 0o644); err != nil {
			t.Fatalf("write rework: %v", err)
		}
		handled := h.gateDoneVerify(row, h.readAgentScratchpad(row))
		state := h.doneGateVerifyStateFor(id)
		if state != nil && (state.BlockedRounds != 0 || state.ProfileMissingRounds != 0 || state.Escalated) {
			t.Fatalf("state after rework tick %d = %+v, want no rounds and no escalation", i+1, state)
		}
		after, err := s.AgentGet(id)
		if err != nil {
			t.Fatalf("AgentGet: %v", err)
		}
		if after.Status != "running" {
			t.Fatalf("status after rework tick %d = %q, want running: the agent works on the rework", i+1, after.Status)
		}
		if handled {
			t.Fatalf("gateDoneVerify = true on rework tick %d, want false: the report is the one the rework superseded", i+1)
		}
		row = *after
	}
	if escalatedHold(row) {
		t.Errorf("progress = %q, want no escalation for work the orchestrator asked for", row.Progress)
	}
	if got := orchestratorNotices(t, s, agent.CallerSession); got != notices {
		t.Errorf("notices = %d, want %d: a rework tick says nothing to the orchestrator", got, notices)
	}
}

// A resume after a DONE is a new attempt as well. The old report must not be handed
// its old release a second time — neither by the gate's release path nor as a
// DONE-VERIFIED notice for a DONE the orchestrator just superseded.
func TestResumeAfterDoneDoesNotVerifyTheOldDone(t *testing.T) {
	resetDoneGuardState()
	resetDoneGateVerifyStates()
	resetGateSelfRuns()
	h, s := mustHandler(t)
	repo, _, _ := claimsRepo(t)
	report := "[COMMIT: " + strings.Repeat("0", 40) + "]\n"

	const id = "rework-resume"
	agent := reworkAgent(t, s, id, repo, report)
	startFakeInjectSocket(t, los24dAgentSock(t, h, id)+".inject")
	agent = releaseTheDone(t, h, s, agent, report)
	notices := orchestratorNotices(t, s, agent.CallerSession)

	if err := s.AgentUpdate(id, map[string]any{"status": "stopped", "pid": 0}); err != nil {
		t.Fatalf("AgentUpdate: %v", err)
	}
	if resp := h.handleResumeAgent(map[string]any{"to": id}); resp.Error != "" {
		t.Fatalf("resume: %s", resp.Error)
	}

	resumed, err := s.AgentGet(id)
	if err != nil {
		t.Fatalf("AgentGet: %v", err)
	}
	if h.gateDoneVerify(*resumed, h.readAgentScratchpad(*resumed)) {
		t.Fatal("gateDoneVerify = true after the resume, want false: the old report was superseded")
	}
	if got := orchestratorNotices(t, s, agent.CallerSession); got != notices {
		t.Errorf("notices after the resume = %d, want %d: no second DONE-VERIFIED for the old report", got, notices)
	}
	if escalatedHold(*resumed) || strings.HasPrefix(resumed.Progress, "paused: DONE-VERIFY") {
		t.Errorf("progress = %q, want no DONE hold on a resumed row", resumed.Progress)
	}
}

// The reset is bound to the report it superseded, not to the agent forever: the new
// attempt's report is judged like any other, and its verdict releases the agent.
func TestNewDoneAfterReworkIsJudgedNormally(t *testing.T) {
	resetDoneGuardState()
	resetDoneGateVerifyStates()
	resetGateSelfRuns()
	h, s := mustHandler(t)
	repo, head, _ := claimsRepo(t)
	report := "[COMMIT: " + strings.Repeat("0", 40) + "]\n"

	const id = "rework-newdone"
	agent := reworkAgent(t, s, id, repo, report)
	startFakeInjectSocket(t, los24dAgentSock(t, h, id)+".inject")
	agent = releaseTheDone(t, h, s, agent, report)
	notices := orchestratorNotices(t, s, agent.CallerSession)

	if resp := h.handleRelayAgent(map[string]any{"to": id, "content": "commit it and report again"}); resp.Error != "" {
		t.Fatalf("relay: %s", resp.Error)
	}

	// The new attempt commits its rework and writes the report that names it.
	newReport := "[COMMIT: " + head + "]\n"
	writeReport(t, s, agent, newReport)
	acceptedVerdict(t, h, agent, newReport)
	if !h.gateDoneVerify(agent, h.readAgentScratchpad(agent)) {
		t.Fatal("gateDoneVerify = false, want true: a new report is in scope again")
	}
	state := h.doneGateVerifyStateFor(id)
	if state == nil || state.Status != doneVerifyAccepted || !state.Reused {
		t.Fatalf("state = %+v, want the new report released on its verdict", state)
	}
	if got := orchestratorNotices(t, s, agent.CallerSession); got != notices+1 {
		t.Errorf("notices = %d, want %d: the new DONE is announced once", got, notices+1)
	}
}

// The reset is a fact about the attempt, not about the process that learned it: a
// restart in the middle of the rework must not put the gate back in front of the
// report the orchestrator closed.
func TestReworkResetSurvivesADaemonRestart(t *testing.T) {
	resetDoneGateVerifyStates()
	resetDoneVerifyState()
	h, s := mustFileHandler(t)
	repo, _, _ := claimsRepo(t)
	report := "[COMMIT: " + strings.Repeat("0", 40) + "]\n"

	const id = "rework-restart"
	agent := reworkAgent(t, s, id, repo, report)
	startFakeInjectSocket(t, los24dAgentSock(t, h, id)+".inject")
	agent = releaseTheDone(t, h, s, agent, report)
	if resp := h.handleRelayAgent(map[string]any{"to": id, "content": "add the missing test"}); resp.Error != "" {
		t.Fatalf("relay: %s", resp.Error)
	}
	if _, found, err := s.DONEReworkReset(id); err != nil || !found {
		t.Fatalf("DONEReworkReset: found=%v err=%v: the reset left no persisted witness", found, err)
	}

	// The restart: a new handler, the same store, no in-memory state.
	resetDoneGateVerifyStates()
	resetDoneVerifyState()
	restarted := NewHandler(s, nil)
	restarted.dataDir = t.TempDir()
	restarted.disableAgentProcesses = true
	if err := os.WriteFile(filepath.Join(repo, "rework.go"), []byte("package rework\n"), 0o644); err != nil {
		t.Fatalf("write rework: %v", err)
	}
	row, err := s.AgentGet(id)
	if err != nil {
		t.Fatalf("AgentGet: %v", err)
	}

	if restarted.gateDoneVerify(*row, restarted.readAgentScratchpad(*row)) {
		t.Fatal("gateDoneVerify = true after the restart, want false: the report is the one the rework superseded")
	}
	if state := restarted.doneGateVerifyStateFor(id); state != nil {
		t.Fatalf("state = %+v, want no state: a restarted daemon must not judge the closed report", state)
	}
	if row.Status != "running" {
		t.Errorf("status = %q, want running: the agent works on the rework", row.Status)
	}
}

// The done-verify ladder reads the same report: while the superseded text stands, its
// DONE claim is not new work, and relaying "prove all seven phases" into an agent that
// was just sent back to Phase 3 would contradict the orchestrator.
func TestReworkRelaySilencesTheDoneVerifyLadder(t *testing.T) {
	resetDoneGateVerifyStates()
	resetDoneVerifyState()
	h, s := mustHandler(t)
	repo, _, _ := claimsRepo(t)
	report := "[COMMIT: " + strings.Repeat("0", 40) + "]\n"

	const id = "rework-ladder"
	agent := reworkAgent(t, s, id, repo, report)
	rec := startFakeInjectSocket(t, los24dAgentSock(t, h, id)+".inject")
	agent = releaseTheDone(t, h, s, agent, report)
	if resp := h.handleRelayAgent(map[string]any{"to": id, "content": "add the missing test"}); resp.Error != "" {
		t.Fatalf("relay: %s", resp.Error)
	}
	waitForWrite(t, rec, "add the missing test")
	before := len(contentWrites(rec))

	h.checkOneDoneVerify(agent)
	if got := len(contentWrites(rec)); got != before {
		t.Fatalf("the ladder relayed into the rework: %d writes, want %d: %v", got, before, contentWrites(rec))
	}
	if doneVerifyHasState(id) {
		t.Error("the ladder registered the superseded claim as a new one")
	}

	// A new report is a new attempt: the ladder claims it again.
	writeReport(t, s, agent, "[COMMIT: "+strings.Repeat("a", 40)+"]\n")
	h.checkOneDoneVerify(agent)
	if !doneVerifyHasState(id) {
		t.Fatal("the ladder ignored a report that differs from the superseded one")
	}
	waitForWrite(t, rec, "Hast du wirklich")
}

// The binding is bound to the report it names: once that report is replaced, the
// row goes and the new DONE is judged on its own. A binding that stayed would
// suppress a DONE nobody reset.
func TestNewReportDropsTheReworkReset(t *testing.T) {
	resetDoneGateVerifyStates()
	h, s := mustHandler(t)
	repo, head, _ := claimsRepo(t)
	report := "[COMMIT: " + strings.Repeat("0", 40) + "]\n"

	const id = "rework-binding"
	agent := reworkAgent(t, s, id, repo, report)
	startFakeInjectSocket(t, los24dAgentSock(t, h, id)+".inject")
	agent = releaseTheDone(t, h, s, agent, report)
	if resp := h.handleRelayAgent(map[string]any{"to": id, "content": "commit it and report again"}); resp.Error != "" {
		t.Fatalf("relay: %s", resp.Error)
	}

	newReport := "[COMMIT: " + head + "]\n"
	writeReport(t, s, agent, newReport)
	acceptedVerdict(t, h, agent, newReport)
	if !h.gateDoneVerify(agent, h.readAgentScratchpad(agent)) {
		t.Fatal("gateDoneVerify = false, want true: a new report is in scope again")
	}
	if _, found, err := s.DONEReworkReset(id); err != nil || found {
		t.Fatalf("DONEReworkReset: found=%v err=%v, want the binding gone with the report it named", found, err)
	}
}

// A DONE about the closed report is delivered, not judged: no round, no hold. The
// sender reads that the message arrived and the verdict did not, so it knows it owes
// a new report instead of believing the rework was accepted.
func TestSupersededDoneIsDeliveredWithoutAVerdict(t *testing.T) {
	resetDoneGateVerifyStates()
	h, s := mustHandler(t)
	repo, _, _ := claimsRepo(t)
	report := "[COMMIT: " + strings.Repeat("0", 40) + "]\n"

	const id = "rework-superseded-done"
	agent := reworkAgent(t, s, id, repo, report)
	startFakeInjectSocket(t, los24dAgentSock(t, h, id)+".inject")
	agent = releaseTheDone(t, h, s, agent, report)
	if resp := h.handleRelayAgent(map[string]any{"to": id, "content": "add the missing test"}); resp.Error != "" {
		t.Fatalf("relay: %s", resp.Error)
	}

	notice := senderNotice(t, sendDONE(t, h, agent, doneDeliveryPayload))
	if !strings.Contains(notice, "SUPERSEDED") {
		t.Errorf("notice = %q, want the superseded verdict named", notice)
	}
	after, err := s.AgentGet(id)
	if err != nil {
		t.Fatalf("AgentGet: %v", err)
	}
	if after.Status != "running" {
		t.Fatalf("status = %q, want running: a superseded DONE places no hold", after.Status)
	}
	if state := h.doneGateVerifyStateFor(id); state != nil {
		t.Fatalf("state = %+v, want no state: nothing is counted for the closed report", state)
	}
	if holds, err := s.DONEHolds(); err != nil || len(holds) != 0 {
		t.Fatalf("holds = %+v err=%v, want none", holds, err)
	}
}

// An empty report has no claim to judge. Binding it would silence the presence check
// that asks the agent for the shape, so the reset leaves it unbound.
func TestReworkWithAnEmptyReportStillAsksForTheShape(t *testing.T) {
	resetDoneGateVerifyStates()
	h, s := mustHandler(t)
	repo, _, _ := claimsRepo(t)
	report := "[COMMIT: " + strings.Repeat("0", 40) + "]\n"

	const id = "rework-empty-report"
	agent := reworkAgent(t, s, id, repo, report)
	startFakeInjectSocket(t, los24dAgentSock(t, h, id)+".inject")
	agent = releaseTheDone(t, h, s, agent, report)

	writeReport(t, s, agent, "")
	if resp := h.handleRelayAgent(map[string]any{"to": id, "content": "the report is missing"}); resp.Error != "" {
		t.Fatalf("relay: %s", resp.Error)
	}
	if _, found, err := s.DONEReworkReset(id); err != nil || found {
		t.Fatalf("DONEReworkReset: found=%v err=%v, want no binding for a report without text", found, err)
	}
	if !h.gateDoneVerify(agent, h.readAgentScratchpad(agent)) {
		t.Fatal("gateDoneVerify = false, want true: a report without a claim reaches the presence check")
	}
	state := h.doneGateVerifyStateFor(id)
	if state == nil || !state.ReportEmpty {
		t.Fatalf("state = %+v, want the block that asks for the report shape", state)
	}
}

// A gate run takes seconds to minutes, and the orchestrator's rework can land inside
// it. The verdict such a run brings is about a report nobody owns any more, so the
// tick must not pause (or release) on it — otherwise every layer stays silent about a
// hold that no correction can answer.
func TestReworkLandedDuringTheGateRunKeepsTheReportClosed(t *testing.T) {
	resetDoneGateVerifyStates()
	resetGateSelfRuns()
	h, s := mustHandler(t)
	repo, _, _ := claimsRepo(t)
	report := "[COMMIT: " + strings.Repeat("0", 40) + "]\n"

	const id = "rework-midrun"
	agent := reworkAgent(t, s, id, repo, report)
	startFakeInjectSocket(t, los24dAgentSock(t, h, id)+".inject")

	previous := runGateVerification
	defer func() { runGateVerification = previous }()
	runGateVerification = func(runHandler *Handler, runAgent storage.Agent, ctx verifyContext) (*doneGateVerifyState, error) {
		// The attempt the run judged, closed by an instruction that arrived meanwhile.
		runHandler.replaceDoneGateVerifyState(runAgent.ID, &doneGateVerifyState{
			Fingerprint:  ctx.key,
			Status:       doneVerifyAccepted,
			ReportDigest: ctx.reportDigest,
		})
		runHandler.resetDONEAttempt(runAgent, "relay from caller")
		return &doneGateVerifyState{
			Status:       doneVerifyBlocked,
			Kind:         "refuted",
			Fingerprint:  ctx.key,
			ReportDigest: ctx.reportDigest,
			Mode:         doneVerifyRequiredMode(),
		}, nil
	}

	if h.gateDoneVerify(agent, h.readAgentScratchpad(agent)) {
		t.Fatal("gateDoneVerify = true, want false: the rework closed the report while the run worked")
	}
	after, err := s.AgentGet(id)
	if err != nil {
		t.Fatalf("AgentGet: %v", err)
	}
	if after.Status != "running" {
		t.Fatalf("status = %q, want running: no hold for a report the rework closed", after.Status)
	}
	if state := h.doneGateVerifyStateFor(id); state != nil {
		t.Fatalf("state = %+v, want none: the run's verdict is about a closed report", state)
	}
}

// An escalated attempt the orchestrator answers with a relay is a new attempt too:
// the escalation is lifted, the counters start over and the agent runs again.
func TestReworkRelayLiftsTheEscalatedHold(t *testing.T) {
	resetDoneGateVerifyStates()
	h, s := mustHandler(t)
	repo, _, _ := claimsRepo(t)
	report := "[COMMIT: " + strings.Repeat("0", 40) + "]\n"

	const id = "rework-escalated"
	agent := reworkAgent(t, s, id, repo, report)
	startFakeInjectSocket(t, los24dAgentSock(t, h, id)+".inject")

	context := h.verifyContextFor(agent, repo, report)
	h.replaceDoneGateVerifyState(id, &doneGateVerifyState{
		Fingerprint:          context.key,
		Status:               doneVerifyBlocked,
		Kind:                 "refuted",
		Reason:               "the suite refused the report",
		BlockedRounds:        doneVerifyEscalateAfter,
		ProfileMissingRounds: 2,
		Escalated:            true,
		ReportDigest:         context.reportDigest,
	})
	h.pauseAgent(id, fmt.Sprintf(
		"DONE-VERIFY-BLOCKED (%s, escalated): %d blocked rounds on the same attempt; the orchestrator decides, the agent waits",
		"refuted", doneVerifyEscalateAfter))

	if resp := h.handleRelayAgent(map[string]any{"to": id, "content": "the suite failed on purpose, fix the fixture"}); resp.Error != "" {
		t.Fatalf("relay: %s", resp.Error)
	}

	after, err := s.AgentGet(id)
	if err != nil {
		t.Fatalf("AgentGet: %v", err)
	}
	if after.Status != "running" {
		t.Fatalf("status = %q, want running: the relay answered the escalation", after.Status)
	}
	if escalatedHold(*after) {
		t.Errorf("progress = %q, want the escalation lifted", after.Progress)
	}
	if state := h.doneGateVerifyStateFor(id); state != nil {
		t.Fatalf("state = %+v, want the old attempt forgotten", state)
	}
	holds, err := s.DONEHolds()
	if err != nil {
		t.Fatalf("DONEHolds: %v", err)
	}
	if len(holds) != 0 {
		t.Errorf("persisted holds = %+v, want none: a superseded attempt is not escalated by the watchdog", holds)
	}
}

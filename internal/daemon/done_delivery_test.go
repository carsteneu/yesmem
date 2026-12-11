package daemon

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/carsteneu/yesmem/internal/storage"
	"github.com/carsteneu/yesmem/internal/verify"
	"github.com/carsteneu/yesmem/internal/verify/engine"
)

// The delivery side of the DONE contract: the verdict may be withheld, the message
// never. Every send_to that announces DONE is stored and delivered; a fresh
// accepted verdict adds the line that backs it, and every other judgement adds the
// reason the DONE was not released. The agent stays held in both cases.

// doneDeliveryPayload is the marker line the skill prescribes for Phase 6.
const doneDeliveryPayload = "[DONE] [DEPLOY: no] [BRANCH: main] [MERGE: no] the section is complete"

// sendDONE is an agent's Phase 6 call: the proven identity is the agent's own
// session, the target is its orchestrator.
func sendDONE(t *testing.T, h *Handler, agent storage.Agent, content string) Response {
	t.Helper()
	return h.Handle(Request{Method: "send_to", Params: map[string]any{
		"target":      agent.CallerSession,
		"content":     content,
		"_session_id": agent.SessionID,
	}})
}

// sendDONETo is the same call addressed somewhere else, so a test can show that
// the check follows the orchestrator and not the payload alone.
func sendDONETo(t *testing.T, h *Handler, agent storage.Agent, target, content string) Response {
	t.Helper()
	return h.Handle(Request{Method: "send_to", Params: map[string]any{
		"target":      target,
		"content":     content,
		"_session_id": agent.SessionID,
	}})
}

// deliveredDONEs are the messages at one address that actually announce DONE.
// The check is the reader's own: the leading marker line, not the predicate the
// production code uses.
func deliveredDONEs(t *testing.T, s *storage.Store, address string) []string {
	t.Helper()
	var found []string
	for _, content := range deliveredMessages(t, s, address) {
		line := strings.TrimSpace(content)
		if strings.HasPrefix(line, "[DONE]") || strings.HasPrefix(line, "DONE:") {
			found = append(found, content)
		}
	}
	return found
}

func deliveredMessages(t *testing.T, s *storage.Store, address string) []string {
	t.Helper()
	msgs, err := s.GetChannelMessages([]string{address})
	if err != nil {
		t.Fatalf("GetChannelMessages(%s): %v", address, err)
	}
	contents := make([]string, 0, len(msgs))
	for _, m := range msgs {
		contents = append(contents, m.Content)
	}
	return contents
}

// sendResult reads the JSON body of a send_to that went through. The withheld
// verdict is a delivery, so its answer lives in the result and never in an error:
// an agent that reads an error believes nothing arrived.
func sendResult(t *testing.T, response Response) map[string]any {
	t.Helper()
	if response.Error != "" {
		t.Fatalf("send_to answered with an error: %s", response.Error)
	}
	var body map[string]any
	if err := json.Unmarshal(response.Result, &body); err != nil {
		t.Fatalf("send_to result is not JSON (%q): %v", string(response.Result), err)
	}
	return body
}

// resultString is one non-empty string field of a send_to result.
func resultString(t *testing.T, response Response, key string) string {
	t.Helper()
	value, _ := sendResult(t, response)[key].(string)
	if value == "" {
		t.Fatalf("send_to result carries no %q: %s", key, string(response.Result))
	}
	return value
}

// senderNotice is the honest answer a held agent reads about its own DONE: the
// payload left, the verdict did not, and what to produce.
func senderNotice(t *testing.T, response Response) string {
	t.Helper()
	if sendResult(t, response)["withheld"] != true {
		t.Fatalf("send_to result does not mark the verdict as withheld: %s", string(response.Result))
	}
	return resultString(t, response, "notice")
}

// A fresh accepted verdict is the whole point of the reversal: the message leaves
// the daemon in the same call, carries the marker that it is verdict-backed, and
// costs nothing but a lookup. The single verification slot is taken for the whole
// call, so a run at delivery time would be refused instead of hidden.
func TestDONEDeliveryFreshVerdictShipsWithTheVerdictLine(t *testing.T) {
	resetDoneGateVerifyStates()
	t.Cleanup(resetDoneGateVerifyStates)

	h, s := mustHandler(t)
	repo, head, _ := claimsRepo(t)
	report := "[COMMIT: " + head + "]\n[BRANCH: main]\n"
	agent := endToEndAgent(t, h, s, "deliver-ok", repo, report)
	acceptedVerdict(t, h, agent, report)

	h.verifySlot <- struct{}{}
	response := sendDONE(t, h, agent, doneDeliveryPayload)
	<-h.verifySlot
	if response.Error != "" {
		t.Fatalf("a verified DONE was refused: %s", response.Error)
	}

	delivered := deliveredDONEs(t, s, agent.CallerSession)
	if len(delivered) != 1 {
		t.Fatalf("delivered DONEs = %d, want exactly 1: %v", len(delivered), delivered)
	}
	if !strings.HasPrefix(delivered[0], "[DONE]") {
		t.Errorf("delivered payload = %q, want the sender's own text at the front", delivered[0])
	}
	if !strings.Contains(delivered[0], "verdict: accepted (pre-check)") {
		t.Errorf("delivered payload = %q, want it marked as verdict-backed", delivered[0])
	}

	after, err := s.AgentGet(agent.ID)
	if err != nil {
		t.Fatalf("AgentGet: %v", err)
	}
	if after.Status != "running" {
		t.Errorf("agent status = %q, want running: a released DONE does not pause anyone", after.Status)
	}
	// The row carries the released verdict, so the 30s tick that follows finds the
	// decision already taken and does not announce a second DONE-VERIFIED.
	state := h.doneGateVerifyStateFor(agent.ID)
	if state == nil || state.Status != doneVerifyAccepted || !state.Reused {
		t.Fatalf("gate state = %+v, want the reused accepted verdict", state)
	}
	if state.Notified == "" {
		t.Error("the released verdict is not marked as announced: the guard tick will report it again")
	}
}

// The verdict may be withheld, the message may not. An unchecked DONE reaches the
// orchestrator in the same call, carrying the reason it was not released, and the
// sender reads that the payload left and what it still has to produce.
func TestDONEDeliveryDeliversAnUncheckedDONEWithAVerdictNote(t *testing.T) {
	resetDoneGateVerifyStates()
	t.Cleanup(resetDoneGateVerifyStates)

	h, s := mustHandler(t)
	repo, head, _ := claimsRepo(t)
	report := "[COMMIT: " + head + "]\n[BRANCH: main]\n"
	agent := endToEndAgent(t, h, s, "deliver-unchecked", repo, report)

	response := sendDONE(t, h, agent, doneDeliveryPayload)
	notice := senderNotice(t, response)
	for _, want := range []string{"Zugestellt mit Vermerk WITHHELD (defect, Runde 1/3)", "DONE-VERIFY-BLOCKED", "yesmem verify-claims --repo", reportSectionArg(agent)} {
		if !strings.Contains(notice, want) {
			t.Errorf("sender notice %q does not carry %q", notice, want)
		}
	}

	delivered := deliveredDONEs(t, s, agent.CallerSession)
	if len(delivered) != 1 {
		t.Fatalf("delivered DONEs = %d, want exactly 1: the payload is never swallowed (%v)", len(delivered), delivered)
	}
	if !strings.HasPrefix(delivered[0], "[DONE]") {
		t.Errorf("delivered payload = %q, want the sender's own text at the front", delivered[0])
	}
	if !strings.Contains(delivered[0], "verdict: WITHHELD (defect, Runde 1/3)") {
		t.Errorf("delivered payload = %q, want the withheld verdict in the note", delivered[0])
	}
	if !strings.Contains(delivered[0], "no verdict exists for this report") {
		t.Errorf("delivered payload = %q, want the reason in the note", delivered[0])
	}
	if !strings.Contains(delivered[0], "yesmem verify-claims --repo") {
		t.Errorf("delivered payload = %q, want the command that produces the verdict", delivered[0])
	}

	after, err := s.AgentGet(agent.ID)
	if err != nil {
		t.Fatalf("AgentGet: %v", err)
	}
	if after.Status != "paused" {
		t.Errorf("agent status = %q, want paused: the judgement is withheld, the agent waits", after.Status)
	}
	if !strings.HasPrefix(after.Progress, "paused: DONE-VERIFY-BLOCKED (defect)") {
		t.Errorf("progress = %q, want the defect hold", after.Progress)
	}

	state := h.doneGateVerifyStateFor(agent.ID)
	if state == nil || state.Status != doneVerifyBlocked || state.Kind != "defect" {
		t.Fatalf("gate state = %+v, want a blocked defect", state)
	}
	if state.BlockedRounds != 1 {
		t.Errorf("blocked rounds = %d, want 1: a withheld verdict is one rejected attempt", state.BlockedRounds)
	}
	if state.Precondition == "" {
		t.Error("the stored state carries no command: the agent cannot produce the verdict the gate reads")
	}

	// One message, and it is the DONE itself: the note replaced the separate
	// DONE-WITHHELD notice, so nothing is reported twice.
	notices := orchestratorMessages(t, s, agent.CallerSession)
	if len(notices) != 1 {
		t.Fatalf("orchestrator messages = %d, want exactly the annotated DONE: %v", len(notices), notices)
	}
	if !strings.Contains(notices[0], "[DEPLOY:") {
		t.Errorf("message %q is not the DONE payload", notices[0])
	}
	if !strings.Contains(notices[0], "WITHHELD") {
		t.Errorf("message %q carries no withheld verdict", notices[0])
	}
}

// reportSectionArg is the report-section argument the printed command must
// carry, so the reader sees that the command names its own section.
func reportSectionArg(agent storage.Agent) string {
	return "'" + verifyReportSection(agent.Section) + "'"
}

// A verdict that no longer matches the tree is not a verdict for this DONE. The
// note names what moved instead of claiming that nothing was ever checked, and the
// payload still reaches the orchestrator.
func TestDONEDeliveryNamesWhatMovedInTheNote(t *testing.T) {
	resetDoneGateVerifyStates()
	t.Cleanup(resetDoneGateVerifyStates)

	h, s := mustHandler(t)
	repo, _, _ := claimsRepo(t)
	report := "[COMMIT: 1f58c28]\n[BRANCH: main]\n"
	agent := endToEndAgent(t, h, s, "deliver-stale", repo, report)
	// A judgement the way a run reaches it: with the facts it was reached under,
	// so the stale block can compare them.
	recordVerdict(t, h, agent, report, &doneGateVerifyState{
		Status:        doneVerifyAccepted,
		ReportDigest:  digestText(report),
		ReportSession: agentReportSession(agent),
		Repo:          repo,
		Head:          verifyHead(repo),
		Branch:        "main",
	})

	// The checkout moves to another branch after the verdict: the same report text
	// about another question.
	moved := exec.Command("git", "-C", repo, "checkout", "-q", "-b", "topic")
	moved.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "HOME="+t.TempDir())
	if out, err := moved.CombinedOutput(); err != nil {
		t.Fatalf("git checkout: %v: %s", err, out)
	}

	response := sendDONE(t, h, agent, doneDeliveryPayload)
	if notice := senderNotice(t, response); !strings.Contains(notice, "the branch changed from main to topic") {
		t.Errorf("sender notice %q does not name what moved", notice)
	}
	delivered := deliveredDONEs(t, s, agent.CallerSession)
	if len(delivered) != 1 {
		t.Fatalf("delivered DONEs = %d, want exactly 1: %v", len(delivered), delivered)
	}
	if !strings.Contains(delivered[0], "the branch changed from main to topic") {
		t.Errorf("delivered payload = %q, want the note to name what moved", delivered[0])
	}
}

// A judgement under a weaker rule set judged fewer classes, so its acceptance
// proves less than what the DONE gate promises. The note says so; the DONE ships.
func TestDONEDeliveryNotesAVerdictOfAWeakerRuleSet(t *testing.T) {
	resetDoneGateVerifyStates()
	t.Cleanup(resetDoneGateVerifyStates)

	h, s := mustHandler(t)
	repo, head, _ := claimsRepo(t)
	report := "[COMMIT: " + head + "]\n[BRANCH: main]\n"
	agent := endToEndAgent(t, h, s, "deliver-weaker", repo, report)
	recordVerdict(t, h, agent, report, &doneGateVerifyState{
		Status: doneVerifyAccepted,
		Mode:   verifyVerdictMode(verify.ProfileYesloopDone, ""),
	})

	response := sendDONE(t, h, agent, doneDeliveryPayload)
	if notice := senderNotice(t, response); !strings.Contains(notice, "the DONE gate needs") {
		t.Errorf("sender notice %q does not name the rule set it needs", notice)
	}
	delivered := deliveredDONEs(t, s, agent.CallerSession)
	if len(delivered) != 1 {
		t.Fatalf("delivered DONEs = %d, want exactly 1: %v", len(delivered), delivered)
	}
	if strings.Contains(delivered[0], doneDeliveryVerdictLine) {
		t.Errorf("delivered payload = %q, want no release line for a weaker verdict", delivered[0])
	}
}

// send_to is infrastructure. A message without a DONE payload must pass untouched
// and unchecked: same bytes, no hold, no pause, and no gate state that a later
// tick could act on.
func TestDONEDeliveryLeavesMessagesWithoutDONEPayloadAlone(t *testing.T) {
	resetDoneGateVerifyStates()
	t.Cleanup(resetDoneGateVerifyStates)

	h, s := mustHandler(t)
	repo, head, _ := claimsRepo(t)
	agent := endToEndAgent(t, h, s, "deliver-relay", repo, "[COMMIT: "+head+"]\n[BRANCH: main]\n")

	const relay = "Please check my Phase 3 notes, the second milestone is unclear."
	response := sendDONE(t, h, agent, relay)
	if response.Error != "" {
		t.Fatalf("a plain relay was refused: %s", response.Error)
	}
	delivered := deliveredMessages(t, s, agent.CallerSession)
	if len(delivered) != 1 || !strings.Contains(delivered[0], relay) {
		t.Fatalf("delivered = %v, want the relay text unchanged", delivered)
	}
	if strings.Contains(delivered[0], "verdict:") {
		t.Errorf("delivered relay = %q, want no verdict annotation on a non-DONE", delivered[0])
	}
	if state := h.doneGateVerifyStateFor(agent.ID); state != nil {
		t.Errorf("gate state = %+v, want none: a message without a DONE payload is not a DONE claim", state)
	}
	after, err := s.AgentGet(agent.ID)
	if err != nil {
		t.Fatalf("AgentGet: %v", err)
	}
	if after.Status != "running" {
		t.Errorf("agent status = %q, want running: a relay does not hold anyone", after.Status)
	}
}

// Generic spawned agents announce their DONE in the same shape but have no report
// section and no verdict to look up. Holding them would deflect a working
// handover into a check that does not apply to them.
func TestDONEDeliveryLeavesANonLoopAgentAlone(t *testing.T) {
	resetDoneGateVerifyStates()
	t.Cleanup(resetDoneGateVerifyStates)

	h, s := mustHandler(t)
	repo, _, _ := claimsRepo(t)
	// A generic spawned agent: same handover sentence, a section the loop never
	// writes, and therefore no report section either.
	if err := s.AgentCreate(storage.Agent{
		ID: "deliver-plain", Project: "testproj", Section: "task-1",
		SessionID: "sess-deliver-plain", PID: testPID, Status: "running", Backend: "opencode",
		SockPath: "/nonexistent/deliver-plain.sock", CallerSession: "caller-deliver-plain",
		WorkDir: repo,
	}); err != nil {
		t.Fatalf("AgentCreate: %v", err)
	}
	plain, err := s.AgentGet("deliver-plain")
	if err != nil {
		t.Fatalf("AgentGet: %v", err)
	}

	response := sendDONETo(t, h, *plain, plain.CallerSession, "DONE: Section 'task-1' in project 'testproj' is complete.")
	if response.Error != "" {
		t.Fatalf("a non-loop DONE was refused: %s", response.Error)
	}
	if got := deliveredDONEs(t, s, plain.CallerSession); len(got) != 1 {
		t.Fatalf("delivered DONEs = %d, want 1: the hold is the loop's contract, not everyone's", len(got))
	}
	if state := h.doneGateVerifyStateFor(plain.ID); state != nil {
		t.Errorf("gate state = %+v, want none for a section outside the loop", state)
	}
}

// The orchestrator is the reader this check is about. A DONE addressed to a peer is
// not the delivery this judges.
func TestDONEDeliveryOnlyJudgesTheDONEAddressedToTheOrchestrator(t *testing.T) {
	resetDoneGateVerifyStates()
	t.Cleanup(resetDoneGateVerifyStates)

	h, s := mustHandler(t)
	repo, head, _ := claimsRepo(t)
	agent := endToEndAgent(t, h, s, "deliver-peer", repo, "[COMMIT: "+head+"]\n[BRANCH: main]\n")

	response := sendDONETo(t, h, agent, "peer-agent", doneDeliveryPayload)
	if response.Error != "" {
		t.Fatalf("a DONE to a peer was refused: %s", response.Error)
	}
	if got := deliveredDONEs(t, s, "peer-agent"); len(got) != 1 {
		t.Fatalf("delivered DONEs to the peer = %d, want 1", len(got))
	}
	if state := h.doneGateVerifyStateFor(agent.ID); state != nil {
		t.Errorf("gate state = %+v, want none: the orchestrator's delivery was not attempted", state)
	}
}

// The third withheld verdict of one attempt escalates, like the gate's third round:
// a correction is a new report but the same attempt, so the count survives the
// rewrite and the case leaves the loop after three failed corrections. All three
// DONEs are delivered; the third carries the escalation in-band.
func TestDONEDeliveryEscalatesAfterThreeWithheldAttempts(t *testing.T) {
	resetDoneGateVerifyStates()
	t.Cleanup(resetDoneGateVerifyStates)

	h, s := mustHandler(t)
	repo, head, _ := claimsRepo(t)
	agent := endToEndAgent(t, h, s, "deliver-escalate", repo, "[COMMIT: "+head+"]\n[BRANCH: main]\n")

	for round := 1; round <= doneVerifyEscalateAfter; round++ {
		// The agent corrects its report and sends DONE again: another text, the same
		// missing pre-check.
		writeReport(t, s, agent, fmt.Sprintf("[COMMIT: %s]\n[BRANCH: main]\nFiles in scope: round %d\n", head, round))
		response := sendDONE(t, h, agent, doneDeliveryPayload)
		notice := resultString(t, response, "notice")
		if !strings.Contains(notice, "WITHHELD") {
			t.Errorf("round %d: sender notice %q does not name the withheld verdict", round, notice)
		}
	}
	delivered := deliveredDONEs(t, s, agent.CallerSession)
	if len(delivered) != doneVerifyEscalateAfter {
		t.Fatalf("delivered DONEs = %d, want one per round: none is swallowed (%v)", len(delivered), delivered)
	}

	after, err := s.AgentGet(agent.ID)
	if err != nil {
		t.Fatalf("AgentGet: %v", err)
	}
	if !escalatedHold(*after) {
		t.Fatalf("progress = %q, want the escalation marker", after.Progress)
	}
	state := h.doneGateVerifyStateFor(agent.ID)
	if state == nil || !state.Escalated {
		t.Fatalf("gate state = %+v, want the escalated state", state)
	}
	if state.BlockedRounds != doneVerifyEscalateAfter {
		t.Errorf("blocked rounds = %d, want %d", state.BlockedRounds, doneVerifyEscalateAfter)
	}

	// The escalation is no second notice: the third DONE names the class, the
	// rounds and the question the gate cannot answer.
	third := delivered[len(delivered)-1]
	for _, want := range []string{"verdict: WITHHELD (defect, escalated, Runde 3/3)", "Open question"} {
		if !strings.Contains(third, want) {
			t.Errorf("escalated DONE %q does not carry %q", third, want)
		}
	}
	notices := orchestratorMessages(t, s, agent.CallerSession)
	if len(notices) != doneVerifyEscalateAfter {
		t.Fatalf("orchestrator messages = %d, want the three DONEs and no separate notice: %v", len(notices), notices)
	}

	// A fourth send is not another round - the case already left the loop - and it
	// is still delivered, with the escalation in the note.
	escalatedRounds := state.BlockedRounds
	response := sendDONE(t, h, agent, doneDeliveryPayload)
	if notice := senderNotice(t, response); !strings.Contains(notice, "escalated") {
		t.Errorf("sender notice %q does not name the escalation", notice)
	}
	if again := h.doneGateVerifyStateFor(agent.ID); again.BlockedRounds != escalatedRounds {
		t.Errorf("rounds = %d after the escalation, want %d", again.BlockedRounds, escalatedRounds)
	}
	if got := deliveredDONEs(t, s, agent.CallerSession); len(got) != doneVerifyEscalateAfter+1 {
		t.Fatalf("delivered DONEs = %d, want %d: even the escalated send arrives", len(got), doneVerifyEscalateAfter+1)
	}
}

// An escalated agent is judged before it is answered: an accepted verdict for the
// current state releases it like any other DONE, and the escalation is cleared.
func TestDONEDeliveryReleasesAnEscalatedAgentOnAnAcceptedVerdict(t *testing.T) {
	resetDoneGateVerifyStates()
	t.Cleanup(resetDoneGateVerifyStates)

	h, s := mustHandler(t)
	repo, head, _ := claimsRepo(t)
	agent := endToEndAgent(t, h, s, "deliver-escalate-release", repo, "[COMMIT: "+head+"]\n[BRANCH: main]\n")

	for round := 1; round <= doneVerifyEscalateAfter; round++ {
		writeReport(t, s, agent, fmt.Sprintf("[COMMIT: %s]\n[BRANCH: main]\nFiles in scope: round %d\n", head, round))
		senderNotice(t, sendDONE(t, h, agent, doneDeliveryPayload))
	}
	row, err := s.AgentGet(agent.ID)
	if err != nil {
		t.Fatalf("AgentGet: %v", err)
	}
	if !escalatedHold(*row) {
		t.Fatalf("progress = %q, want the escalation marker before the release", row.Progress)
	}

	// The agent corrects the report and the pre-check accepts it.
	report := "[COMMIT: " + head + "]\n[BRANCH: main]\nFiles in scope: final\n"
	writeReport(t, s, agent, report)
	acceptedVerdict(t, h, agent, report)

	response := sendDONE(t, h, agent, doneDeliveryPayload)
	body := sendResult(t, response)
	if _, withheld := body["withheld"]; withheld {
		t.Errorf("result = %v, want no withheld marker: the verdict is accepted", body)
	}
	delivered := deliveredDONEs(t, s, agent.CallerSession)
	last := delivered[len(delivered)-1]
	if !strings.Contains(last, doneDeliveryVerdictLine) {
		t.Errorf("delivered payload = %q, want the release line", last)
	}
	state := h.doneGateVerifyStateFor(agent.ID)
	if state == nil {
		t.Fatal("gate state = nil, want the released state")
	}
	if state.Escalated {
		t.Error("the released state still carries the escalation")
	}
	if state.Status != doneVerifyAccepted {
		t.Errorf("status = %q, want the accepted verdict", state.Status)
	}
	after, err := s.AgentGet(agent.ID)
	if err != nil {
		t.Fatalf("AgentGet: %v", err)
	}
	if after.Status != "running" {
		t.Errorf("status = %q, want running: the accepted verdict releases the hold", after.Status)
	}
}

// The round belongs to the decision, not to the message. The gate and the delivery
// path write the same counter, so a verdict that is only repeated must not add a
// round; every repeat is still delivered.
func TestDONEDeliveryCountsOneRoundPerDecision(t *testing.T) {
	resetDoneGateVerifyStates()
	t.Cleanup(resetDoneGateVerifyStates)

	h, s := mustHandler(t)
	repo, head, _ := claimsRepo(t)
	agent := endToEndAgent(t, h, s, "deliver-once", repo, "[COMMIT: "+head+"]\n[BRANCH: main]\n")

	for attempt := 1; attempt <= doneVerifyEscalateAfter; attempt++ {
		response := sendDONE(t, h, agent, doneDeliveryPayload)
		// Nothing was decided differently, so the sender is answered with the same
		// notice and nothing new is counted.
		if notice := senderNotice(t, response); !strings.Contains(notice, "no verdict exists for this report") {
			t.Errorf("attempt %d: sender notice %q lost the reason", attempt, notice)
		}
	}

	state := h.doneGateVerifyStateFor(agent.ID)
	if state == nil || state.BlockedRounds != 1 {
		t.Fatalf("state = %+v, want one round for one unchanged decision", state)
	}
	if state.Escalated {
		t.Error("three identical sends escalated a report whose decision never changed")
	}
	if got := deliveredDONEs(t, s, agent.CallerSession); len(got) != doneVerifyEscalateAfter {
		t.Errorf("delivered DONEs = %d, want one per send: %v", len(got), got)
	}
	if notices := orchestratorMessages(t, s, agent.CallerSession); len(notices) != doneVerifyEscalateAfter {
		t.Errorf("orchestrator messages = %d, want the three DONEs and no separate notice: %v", len(notices), notices)
	}
}

// The whole path, driven the way a loop agent drives it: a real pre-check decides
// the report, then the DONE leaves the daemon with the verdict line and nothing
// runs at delivery time.
func TestDONEDeliveryEndToEnd(t *testing.T) {
	if engine.FindBwrap() == "" {
		t.Skip("bubblewrap is missing: the test-run claim of an honest report cannot run on this host")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is missing: the fixture's unittest cannot run")
	}
	resetDoneGateVerifyStates()
	t.Cleanup(resetDoneGateVerifyStates)

	h, s := mustHandler(t)
	repo, head, _ := claimsRepo(t)
	report := "[COMMIT: " + head + "]\n[BRANCH: main]\nTests run: python3 -m unittest test_ok.py -> exit 0\n"
	agent := endToEndAgent(t, h, s, "deliver-e2e", repo, report)

	result := preCheck(t, h, agent, repo, report)
	if result.Status != "accepted" {
		t.Fatalf("pre-check = %s (%s): %s", result.Status, result.Kind, result.Reason)
	}

	h.verifySlot <- struct{}{}
	response := sendDONE(t, h, agent, doneDeliveryPayload)
	<-h.verifySlot
	if response.Error != "" {
		t.Fatalf("the verified DONE was refused: %s", response.Error)
	}
	delivered := deliveredDONEs(t, s, agent.CallerSession)
	if len(delivered) != 1 {
		t.Fatalf("delivered DONEs = %d, want 1: %v", len(delivered), delivered)
	}
	if !strings.Contains(delivered[0], "verdict: accepted (pre-check)") {
		t.Errorf("delivered payload = %q, want the verdict line", delivered[0])
	}
}

// The sender label is a free parameter, not a credential. Claiming a daemon
// address must not switch the delivery check off: the daemon's own notices prove no
// session and are excluded by that, not by their label.
func TestDONEDeliveryCannotBeSwitchedOffByTheSenderLabel(t *testing.T) {
	resetDoneGateVerifyStates()
	t.Cleanup(resetDoneGateVerifyStates)

	h, s := mustHandler(t)
	repo, head, _ := claimsRepo(t)
	agent := endToEndAgent(t, h, s, "deliver-spoof", repo, "[COMMIT: "+head+"]\n[BRANCH: main]\n")

	response := h.Handle(Request{Method: "send_to", Params: map[string]any{
		"target":      agent.CallerSession,
		"content":     doneDeliveryPayload,
		"sender":      daemonSender("yesloop"),
		"_session_id": agent.SessionID,
	}})
	if notice := senderNotice(t, response); !strings.Contains(notice, "WITHHELD") {
		t.Errorf("sender notice %q does not name the withheld verdict: a claimed daemon sender switched the check off", notice)
	}
	delivered := deliveredDONEs(t, s, agent.CallerSession)
	if len(delivered) != 1 {
		t.Fatalf("delivered DONEs = %d, want 1: %v", len(delivered), delivered)
	}
	if !strings.Contains(delivered[0], "verdict: WITHHELD") {
		t.Errorf("delivered payload = %q, want the withheld verdict in the note", delivered[0])
	}
	if state := h.doneGateVerifyStateFor(agent.ID); state == nil || state.Status != doneVerifyBlocked {
		t.Errorf("state = %+v, want the blocked state", state)
	}
}

// A verdict that refused the report is not the same answer as "nothing was checked":
// the note has to carry what the run found, and the class and the numbers of a
// limit belong to that answer.
func TestDONEDeliveryReportsARefusedVerdictAsRefused(t *testing.T) {
	cases := []struct {
		name    string
		verdict *doneGateVerifyState
		want    []string
		notWant string
	}{
		{
			name: "a refuted report",
			verdict: &doneGateVerifyState{
				Status: doneVerifyBlocked,
				Kind:   "refuted",
				Reason: "tests_exit: the suite failed",
				Findings: []verifyClaimFinding{{
					Kind: "tests_exit", Status: "refuted", Class: "report",
					Command: "python3 -m unittest test_ok.py",
				}},
			},
			want:    []string{"did not survive verification", "tests_exit", "python3 -m unittest test_ok.py"},
			notWant: "has not been verified",
		},
		{
			name: "an exhausted budget",
			verdict: &doneGateVerifyState{
				Status:   doneVerifyBlocked,
				Kind:     "limit",
				Reason:   "the run did not start",
				Bound:    90 * time.Second,
				Consumed: 2 * time.Minute,
			},
			want:    []string{"limit, not the report", "limit 1m30s", "consumed 2m0s"},
			notWant: "has not been verified",
		},
	}

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			resetDoneGateVerifyStates()
			t.Cleanup(resetDoneGateVerifyStates)

			h, s := mustHandler(t)
			repo, head, _ := claimsRepo(t)
			report := "[COMMIT: " + head + "]\n[BRANCH: main]\n"
			agent := endToEndAgent(t, h, s, "deliver-refused", repo, report)
			recordVerdict(t, h, agent, report, test.verdict)

			response := sendDONE(t, h, agent, doneDeliveryPayload)
			notice := senderNotice(t, response)
			for _, want := range test.want {
				if !strings.Contains(notice, want) {
					t.Errorf("sender notice %q does not carry %q", notice, want)
				}
			}
			if strings.Contains(notice, test.notWant) {
				t.Errorf("sender notice %q claims %q about a report that was verified", notice, test.notWant)
			}
			delivered := deliveredDONEs(t, s, agent.CallerSession)
			if len(delivered) != 1 {
				t.Fatalf("delivered DONEs = %d, want 1: %v", len(delivered), delivered)
			}
			if !strings.Contains(delivered[0], "verdict: WITHHELD ("+test.verdict.Kind) {
				t.Errorf("delivered payload = %q, want the class %q in the note", delivered[0], test.verdict.Kind)
			}
			state := h.doneGateVerifyStateFor(agent.ID)
			if state == nil || state.AwaitingVerdict {
				t.Fatalf("state = %+v, want a refusal that carries a verdict", state)
			}
			if state.Kind != test.verdict.Kind {
				t.Errorf("class = %q, want the verdict's %q", state.Kind, test.verdict.Kind)
			}
		})
	}
}

// A pre-check that is still running is not a rejected attempt. Counting it would let
// three impatient sends escalate a report nobody has judged yet, and the escalation
// would then lock out the verdict that is on its way. The DONE is delivered with the
// pending note, so the orchestrator has the handoff while the run works.
func TestDONEDeliveryDoesNotCountARunningPreCheck(t *testing.T) {
	resetDoneGateVerifyStates()
	t.Cleanup(resetDoneGateVerifyStates)

	h, s := mustHandler(t)
	repo, head, _ := claimsRepo(t)
	const id = "deliver-inflight"
	report := "[COMMIT: " + head + "]\n[BRANCH: main]\n"
	agent := endToEndAgent(t, h, s, id, repo, report)
	rec := startFakeInjectSocket(t, los24dAgentSock(t, h, id)+".inject")
	key := preCheckKey(t, h, agent, report)
	beginVerifyRun(key)

	response := sendDONE(t, h, agent, doneDeliveryPayload)
	notice := senderNotice(t, response)
	for _, want := range []string{"WITHHELD (pending, Runde 0/3)", "DONE-PENDING-VERIFY"} {
		if !strings.Contains(notice, want) {
			t.Errorf("sender notice %q does not carry %q", notice, want)
		}
	}
	state := h.doneGateVerifyStateFor(id)
	if state == nil || state.Status != doneVerifyPending {
		t.Fatalf("state = %+v, want the pending hold", state)
	}
	if state.BlockedRounds != 0 {
		t.Errorf("blocked rounds = %d, want 0: a running pre-check is not a rejection", state.BlockedRounds)
	}
	delivered := deliveredDONEs(t, s, agent.CallerSession)
	if len(delivered) != 1 {
		t.Fatalf("delivered DONEs = %d, want 1: the payload is delivered while the run works: %v", len(delivered), delivered)
	}
	if !strings.Contains(delivered[0], "verdict: WITHHELD (pending, Runde 0/3)") {
		t.Errorf("delivered payload = %q, want the pending note", delivered[0])
	}

	// The run returns accepted, and the tick lands before the agent re-sends.
	endVerifyRun(key)
	acceptedVerdict(t, h, agent, report)
	row, err := s.AgentGet(id)
	if err != nil {
		t.Fatalf("AgentGet: %v", err)
	}
	if !h.gateDoneVerify(*row, h.readAgentScratchpad(*row)) {
		t.Fatal("gateDoneVerify = false, want true")
	}
	// The payload already left, so the release is the ordinary one: it does not ask
	// for a second send.
	release := waitForWrite(t, rec, "DONE-VERIFIED")
	if strings.Contains(release, "Zustellung") {
		t.Errorf("release %q asks for a payload that was delivered", release)
	}
	if state := h.doneGateVerifyStateFor(id); state == nil || state.Status != doneVerifyAccepted {
		t.Errorf("state = %+v, want the accepted release", state)
	}
}

// The delivery decided the verdict, so the guard tick that follows must not decide
// it again: the orchestrator would otherwise hear the same release twice, and a
// second round would count against an agent that did nothing wrong.
func TestDONEGateStaysSilentAfterADeliveredDONE(t *testing.T) {
	resetDoneGateVerifyStates()
	t.Cleanup(resetDoneGateVerifyStates)

	h, s := mustHandler(t)
	repo, head, _ := claimsRepo(t)
	report := "[COMMIT: " + head + "]\n[BRANCH: main]\n"
	agent := endToEndAgent(t, h, s, "deliver-quiet", repo, report)
	acceptedVerdict(t, h, agent, report)

	if response := sendDONE(t, h, agent, doneDeliveryPayload); response.Error != "" {
		t.Fatalf("the verified DONE was refused: %s", response.Error)
	}
	before := orchestratorMessages(t, s, agent.CallerSession)

	row, err := s.AgentGet(agent.ID)
	if err != nil {
		t.Fatalf("AgentGet: %v", err)
	}
	if !h.gateDoneVerify(*row, h.readAgentScratchpad(*row)) {
		t.Fatal("gateDoneVerify = false, want true: the report is a compliant DONE claim")
	}
	after := orchestratorMessages(t, s, agent.CallerSession)
	if len(after) != len(before) {
		t.Fatalf("orchestrator notices = %d, want %d: the tick announced the same release again: %v", len(after), len(before), after)
	}
	if state := h.doneGateVerifyStateFor(agent.ID); state == nil || state.BlockedRounds != 0 {
		t.Fatalf("state = %+v, want the released state without rounds", state)
	}
	row, err = s.AgentGet(agent.ID)
	if err != nil {
		t.Fatalf("AgentGet: %v", err)
	}
	if row.Status != "running" {
		t.Errorf("status = %q, want running: the delivered DONE releases the row", row.Status)
	}
}

// The payload is never withheld, so the release after a noted DONE is the ordinary
// one: the orchestrator already has the handoff, and asking the agent for a second
// send would be a duplicate.
func TestDONEDeliveryReleasesAfterTheNotedDONEArrived(t *testing.T) {
	resetDoneGateVerifyStates()
	t.Cleanup(resetDoneGateVerifyStates)

	h, s := mustHandler(t)
	repo, head, _ := claimsRepo(t)
	const id = "deliver-resend"
	report := "[COMMIT: " + head + "]\n[BRANCH: main]\n"
	agent := endToEndAgent(t, h, s, id, repo, report)
	rec := startFakeInjectSocket(t, los24dAgentSock(t, h, id)+".inject")

	senderNotice(t, sendDONE(t, h, agent, doneDeliveryPayload))
	// The pre-check lands, and the guard tick reaches the agent before it acts.
	acceptedVerdict(t, h, agent, report)
	row, err := s.AgentGet(id)
	if err != nil {
		t.Fatalf("AgentGet: %v", err)
	}
	if !h.gateDoneVerify(*row, h.readAgentScratchpad(*row)) {
		t.Fatal("gateDoneVerify = false, want true")
	}

	release := waitForWrite(t, rec, "DONE-VERIFIED")
	if strings.Contains(release, "Zustellung") {
		t.Errorf("release %q asks for a payload that was delivered", release)
	}
	if state := h.doneGateVerifyStateFor(id); state == nil || state.Status != doneVerifyAccepted {
		t.Errorf("state = %v, want the accepted release", state)
	}

	notices := orchestratorMessages(t, s, agent.CallerSession)
	lastNotice := notices[len(notices)-1]
	if !strings.Contains(lastNotice, "DONE-VERIFIED") {
		t.Errorf("orchestrator notice %q does not report the release", lastNotice)
	}
	if strings.Contains(lastNotice, "asked to send it again") {
		t.Errorf("orchestrator notice %q claims a payload is missing that arrived", lastNotice)
	}
	if got := deliveredDONEs(t, s, agent.CallerSession); len(got) != 1 {
		t.Fatalf("delivered DONEs = %d, want the one send: %v", len(got), got)
	}
}

// A restart loses the in-memory state map, and the status line is then the only
// witness that an attempt already escalated. A DONE that follows must not be
// counted as a fresh first round, and it must not erase the marker: the case
// belongs to the orchestrator until a verdict releases it.
func TestDONEDeliveryKeepsTheEscalationAfterARestart(t *testing.T) {
	resetDoneGateVerifyStates()
	t.Cleanup(resetDoneGateVerifyStates)

	h, s := mustHandler(t)
	repo, head, _ := claimsRepo(t)
	agent := endToEndAgent(t, h, s, "deliver-restart", repo, "[COMMIT: "+head+"]\n[BRANCH: main]\n")

	for round := 1; round <= doneVerifyEscalateAfter; round++ {
		writeReport(t, s, agent, fmt.Sprintf("[COMMIT: %s]\n[BRANCH: main]\nFiles in scope: round %d\n", head, round))
		senderNotice(t, sendDONE(t, h, agent, doneDeliveryPayload))
	}
	row, err := s.AgentGet(agent.ID)
	if err != nil {
		t.Fatalf("AgentGet: %v", err)
	}
	if !escalatedHold(*row) {
		t.Fatalf("progress = %q, want the escalation marker before the restart", row.Progress)
	}

	// The restart: the state map is empty, the row is all that is left.
	resetDoneGateVerifyStates()

	response := sendDONE(t, h, agent, doneDeliveryPayload)
	notice := senderNotice(t, response)
	if !strings.Contains(notice, "escalated") {
		t.Errorf("sender notice %q does not name the escalation that survived the restart", notice)
	}
	delivered := deliveredDONEs(t, s, agent.CallerSession)
	if len(delivered) != doneVerifyEscalateAfter+1 {
		t.Fatalf("delivered DONEs = %d, want %d: %v", len(delivered), doneVerifyEscalateAfter+1, delivered)
	}
	last := delivered[len(delivered)-1]
	if !strings.Contains(last, "escalated, Runde 3/3") {
		t.Errorf("delivered payload = %q, want the escalation and its count in the note", last)
	}

	state := h.doneGateVerifyStateFor(agent.ID)
	if state == nil || !state.Escalated {
		t.Fatalf("state = %+v, want the escalated state", state)
	}
	if state.BlockedRounds != doneVerifyEscalateAfter {
		t.Errorf("blocked rounds = %d, want %d: a restart does not open a fourth round", state.BlockedRounds, doneVerifyEscalateAfter)
	}
	after, err := s.AgentGet(agent.ID)
	if err != nil {
		t.Fatalf("AgentGet: %v", err)
	}
	if !escalatedHold(*after) {
		t.Errorf("progress = %q, want the escalation marker kept", after.Progress)
	}
}

// A DONE is a handover, never an echo. The ack-on-ACK guard drops a status message
// that answers a status message, and it must not take a DONE with it: the payload is
// the handoff, and the sender has to be able to see that it arrived.
func TestDONEDeliveryDeliversAnAckShapedDONE(t *testing.T) {
	resetDoneGateVerifyStates()
	t.Cleanup(resetDoneGateVerifyStates)

	h, s := mustHandler(t)
	repo, head, _ := claimsRepo(t)
	agent := endToEndAgent(t, h, s, "deliver-ack", repo, "[COMMIT: "+head+"]\n[BRANCH: main]\n")

	// The orchestrator's last word was a status message, and the agent answers with
	// one: the shape the ack-on-ACK guard reads as a loop.
	if response := h.Handle(Request{Method: "send_to", Params: map[string]any{
		"target":      agent.SessionID,
		"content":     "status: waiting for your DONE",
		"msg_type":    "status",
		"_session_id": agent.CallerSession,
	}}); response.Error != "" {
		t.Fatalf("setup: the orchestrator's status message was refused: %s", response.Error)
	}

	response := h.Handle(Request{Method: "send_to", Params: map[string]any{
		"target":      agent.CallerSession,
		"content":     doneDeliveryPayload,
		"msg_type":    "status",
		"_session_id": agent.SessionID,
	}})
	notice := senderNotice(t, response)
	if !strings.Contains(notice, "WITHHELD") {
		t.Errorf("sender notice %q does not name the withheld verdict", notice)
	}
	delivered := deliveredDONEs(t, s, agent.CallerSession)
	if len(delivered) != 1 {
		t.Fatalf("delivered DONEs = %d, want 1: the ack guard swallowed the handoff (%v)", len(delivered), delivered)
	}
	if !strings.Contains(delivered[0], "verdict: WITHHELD") {
		t.Errorf("delivered payload = %q, want the withheld verdict in the note", delivered[0])
	}
}

// A release is the orchestrator answering, not the agent accumulating rounds. A row
// the orchestrator took back is a fresh attempt: the next DONE starts at round one and
// does not inherit the escalation of the attempt that ended.
func TestDONEDeliveryReopensTheLoopAfterARelease(t *testing.T) {
	resetDoneGateVerifyStates()
	t.Cleanup(resetDoneGateVerifyStates)

	h, s := mustHandler(t)
	repo, head, _ := claimsRepo(t)
	agent := endToEndAgent(t, h, s, "deliver-released", repo, "[COMMIT: "+head+"]\n[BRANCH: main]\n")

	for round := 1; round <= doneVerifyEscalateAfter; round++ {
		writeReport(t, s, agent, fmt.Sprintf("[COMMIT: %s]\n[BRANCH: main]\nFiles in scope: round %d\n", head, round))
		senderNotice(t, sendDONE(t, h, agent, doneDeliveryPayload))
	}

	// The orchestrator decides the case and lets the agent go on with its own work.
	h.unpauseAgent(agent.ID, "test", "the orchestrator released the case")

	writeReport(t, s, agent, fmt.Sprintf("[COMMIT: %s]\n[BRANCH: main]\nFiles in scope: after release\n", head))
	response := sendDONE(t, h, agent, doneDeliveryPayload)
	notice := senderNotice(t, response)
	if strings.Contains(notice, "escalated") {
		t.Errorf("sender notice %q still carries the escalation of the released attempt", notice)
	}
	if !strings.Contains(notice, "WITHHELD (defect, Runde 1/3)") {
		t.Errorf("sender notice %q does not start a fresh attempt", notice)
	}
	state := h.doneGateVerifyStateFor(agent.ID)
	if state == nil || state.Escalated {
		t.Fatalf("state = %+v, want a new attempt without the escalation", state)
	}
	if state.BlockedRounds != 1 {
		t.Errorf("blocked rounds = %d, want 1 after a release", state.BlockedRounds)
	}
}

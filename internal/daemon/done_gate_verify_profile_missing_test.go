package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/carsteneu/yesmem/internal/config"
	"github.com/carsteneu/yesmem/internal/storage"
	"github.com/carsteneu/yesmem/internal/verify"
)

// A report that cannot be proven because no language profile covers the changed
// files is not a wrong report: the agent has one entry to add, not a line to
// correct. Its block must not spend the three rounds a wrong report earns, or the
// agent would be escalated away from a task it can finish.
func TestAProfileGapDoesNotSpendTheBlockedRounds(t *testing.T) {
	state := &doneGateVerifyState{
		Kind:     doneVerifyKindProfileMissing,
		Reason:   "no language profile covers: src/lib.rs (.rs)",
		Findings: []verifyClaimFinding{{Kind: "mutation", Status: "UNVERIFIABLE", Class: "profile_missing"}},
	}
	countBlockedRound(state, nil)
	if state.BlockedRounds != 0 {
		t.Errorf("blocked rounds = %d, want 0: the report made no mistake", state.BlockedRounds)
	}
	if state.ProfileMissingRounds != 1 {
		t.Errorf("profile rounds = %d, want 1", state.ProfileMissingRounds)
	}
	if state.Escalated {
		t.Error("a first profile gap was escalated")
	}
	if len(state.RoundNotes) != 1 {
		t.Errorf("round notes = %v, want one", state.RoundNotes)
	}

	// The ladder has three stages, so the third gap is where the gate stops
	// asking: init, a written profile, and then the orchestrator's question.
	previous := state
	for round := 2; round <= profileMissingEscalateAfter; round++ {
		next := &doneGateVerifyState{Kind: doneVerifyKindProfileMissing, Reason: "still uncovered"}
		countBlockedRound(next, previous)
		previous = next
	}
	if !previous.Escalated {
		t.Fatalf("state = %+v, want the third profile gap escalated", previous)
	}
	if previous.BlockedRounds != 0 {
		t.Errorf("blocked rounds = %d, want 0 after %d profile gaps", previous.BlockedRounds, profileMissingEscalateAfter)
	}
	if previous.ProfileMissingRounds != profileMissingEscalateAfter {
		t.Errorf("profile rounds = %d, want %d", previous.ProfileMissingRounds, profileMissingEscalateAfter)
	}
}

// A tick that lands while the report's own pre-check runs stores a pending hold.
// That hold is the same attempt, so it has to carry the profile counter too: a
// correction always commits something, which moves HEAD and starts a new
// pre-check, and a counter reset on every such tick would never reach the
// escalation — the agent would loop, and each cycle holds the one verify slot.
func TestAPendingHoldKeepsTheProfileRounds(t *testing.T) {
	previous := &doneGateVerifyState{
		Kind:                 doneVerifyKindProfileMissing,
		ProfileMissingRounds: 2,
		RoundNotes:           []string{"first gap", "second gap"},
	}
	h := &Handler{}
	held := storage.Agent{
		ID:       "agent-x",
		Section:  "yesloop-x",
		Progress: "paused: DONE-VERIFY-BLOCKED (profile_missing, Runde 2/3)",
	}
	state := h.pendingPrecheckState(held, verifyContext{key: "fingerprint-two"}, previous)

	if state.ProfileMissingRounds != 2 {
		t.Fatalf("profile rounds = %d, want the two the attempt already collected", state.ProfileMissingRounds)
	}
	// The next block of the same attempt therefore reaches the escalation instead
	// of starting over at one.
	next := &doneGateVerifyState{Kind: doneVerifyKindProfileMissing}
	countBlockedRound(next, state)
	if !next.Escalated {
		t.Fatalf("state = %+v, want the third gap escalated", next)
	}
}

// The in-flight mark has to outlive the longest run the gate can allow, and that
// is now the ceiling a repository may reach, not the configured default: a mark
// that expires mid-run reads as "nothing is running", and the tick then starts a
// second run against the same slot or blocks the agent for a report it is still
// verifying.
func TestTheRunCeilingOutlivesTheLongestAllowedRun(t *testing.T) {
	h := &Handler{doneVerify: &config.DoneVerifyConfig{
		Enabled:   true,
		Budget:    "20m",
		MaxBudget: "45m",
		MaxWait:   "10m",
	}}

	ceiling := h.doneVerifyRunCeiling()
	if ceiling < h.doneVerifyMaxBudget()+time.Minute {
		t.Fatalf("ceiling = %s, want at least the maximum run %s plus a margin",
			ceiling, h.doneVerifyMaxBudget())
	}
	// The watchdog window has to cover the same span, or a legitimate run is
	// escalated as undecided while it works.
	if window := h.doneHoldWindow(); window < h.doneVerifyMaxBudget() {
		t.Fatalf("hold window = %s, want at least the maximum run %s", window, h.doneVerifyMaxBudget())
	}
}

// A real correction still earns the three rounds: the profile counter must not
// shield a report that is simply wrong.
func TestAWrongReportStillSpendsTheBlockedRounds(t *testing.T) {
	state := &doneGateVerifyState{Kind: "defect", Reason: "the report names no commit"}
	countBlockedRound(state, nil)
	if state.BlockedRounds != 1 || state.ProfileMissingRounds != 0 {
		t.Fatalf("rounds = %d/%d, want the blocked counter", state.BlockedRounds, state.ProfileMissingRounds)
	}
}

// The marker says how far the attempt got, and for a profile gap that is the
// profile counter: "Runde 0/3" would tell the agent it had not tried at all.
func TestTheMarkerCountsTheRoundThatApplies(t *testing.T) {
	gap := &doneGateVerifyState{Kind: doneVerifyKindProfileMissing, ProfileMissingRounds: 2}
	marker := withheldVerdictMarker(gap)
	if !strings.Contains(marker, "Runde 2/3") {
		t.Errorf("marker = %q, want the profile rounds", marker)
	}
	defect := &doneGateVerifyState{Kind: "defect", BlockedRounds: 1}
	if marker := withheldVerdictMarker(defect); !strings.Contains(marker, "Runde 1/3") {
		t.Errorf("marker = %q, want the blocked rounds", marker)
	}
}

// The block names the uncovered files and the ladder the agent walks, and it says
// that it costs no round. A class without instructions would leave the agent
// re-running the same check.
func TestTheProfileGapBlockNamesTheLadder(t *testing.T) {
	agent := storage.Agent{ID: "agent-x", Section: "yesloop-x"}
	state := &doneGateVerifyState{
		Status:   doneVerifyBlocked,
		Kind:     doneVerifyKindProfileMissing,
		Reason:   "1 claim(s) in need of a language profile",
		Findings: []verifyClaimFinding{{Kind: "mutation", Status: "UNVERIFIABLE", Class: "profile_missing", Reason: "no language profile covers: src/lib.rs (.rs)"}},
	}
	message := doneVerifyBlockedMessage(agent, state)
	for _, want := range []string{
		"profile_missing",
		"no language profile covers",
		"yesmem verify-claims --init",
		"yesmem verify-claims --prove",
		"orchestrator",
		"not counted as a blocked round",
	} {
		if !strings.Contains(message, want) {
			t.Errorf("the block does not say %q:\n%s", want, message)
		}
	}
}

// The class is the verifier's, so the gate must not invent its own spelling.
func TestTheProfileGapKindMatchesTheVerifierClass(t *testing.T) {
	if doneVerifyKindProfileMissing != string(verify.ClassProfileMissing) {
		t.Fatalf("kind = %q, class = %q", doneVerifyKindProfileMissing, verify.ClassProfileMissing)
	}
}

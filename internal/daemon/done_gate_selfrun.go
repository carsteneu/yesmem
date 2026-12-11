package daemon

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/carsteneu/yesmem/internal/storage"
	"github.com/carsteneu/yesmem/internal/verify"
)

// The gate derives the verdict itself.
//
// Until this existed, the gate only read verdicts that an agent had produced by running
// `verify-claims` in its own turn, and bound them to six facts. Every one of them could move while the
// agent waited — its own report text, the tree, a closed plan step — and each move discarded the verdict
// it had just earned. Three such rounds end in `escalateBlockedReport`, which pauses the agent for good.
// On 2026-11-19 that was the shape of every stuck ccm19 loop: the report was accepted, then invalidated
// by the next line the agent wrote.
//
// Running the check for the state the gate is looking at removes the class: there is no stale verdict,
// because the verdict is about the tree in front of it. The cost is the same run, paid once at the right
// moment instead of once per agent round.

// maxGateSelfRuns bounds how often the gate runs the check for one report state. A second round may the
// gate ask again only when the state moved; without a bound, a run that keeps failing would be repeated
// on every tick.
const maxGateSelfRuns = 1

var (
	gateSelfRunsMu sync.Mutex
	gateSelfRuns   = map[string]int{}
)

// runGateVerification is the seam: tests replace it to keep the suite offline.
var runGateVerification = func(h *Handler, agent storage.Agent, ctx verifyContext) (*doneGateVerifyState, error) {
	return h.verifyForGate(agent, ctx)
}

// selfRunBudget reports whether the gate may run the check for this agent and report state, and records
// the run. The key carries the report fingerprint, so a report that changed gets its own allowance and a
// released attempt cannot leave the next one without a check.
func selfRunBudget(agentID, fingerprint string) bool {
	key := agentID + "\x00" + fingerprint
	gateSelfRunsMu.Lock()
	defer gateSelfRunsMu.Unlock()
	if gateSelfRuns[key] >= maxGateSelfRuns {
		return false
	}
	gateSelfRuns[key]++
	return true
}

// resetGateSelfRuns forgets the allowances. Tests use it; nothing in production does.
func resetGateSelfRuns() {
	gateSelfRunsMu.Lock()
	defer gateSelfRunsMu.Unlock()
	gateSelfRuns = map[string]int{}
}

// verifyForGate runs the pre-check for an agent's report exactly as the agent would, and stores the
// verdict under the gate's key. It mirrors handleVerifyClaims on purpose: the gate and the entry point
// must not derive the key, the mode or the request differently, or the verdict it just recorded would be
// one the next tick cannot find.
func (h *Handler) verifyForGate(agent storage.Agent, ctx verifyContext) (*doneGateVerifyState, error) {
	request, _, err := h.verifyClaimsRequest(map[string]any{
		"repo":    ctx.repo,
		"project": agent.Project,
		"section": verifyReportSection(agent.Section),
		"profile": verify.ProfileYesloopDone,
		"policy":  doneVerifyPolicyName,
	})
	if err != nil {
		return nil, err
	}
	keyContext := h.verifyContextForRequest(request)
	mode := verifyVerdictMode(request.Profile, doneVerifyPolicyName)

	// The run is serialized like any other: a verification can start a real test suite, and the gate must
	// queue behind it rather than compete with it.
	if !h.acquireVerifySlot(h.doneVerifyMaxWait()) {
		return nil, fmt.Errorf("another verification was still running after %s; the run did not start",
			h.doneVerifyMaxWait().Round(time.Second))
	}
	defer h.releaseVerifySlot()

	started := time.Now()
	report, err := verify.Verify(context.Background(), request)
	if err != nil {
		return nil, err
	}
	took := time.Since(started)
	result := newVerifyClaimsResult(report, "section", request.Repo, took)
	state := verdictFor(keyContext, mode, result, request, took)
	h.recordVerifyVerdict(state)
	return state, nil
}

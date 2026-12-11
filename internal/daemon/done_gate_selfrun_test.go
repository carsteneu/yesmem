package daemon

import (
	"errors"
	"strings"
	"testing"

	"github.com/carsteneu/yesmem/internal/storage"
)

// A verdict is bound to what the check judged: the commit, the tree, the branch. The report text and the
// plan revision are not part of that — the agent writes its report while it waits, and closing a plan
// step is bookkeeping. Binding a verdict to them discarded every verdict the ccm19 loops had just earned.
func TestStaleBecauseIgnoresTheReportAndThePlan(t *testing.T) {
	previous := &doneGateVerifyState{ReportDigest: "old-report", PlanRevision: "plan-1"}
	context := verifyContext{reportDigest: "new-report", planRevision: "plan-2"}

	if got := staleBecause(previous, context); got != "" {
		t.Fatalf("report and plan changes invalidated the verdict: %q", got)
	}
}

// What the check did judge still invalidates it.
func TestStaleBecauseKeepsTheCodeState(t *testing.T) {
	for _, c := range []struct {
		name     string
		previous doneGateVerifyState
		context  verifyContext
		want     string
	}{
		{"head", doneGateVerifyState{Head: "aaaaaaaaaaaa"}, verifyContext{head: "bbbbbbbbbbbb"}, "HEAD moved"},
		{"tree", doneGateVerifyState{Worktree: "t1"}, verifyContext{worktree: "t2"}, "working tree changed"},
		{"branch", doneGateVerifyState{Branch: "yesloop/a"}, verifyContext{branch: "yesloop/b"}, "branch changed"},
	} {
		if got := staleBecause(&c.previous, c.context); !strings.Contains(got, c.want) {
			t.Errorf("%s: staleBecause = %q, want %q", c.name, got, c.want)
		}
	}
}

// The class the fix removes: the report was accepted, then invalidated by the next line the agent wrote,
// three rounds in a row, and the agent was paused for good.
func TestGateRunsTheCheckItselfWhenTheVerdictIsMissing(t *testing.T) {
	h, s := mustHandler(t)
	agent := storage.Agent{ID: "agent-selfrun", Project: "proj", Section: "yesloop-selfrun"}
	report := "Tests run: go test ./... -> exit 0\nFiles in scope: a.go\n"
	content := doneClaimContent(t, s, agent.Project, agent.Section, report)

	resetGateSelfRuns()
	previous := runGateVerification
	calls := 0
	runGateVerification = func(h *Handler, a storage.Agent, ctx verifyContext) (*doneGateVerifyState, error) {
		calls++
		return acceptedVerdict(t, h, a, report), nil
	}
	t.Cleanup(func() { runGateVerification = previous; resetGateSelfRuns() })

	// No verdict was ever recorded for this report: before the fix this was "no verdict exists for this
	// report" and a blocked round. The row stays held in the fixture because it has no process, so the
	// assertion is about the reason, not about the return value.
	h.gateDoneVerify(agent, content)

	if calls != 1 {
		t.Fatalf("self-runs = %d, want 1", calls)
	}
	if state := h.doneGateVerifyStateFor(agent.ID); state != nil && strings.Contains(state.Reason, "no verdict exists") {
		t.Fatalf("the gate still reported a missing verdict: %q", state.Reason)
	}
}

// A run that keeps failing must not be repeated on every tick.
func TestGateChecksOncePerReportState(t *testing.T) {
	h, s := mustHandler(t)
	agent := storage.Agent{ID: "agent-selfrun-once", Project: "proj", Section: "yesloop-once"}
	report := "Tests run: go test ./... -> exit 0\n"
	content := doneClaimContent(t, s, agent.Project, agent.Section, report)

	resetGateSelfRuns()
	previous := runGateVerification
	calls := 0
	runGateVerification = func(*Handler, storage.Agent, verifyContext) (*doneGateVerifyState, error) {
		calls++
		return nil, errors.New("the run did not produce a verdict")
	}
	t.Cleanup(func() { runGateVerification = previous; resetGateSelfRuns() })

	for tick := 0; tick < 3; tick++ {
		if blocked := h.gateDoneVerify(agent, content); !blocked {
			t.Fatalf("tick %d: the gate released a report without a verdict", tick)
		}
	}
	if calls != 1 {
		t.Fatalf("self-runs = %d over three ticks, want 1", calls)
	}
}

// The allowance belongs to the report state: a report that changed is a new question and is asked again.
func TestSelfRunBudgetBelongsToTheReportState(t *testing.T) {
	resetGateSelfRuns()
	defer resetGateSelfRuns()

	if !selfRunBudget("agent", "fingerprint-1") {
		t.Fatal("the first run of a report was not allowed")
	}
	if selfRunBudget("agent", "fingerprint-1") {
		t.Fatal("a second run of the same report was allowed")
	}
	if !selfRunBudget("agent", "fingerprint-2") {
		t.Fatal("a changed report was not allowed its own run")
	}
	if !selfRunBudget("other-agent", "fingerprint-1") {
		t.Fatal("another agent was charged for the first agent's run")
	}
}

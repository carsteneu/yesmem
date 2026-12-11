package claimtypes

import (
	"strings"
	"testing"

	"github.com/carsteneu/yesmem/internal/verify/engine"
)

// A declined push is a status token, like [MERGE: no]: it names no branch the
// verifier could derive, so the verdict stays unverifiable and the caller's
// policy decides. A defect here would block every --no-push run.
func TestCheckPushTreatsAStatusTokenAsUnverifiable(t *testing.T) {
	verdict := CheckPush(engine.Claim{Kind: "push", Push: "no"}, &engine.Ctx{})

	if verdict.Status != engine.StatusUnverifiable {
		t.Fatalf("status = %s, want %s", verdict.Status, engine.StatusUnverifiable)
	}
	if verdict.Class != engine.ClassUnverifiable {
		t.Fatalf("class = %q, want %q: a status token is no form violation", verdict.Class, engine.ClassUnverifiable)
	}
	if !strings.Contains(verdict.Reason, `"no"`) {
		t.Errorf("reason = %q, want it to quote the reported value", verdict.Reason)
	}
}

// A branch value would read as a push nobody checked. The only provable push
// form is [BRANCH: <name>], so this one is the report's defect.
func TestCheckPushRejectsABranchValue(t *testing.T) {
	verdict := CheckPush(engine.Claim{Kind: "push", Push: "yesloop/no-push-option"}, &engine.Ctx{})

	if verdict.Status != engine.StatusUnverifiable || verdict.Class != engine.ClassDefect {
		t.Fatalf("status = %s class = %q, want a defect", verdict.Status, verdict.Class)
	}
	if !strings.Contains(verdict.Reason, "[BRANCH:") {
		t.Errorf("reason = %q, want it to name the provable form", verdict.Reason)
	}
}

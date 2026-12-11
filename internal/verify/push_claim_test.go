package verify

import (
	"strings"
	"testing"

	"github.com/carsteneu/yesmem/internal/verify/engine"
)

// The registry is the only list: a kind without a checker answers Unverifiable
// with the residual class, and `push` is a tolerated kind — a dropped checker
// would therefore pass silently. This pins the wiring, not the checker: the
// reason has to be CheckPush's own, not the dispatcher's refusal.
func TestTheRegistryDispatchesThePushClaimToItsChecker(t *testing.T) {
	verdict := RunClaim(&engine.Ctx{}, Claim{Kind: "push", Push: "no"})

	if verdict.Status != StatusUnverifiable || verdict.Class != ClassUnverifiable {
		t.Fatalf("status = %s class = %q, want the residual class", verdict.Status, verdict.Class)
	}
	if !strings.Contains(verdict.Reason, `"no"`) {
		t.Errorf("reason = %q, want the checker's own wording (the dispatcher refuses with \"no checker\")", verdict.Reason)
	}
}

// A marker without a value is a form error, not an absent claim: dropping it
// would report "the report states no delivery class" and send the agent to the
// template instead of to the line it wrote wrong.
func TestAnEmptyPushMarkerIsAFormError(t *testing.T) {
	claims := ParseReport("[PUSH:]\n")
	if len(claims) != 1 || claims[0].Kind != "push" {
		t.Fatalf("claims = %v, want the malformed push line as one claim", kinds(claims))
	}
	verdict := RunClaim(&engine.Ctx{}, claims[0])
	if verdict.Status != StatusUnverifiable || verdict.Class != ClassDefect {
		t.Fatalf("status = %s class = %q (%s), want a defect", verdict.Status, verdict.Class, verdict.Reason)
	}
}

// A --no-push run commits on its worktree branch without pushing it, so its
// report cannot state [BRANCH: <name>] without lying. [PUSH: no] is the honest
// form of that delivery and has to read as a claim of its own: an unclaimed
// marker is an unknown_marker defect, which blocks the very run it describes.
func TestParseDeclinedPushBecomesItsOwnClaim(t *testing.T) {
	claims := ParseReport("[PUSH: no]\n")
	if len(claims) != 1 {
		t.Fatalf("claims = %v, want exactly the push claim", kinds(claims))
	}
	if claims[0].Kind != "push" {
		t.Fatalf("kind = %q, want %q", claims[0].Kind, "push")
	}
	if claims[0].Push != "no" {
		t.Errorf("push value = %q, want %q", claims[0].Push, "no")
	}
}

// The yesloop-done profile requires a branch claim. A declared declined push is
// the second acceptable form: without it every --no-push run is a profile
// defect, which makes the option unusable exactly where it is needed.
func TestDeclinedPushSatisfiesTheYesloopDoneProfile(t *testing.T) {
	report := "[COMMIT: 10cb019d9d3ee68328c862c7954bac63ed75c481]\n" +
		"Tests run: go test ./... -> exit 0\n" +
		"[PUSH: no]\n"
	for _, claim := range profileClaims(ParseReport(report), ProfileYesloopDone) {
		if claim.Kind == "profile" {
			t.Fatalf("profile defect for a --no-push report: missing %v", claim.Missing)
		}
	}
}

// The daemon prints a report template that agents copy verbatim. A slot in it
// must assert nothing — here `[PUSH: <no>]` — and above all not a defect that
// blocks the report the template belongs to. This is the mutant-killer for the
// claimAssertsNothing entry: without it, the slot becomes Push "<no>", which
// CheckPush classes as a defect.
func TestPushPlaceholderAssertsNothing(t *testing.T) {
	for _, claim := range ParseReport("[PUSH: <status>]\n") {
		if claim.Kind == "push" || claim.Kind == "unknown_marker" {
			t.Fatalf("kinds = %v, want no claim from a template slot", kinds(ParseReport("[PUSH: <status>]\n")))
		}
	}
}

// The relaxation is the declared form only. A report that names neither a
// pushed branch nor a declined push is still incomplete, so an agent cannot
// drop the delivery claim by writing nothing about it.
func TestAMissingBranchAndPushIsStillAProfileDefect(t *testing.T) {
	report := "[COMMIT: 10cb019d9d3ee68328c862c7954bac63ed75c481]\n" +
		"Tests run: go test ./... -> exit 0\n"
	var missing []string
	for _, claim := range profileClaims(ParseReport(report), ProfileYesloopDone) {
		if claim.Kind == "profile" {
			missing = claim.Missing
		}
	}
	if len(missing) != 1 {
		t.Fatalf("missing = %v, want the delivery class named once", missing)
	}
}

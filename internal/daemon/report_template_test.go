package daemon

import (
	"strings"
	"testing"

	"github.com/carsteneu/yesmem/internal/verify"
)

// The report template is printed verbatim: the agent copies it instead of
// recalling seven line formats. Every line it shows therefore has to assert
// nothing — a template slot that the parser reads as a value becomes a claim the
// agent never made. The [PUSH] slot is the second delivery form: a literal one
// would declare a declined push for every agent that copies the template, and a
// tolerated claim nobody made is exactly what must not reach the gate.
func TestReportTemplateAssertsNoClaimOfItsOwn(t *testing.T) {
	for _, claim := range verify.ParseReport(reportTemplate) {
		switch claim.Kind {
		case "branch_pushed", "push", "unknown_marker", "profile":
			t.Errorf("the verbatim template asserts %q: %s", claim.Kind, claim.Raw)
		}
	}
}

// The template holds the two delivery lines side by side, so the printed message
// has to say they are alternatives. Without that sentence a pushing run fills
// every slot and reports a declined push it never made — a tolerated claim, so
// nothing would catch it.
func TestTheBlockedMessageKeepsTheDeliveryLinesApart(t *testing.T) {
	message := blockedMessageFor(&doneGateVerifyState{
		Status:   doneVerifyBlocked,
		Kind:     "profile",
		Reason:   `profile "yesloop-done" requires a claim of class branch_pushed/push; the report has none`,
		Findings: []verifyClaimFinding{{Kind: "profile", Status: "UNVERIFIABLE", Class: "defect"}},
	})

	if !strings.Contains(message, "[PUSH: no]") || !strings.Contains(message, "one belongs in the report") {
		t.Errorf("message does not say the delivery lines are alternatives: %q", message)
	}
}

// The template has to name both delivery forms, or a --no-push agent that copies
// it writes a report the profile refuses.
func TestReportTemplateNamesTheDeclinedPushForm(t *testing.T) {
	if !strings.Contains(reportTemplate, "[PUSH:") {
		t.Error("the template names no [PUSH] form; a --no-push agent cannot complete it")
	}
}

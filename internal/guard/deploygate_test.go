package guard

import (
	"encoding/json"
	"strings"
	"testing"
)

// deployRequest builds a Bash call the deploy gate reads. The data directory is its own, so the refusal counter
// of one test cannot leak into another.
func deployRequest(t *testing.T, command, dataDir, session string) Request {
	t.Helper()
	input, err := json.Marshal(map[string]any{"command": command})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return Request{
		Tool:      "Bash",
		ToolInput: input,
		CWD:       "/home/tester/memory/yesmem",
		SessionID: session,
		DataDir:   dataDir,
	}
}

// A deploy replaces the binary and restarts the services under every running session: on 2026-11-18 it took the
// live yesloop agents with it. Deleting is gated the same way, for the same reason — the decision belongs to the
// person who owns the machine, and the guard cannot see the conversation to know whether they asked for it.
func TestDeployGateRefusesTheFirstAttempt(t *testing.T) {
	dataDir := t.TempDir()

	decision, judged := checkDeployGate(deployRequest(t, "make deploy", dataDir, "ses_a"))
	if !judged {
		t.Fatal("a deploy was not judged at all")
	}
	if decision.Decision != "BLOCK" {
		t.Fatalf("decision = %s, want BLOCK", decision.Decision)
	}
	if !decision.Enforceable {
		t.Error("the refusal is not enforceable")
	}
	reason := strings.Join(decision.Violations, " ")
	if !strings.Contains(reason, "61") {
		t.Errorf("the refusal does not name the rule: %q", reason)
	}
	if !strings.Contains(reason, "Freigabe") {
		t.Errorf("the refusal does not show how to authorise it: %q", reason)
	}
}

// The gate must leave the way open: a deploy the user asked for is one command with the word in it.
func TestDeployGateAllowsAfterTheApprovalWord(t *testing.T) {
	dataDir := t.TempDir()
	if _, judged := checkDeployGate(deployRequest(t, "make deploy", dataDir, "ses_b")); !judged {
		t.Fatal("the first attempt was not judged")
	}

	approved, judged := checkDeployGate(deployRequest(t, "make deploy  # Freigabe: Carsten", dataDir, "ses_b"))
	if judged {
		t.Fatalf("the approved deploy was still refused: %v", approved.Violations)
	}
}

// Repeating without the word changes nothing: the counter is not a rubber stamp.
func TestDeployGateKeepsRefusingWithoutTheWord(t *testing.T) {
	dataDir := t.TempDir()
	checkDeployGate(deployRequest(t, "make deploy", dataDir, "ses_c"))

	for attempt := 0; attempt < 3; attempt++ {
		decision, judged := checkDeployGate(deployRequest(t, "make deploy", dataDir, "ses_c"))
		if !judged || decision.Decision != "BLOCK" {
			t.Fatalf("attempt %d was allowed without an approval word: %v", attempt+2, decision)
		}
	}
}

// The word on the first attempt does not skip the first refusal: that refusal is what makes the deploy
// deliberate, and it is the same discipline the deletion gate follows.
func TestDeployGateRefusesEvenAnApprovedFirstAttempt(t *testing.T) {
	dataDir := t.TempDir()

	decision, judged := checkDeployGate(deployRequest(t, "make deploy  # Freigabe: Carsten", dataDir, "ses_d"))
	if !judged || decision.Decision != "BLOCK" {
		t.Fatalf("an approved first attempt was allowed: %v", decision)
	}
}

// The patterns are the acts that replace the installation or restart the service under live sessions. Everything
// else runs on into the ordinary path.
func TestDeployGateCoversTheRestartsWithOutCoveringStatus(t *testing.T) {
	dataDir := t.TempDir()
	for _, command := range []string{
		"make deploy",
		"make restart-services",
		"systemctl --user restart yesmem",
		"systemctl --user restart yesmem.service",
		"yesmem update",
		"yesmem daemon --replace",
	} {
		if _, judged := checkDeployGate(deployRequest(t, command, dataDir, "ses_e")); !judged {
			t.Errorf("%q was not gated", command)
		}
	}
	for _, command := range []string{
		"make test",
		"make build",
		"systemctl --user status yesmem",
		"systemctl --user restart yesmem-cbm.service",
		"git status",
	} {
		if decision, judged := checkDeployGate(deployRequest(t, command, dataDir, "ses_f")); judged {
			t.Errorf("%q was gated: %v", command, decision.Violations)
		}
	}
}

// Reaching the gate through Check is the point: a helper nobody calls would pass its own test forever.
func TestDeployGateRunsBeforeTheModelPath(t *testing.T) {
	req := deployRequest(t, "make deploy", t.TempDir(), "ses_wired")
	decision := Check(req)
	if decision.Decision != "BLOCK" {
		t.Fatalf("Check on a deploy = %s, want BLOCK: %v", decision.Decision, decision.Detail)
	}
	if !decision.Enforceable {
		t.Error("the gate's refusal is not enforceable through Check")
	}
}

// Without a session the counter has nowhere to live, and an approval that can never be honoured must not be
// asked for twice: the call is refused for good.
func TestDeployGateRefusesWithoutASession(t *testing.T) {
	decision, judged := checkDeployGate(deployRequest(t, "make deploy  # Freigabe: Carsten", t.TempDir(), ""))
	if !judged || decision.Decision != "BLOCK" {
		t.Fatalf("a deploy without a session was allowed: %v", decision)
	}
	if reason := strings.Join(decision.Violations, " "); !strings.Contains(reason, "session") {
		t.Errorf("the refusal does not say why it cannot be authorised: %q", reason)
	}
}

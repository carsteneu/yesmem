package hooks

import (
	"encoding/json"
	"strings"
	"testing"
)

// The opencode plugin and the Claude Code hook share the guard core but not the way they build a request.
// The plugin keeps a conversation capture and therefore needs it per session (#128348); the hook sends no
// conversation context at all, so there is nothing in it that could cross over. This test pins that: each
// invocation's request is built from its own payload, and the context field stays empty.
//
// It is the check the fix on the plugin side earns only if the same defect is not sitting here too.
func TestGuardRequestIsBuiltFromItsOwnInvocation(t *testing.T) {
	first := HookInput{
		SessionID: "ses_a",
		CWD:       "/project/a",
		ToolName:  "Bash",
		ToolInput: json.RawMessage(`{"command":"git status"}`),
	}
	second := HookInput{
		SessionID: "ses_b",
		CWD:       "/project/b",
		ToolName:  "Edit",
		ToolInput: json.RawMessage(`{"file_path":"src/b.go"}`),
	}

	a := guardRequestFor(first, "rules-of-a", "/data")
	b := guardRequestFor(second, "rules-of-b", "/data")

	if a.SessionID != "ses_a" || b.SessionID != "ses_b" {
		t.Fatalf("sessions = %q / %q, want each request to carry its own", a.SessionID, b.SessionID)
	}
	if a.CWD != "/project/a" || b.CWD != "/project/b" {
		t.Fatalf("cwds = %q / %q, want each request to carry its own", a.CWD, b.CWD)
	}
	// The whole point: no conversation travels here, so no conversation can be shared.
	if a.Context != "" || b.Context != "" {
		t.Fatalf("contexts = %q / %q, want none: the hook sends no conversation state", a.Context, b.Context)
	}
	if a.Rules != "rules-of-a" || b.Rules != "rules-of-b" {
		t.Fatalf("rules = %q / %q, want each request to carry its own", a.Rules, b.Rules)
	}
	if !strings.Contains(string(a.ToolInput), "git status") || strings.Contains(string(b.ToolInput), "git status") {
		t.Fatalf("tool input leaked between invocations: %s / %s", a.ToolInput, b.ToolInput)
	}
}

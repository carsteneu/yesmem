package guard

import (
	"strings"
	"testing"
)

// The suggestion is advice, but it is advice the agent will run verbatim. Every call it carries is checked
// against the registry signature before it reaches the agent: the failing case is on record — the guard
// recommended get_agent({agent_id}) and the tool rejected it with "to: Missing key".

func TestValidateSuggestKeepsAValidCall(t *testing.T) {
	for _, call := range []string{
		`tools.yesmem.get_agent({to: "agent-1", project: "/p"}) — the agent's status lives here`,
		`tools.yesmem.get_agent({ "to": "agent-1" })`,
		`tools.yesmem["get_agent"]({to: 'agent-1'})`,
		`tools.yesmem.get_agent({project: "/p", to: "a"})`,
		`tools.yesmem.list_projects()`,
		`tools.yesmem.list_projects({})`,
		// A nested JSON string is not a nested argument object: the parser must not read it as one.
		`tools.yesmem.execute_cap({name: "cap_search", fn: "cap_search", args: '{"key":"value", "n": 1}'})`,
		`tools.yesmem.hybrid_search({query: "guard dispatch", limit: 5})`,
	} {
		repaired, detail, ok := validateSuggest(call)
		if !ok {
			t.Errorf("%q was dropped: %s", call, detail)
			continue
		}
		if repaired != "" {
			t.Errorf("%q was rewritten to %q, want it kept as written", call, repaired)
		}
	}
}

// The documented defect: an invented parameter. The call is rewritten to the registry's own shape, so the
// agent sees the parameter the tool actually takes — and the correction says what was dropped, because a
// silently removed argument is a differently behaving call.
func TestValidateSuggestRepairsAnInventedParameter(t *testing.T) {
	repaired, detail, ok := validateSuggest(`tools.yesmem.get_agent({agent_id: "agent-1"}) — check the agent`)
	if !ok {
		t.Fatalf("dropped: %s", detail)
	}
	call, reason, _ := strings.Cut(repaired, " — ")
	if strings.Contains(call, "agent_id") {
		t.Errorf("repaired call still carries the invented parameter: %q", call)
	}
	if !strings.Contains(call, "to:") {
		t.Errorf("repaired call does not carry the required parameter: %q", call)
	}
	if !strings.Contains(reason, "check the agent") {
		t.Errorf("repaired call lost the reason: %q", reason)
	}
	if !strings.Contains(reason, "takes no parameter agent_id") {
		t.Errorf("repaired call does not say what it corrected: %q", reason)
	}
	if !strings.HasPrefix(detail, "suggest") {
		t.Errorf("detail = %q, want the daemon-log marker", detail)
	}
}

// A call that leaves out a required parameter gets it back, with a placeholder the agent replaces.
func TestValidateSuggestRestoresAMissingRequiredParameter(t *testing.T) {
	repaired, _, ok := validateSuggest(`tools.yesmem.relay_agent({to: "agent-1"})`)
	if !ok {
		t.Fatal("dropped a call whose tool exists")
	}
	if !strings.Contains(repaired, "content:") || !strings.Contains(repaired, "to:") {
		t.Errorf("repaired call = %q, want both required parameters", repaired)
	}
}

// A call the guard cannot read is not silently passed on: a tool the registry knows is rewritten to its
// signature, so the agent still gets something it can run.
func TestValidateSuggestRewritesAnUnreadableArgumentList(t *testing.T) {
	repaired, detail, ok := validateSuggest(`tools.yesmem.get_agent("agent-1")`)
	if !ok {
		t.Fatalf("dropped: %s", detail)
	}
	if !strings.Contains(repaired, "get_agent({") || !strings.Contains(repaired, "to:") {
		t.Errorf("repaired call = %q, want the signature", repaired)
	}
}

// A required parameter the model left out gets a placeholder of its schema type: the repair exists so the
// agent runs a call the tool accepts, and a string where the tool takes a number is rejected one layer later.
func TestValidateSuggestWritesATypedPlaceholder(t *testing.T) {
	repaired, _, ok := validateSuggest(`tools.yesmem.resolve({})`)
	if !ok {
		t.Fatal("dropped a call whose tool exists")
	}
	if !strings.Contains(repaired, "learning_id: 0") {
		t.Errorf("repaired call = %q, want a numeric placeholder for learning_id", repaired)
	}
}

// The reason is cut after the call's own closing parenthesis, not after the first one in the text: a value
// may carry one, and a repaired call must not drag a fragment of the model's text into itself.
func TestValidateSuggestCutsTheReasonAfterTheCall(t *testing.T) {
	for _, call := range []string{
		`tools.yesmem.execute_cap({fn: "x()"}) — run the cap`,
		`tools.yesmem.get_agent() — find the agent`,
		`tools.yesmem.get_agent( ) — find the agent`,
	} {
		repaired, _, ok := validateSuggest(call)
		if !ok {
			t.Fatalf("%q: dropped a call whose tool exists", call)
		}
		if strings.Count(repaired, " — ") != 1 {
			t.Errorf("%q -> repaired call carries a fragment of the original: %q", call, repaired)
		}
	}
}

// A tool the registry does not carry is not advice: the agent would call it and fail.
func TestValidateSuggestDropsAnUnknownTool(t *testing.T) {
	for _, call := range []string{
		`tools.yesmem.cap_search({query: "x"})`,
		`tools.yesmem.not_a_tool({})`,
		`yesmem-remember: activate before storing`,
		`tools.yesmem`,
	} {
		repaired, detail, ok := validateSuggest(call)
		if ok {
			t.Errorf("%q was kept as %q, want it dropped", call, repaired)
		}
		if !strings.HasPrefix(detail, "suggest") {
			t.Errorf("%q: detail = %q, want the daemon-log marker", call, detail)
		}
	}
}

// The decision the caller renders: a repaired answer stays a suggestion, a dropped one passes with a reason.
func TestToolsAnswerCarriesTheRepairedCall(t *testing.T) {
	resetCache()
	resetRefusals()
	server, _ := nudgeAnswer(t, `{"decision":"SUGGEST","suggest":"tools.yesmem.get_agent({agent_id: \"agent-1\"})"}`)
	t.Setenv("YESMEM_GUARD_URL", server.URL)
	t.Setenv("YESMEM_GUARD_KEY", "sk-test")

	decision := Check(toolsRequest())

	if decision.Decision != "SUGGEST" {
		t.Fatalf("decision = %+v, want SUGGEST with the corrected call", decision)
	}
	call, _, _ := strings.Cut(decision.Suggest, " (corrected:")
	if strings.Contains(call, "agent_id") || !strings.Contains(call, "to:") {
		t.Errorf("suggest = %q, want the registry signature in the call itself", decision.Suggest)
	}
}

// A dropped suggestion reaches the daemon as PASS with the reason, which is what its log line prints.
func TestToolsAnswerDropsASuggestionForAMissingTool(t *testing.T) {
	resetCache()
	resetRefusals()
	server, _ := nudgeAnswer(t, `{"decision":"SUGGEST","suggest":"tools.yesmem.cap_search({query: \"x\"})"}`)
	t.Setenv("YESMEM_GUARD_URL", server.URL)
	t.Setenv("YESMEM_GUARD_KEY", "sk-test")

	decision := Check(toolsRequest())

	if decision.Decision != "PASS" || !strings.HasPrefix(decision.Detail, "suggest") {
		t.Fatalf("decision = %+v, want PASS with the suggest reason", decision)
	}
}

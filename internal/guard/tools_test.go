package guard

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// The third question of the same RPC: which tool or cap serves this call better. Its template must carry the
// static catalogue in the system turn — the cacheable prefix — and nothing but the call's own material in the
// user turn.

func toolsRequest() Request {
	return Request{
		Purpose:   PurposeTools,
		Tool:      "shell",
		ToolInput: []byte(`{"command":"rg -n 'func Check' internal/"}`),
		Caps:      "cap_store — persist a working snippet\nproxy_health — check proxy and daemon health",
		Plan:      "Phase 1/7 ANALYZE (completed), Phase 2/7 PLAN (in_progress)",
		Context:   "Recent conversation:\n[user]: where is the guard dispatch?",
	}
}

// The catalogue is static and belongs in the system turn: only there is it a prefix the gateway can cache,
// and only there does repository content not sit in the instruction's place.
func TestToolsKeepsTheCatalogueInTheSystemTurn(t *testing.T) {
	resetCache()
	resetRefusals()
	server, bodies := nudgeAnswer(t, `{"decision":"PASS"}`)
	t.Setenv("YESMEM_GUARD_URL", server.URL)
	t.Setenv("YESMEM_GUARD_KEY", "sk-test")

	Check(toolsRequest())

	received := bodies()
	if len(received) != 1 {
		t.Fatalf("model calls = %d, want 1", len(received))
	}
	messages := received[0]["messages"].([]any)
	system := messages[0].(map[string]any)["content"].(string)
	user := messages[1].(map[string]any)["content"].(string)

	if !strings.Contains(system, "# YesMem tools and caps") {
		t.Errorf("system prompt = %q, want the catalogue", system)
	}
	if !strings.Contains(system, "hybrid_search") || !strings.Contains(system, "execute_cap") {
		t.Errorf("system prompt = %q, want the tool catalogue", system)
	}
	// The confusion pairs are the reason the prompt exists; they must survive in the static half.
	if !strings.Contains(system, "## Confusion pairs") {
		t.Errorf("system prompt = %q, want the confusion pairs", system)
	}
	if strings.Contains(user, "# YesMem tools and caps") {
		t.Errorf("user prompt = %q, want no second copy of the catalogue", user)
	}
}

// The variable half in a fixed order: capabilities, the harness context, the plan, then the call under
// judgement. The call comes last because it is the question.
func TestToolsOrdersTheVariableHalf(t *testing.T) {
	resetCache()
	resetRefusals()
	server, bodies := nudgeAnswer(t, `{"decision":"PASS"}`)
	t.Setenv("YESMEM_GUARD_URL", server.URL)
	t.Setenv("YESMEM_GUARD_KEY", "sk-test")

	Check(toolsRequest())

	messages := bodies()[0]["messages"].([]any)
	user := messages[1].(map[string]any)["content"].(string)
	order := []string{"CAPABILITIES (", "cap_store", "CONTEXT (", "where is the guard dispatch?", "ACTIVE PLAN:", "Phase 2/7 PLAN", "PROPOSED CALL:", "rg -n"}
	position := -1
	for _, want := range order {
		at := strings.Index(user, want)
		if at < 0 {
			t.Fatalf("user prompt is missing %q:\n%s", want, user)
		}
		if at < position {
			t.Fatalf("%q is out of order in:\n%s", want, user)
		}
		position = at
	}
}

// The answer carries the ready-to-use call in its own field. The guard-shaped Suggestion stays empty: an
// adapter that reads it would hand the agent a skill name that is really a call.
func TestToolsAnswerCarriesTheCall(t *testing.T) {
	resetCache()
	resetRefusals()
	server, _ := nudgeAnswer(t, `{"decision":"SUGGEST","suggest":"tools.yesmem.hybrid_search({query: \"guard dispatch\"})"}`)
	t.Setenv("YESMEM_GUARD_URL", server.URL)
	t.Setenv("YESMEM_GUARD_KEY", "sk-test")

	decision := Check(toolsRequest())

	if decision.Decision != "SUGGEST" {
		t.Fatalf("decision = %+v, want SUGGEST", decision)
	}
	if !strings.Contains(decision.Suggest, "tools.yesmem.hybrid_search") {
		t.Errorf("suggest = %q, want the ready-to-use call", decision.Suggest)
	}
	if decision.Suggestion != "" {
		t.Errorf("suggestion = %q, want the skill field untouched by a tools answer", decision.Suggestion)
	}
}

// A suggestion without a call is not advice an agent can act on. It passes with a reason instead of reaching
// the caller as an empty hint.
func TestToolsSuggestWithoutACallPassesWithAReason(t *testing.T) {
	resetCache()
	resetRefusals()
	server, _ := nudgeAnswer(t, `{"decision":"SUGGEST"}`)
	t.Setenv("YESMEM_GUARD_URL", server.URL)
	t.Setenv("YESMEM_GUARD_KEY", "sk-test")

	decision := Check(toolsRequest())

	if decision.Decision != "PASS" || decision.Detail == "" {
		t.Fatalf("decision = %+v, want PASS with a reason", decision)
	}
	if decision.Suggest != "" {
		t.Errorf("suggest = %q, want nothing to act on", decision.Suggest)
	}
}

// BLOCK is reserved for the two named cases, and a BLOCK without a violation is not one: the answer is
// model text and may invent a decision the template never allowed.
func TestToolsKeepsABlockOnlyWithAViolation(t *testing.T) {
	for _, tc := range []struct {
		name    string
		answer  string
		want    string
		wantHas string
	}{
		{"with violation", `{"decision":"BLOCK","violations":["shell over indexed code files"]}`, "BLOCK", "shell over indexed"},
		{"without violation", `{"decision":"BLOCK"}`, "PASS", ""},
		{"invented decision", `{"decision":"REJECT"}`, "PASS", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetCache()
			resetRefusals()
			server, _ := nudgeAnswer(t, tc.answer)
			t.Setenv("YESMEM_GUARD_URL", server.URL)
			t.Setenv("YESMEM_GUARD_KEY", "sk-test")

			decision := Check(toolsRequest())

			if decision.Decision != tc.want {
				t.Fatalf("decision = %s, want %s", decision.Decision, tc.want)
			}
			if tc.wantHas != "" && !strings.Contains(strings.Join(decision.Violations, " "), tc.wantHas) {
				t.Errorf("violations = %v, want %q", decision.Violations, tc.wantHas)
			}
			if tc.want == "PASS" && decision.Detail == "" {
				t.Errorf("decision = %+v, want a reason", decision)
			}
		})
	}
}

// A skill name in the suggest field is the wrong question's answer: the tools guard names calls, the skill
// nudge names skills. It passes with a reason instead of arriving as an activation the caller cannot perform.
func TestToolsSuggestWithoutACallFormPassesWithAReason(t *testing.T) {
	for _, suggest := range []string{
		"yesmem-remember: activate before storing",
		// A call form around a name the catalogue does not carry: cap_search is a cap, not a tool, and the
		// agent cannot call it as one.
		"tools.yesmem.cap_search({query: 'x'})",
		"tools.yesmem.not_a_tool({})",
	} {
		resetCache()
		resetRefusals()
		server, _ := nudgeAnswer(t, `{"decision":"SUGGEST","suggest":"`+suggest+`"}`)
		t.Setenv("YESMEM_GUARD_URL", server.URL)
		t.Setenv("YESMEM_GUARD_KEY", "sk-test")

		decision := Check(toolsRequest())

		if decision.Decision != "PASS" || !strings.Contains(decision.Detail, "suggest") {
			t.Fatalf("suggest %q: decision = %+v, want PASS naming the shape", suggest, decision)
		}
	}
}

// The bracket form is a call too: an agent writes tools.yesmem["hybrid_search"] when the name has a dash or the
// model quotes it.
func TestToolsAcceptsTheBracketCallForm(t *testing.T) {
	resetCache()
	resetRefusals()
	server, _ := nudgeAnswer(t, `{"decision":"SUGGEST","suggest":"tools.yesmem[\"hybrid_search\"]({query: \"x\"})"}`)
	t.Setenv("YESMEM_GUARD_URL", server.URL)
	t.Setenv("YESMEM_GUARD_KEY", "sk-test")

	if decision := Check(toolsRequest()); decision.Decision != "SUGGEST" {
		t.Fatalf("decision = %+v, want the suggestion through", decision)
	}
}

// A tools hint without a credential is a hint that does not happen. The call itself is unaffected: this
// purpose never refuses anything.
func TestToolsWithoutACredentialPassesWithAReason(t *testing.T) {
	resetCache()
	resetRefusals()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("YESMEM_GUARD_MODEL", "")
	t.Setenv("YESMEM_GUARD_MODELS_URL", "http://127.0.0.1:1")

	decision := Check(toolsRequest())

	if decision.Decision != "PASS" || !strings.Contains(decision.Detail, "credential") {
		t.Fatalf("decision = %+v, want PASS with the missing credential as the reason", decision)
	}
}

// The tools guard carries more harness context than the rule guard (10k characters instead of 4k): it must be
// bounded at its own limit, and a truncated context must say so.
func TestToolsBoundsItsOwnContext(t *testing.T) {
	resetCache()
	resetRefusals()
	server, bodies := nudgeAnswer(t, `{"decision":"PASS"}`)
	t.Setenv("YESMEM_GUARD_URL", server.URL)
	t.Setenv("YESMEM_GUARD_KEY", "sk-test")

	req := toolsRequest()
	req.Context = strings.Repeat("x", maxToolsContextChars+500)
	decision := Check(req)

	if !decision.Truncated {
		t.Errorf("decision = %+v, want the truncation reported", decision)
	}
	messages := bodies()[0]["messages"].([]any)
	user := messages[1].(map[string]any)["content"].(string)
	if !strings.Contains(user, strings.Repeat("x", maxToolsContextChars)) {
		t.Error("the prompt does not carry the full bound of context")
	}
	if strings.Contains(user, strings.Repeat("x", maxToolsContextChars+1)) {
		t.Error("the prompt carries context beyond the bound")
	}
}

// The catalogue is a prompt prefix, so the description part of a line must stay at the reading limit: line
// length is the signature plus this text, and a description past the limit is one that was regenerated
// without truncation. Counted in runes, because the limit is a reading-length bound and the descriptions
// carry umlauts and arrows.
func TestToolsDocLinesRespectTheLimit(t *testing.T) {
	_, catalogue, found := strings.Cut(ToolsDoc, "CATALOGUE\n")
	if !found {
		t.Fatal("catalogue section not found in ToolsDoc")
	}
	catalogue, _, found = strings.Cut(catalogue, "## Confusion pairs")
	if !found {
		t.Fatal("confusion-pairs section not found in ToolsDoc")
	}
	lines := 0
	for _, line := range strings.Split(catalogue, "\n") {
		if !strings.HasPrefix(line, "- ") {
			continue
		}
		lines++
		_, description, found := strings.Cut(line, " — ")
		if !found {
			t.Errorf("catalogue line without a description: %q", line)
			continue
		}
		if length := utf8.RuneCountInString(description); length > toolsDocDescLimit {
			t.Errorf("catalogue line is %d runes, limit is %d: %q", length, toolsDocDescLimit, line)
		}
	}
	if lines < 70 {
		t.Fatalf("catalogue lines = %d, want every registered tool", lines)
	}
}

// One RPC serves three questions; a cached answer may never cross over.
func TestCacheKeySeparatesToolsFromTheOtherPurposes(t *testing.T) {
	toolsKey := cacheKey("doc", "subject", "shell", "m", PurposeTools, "")
	if toolsKey == cacheKey("doc", "subject", "shell", "m", PurposeGuard, "") ||
		toolsKey == cacheKey("doc", "subject", "shell", "m", PurposeNudge, "") {
		t.Fatal("a tools answer must not be served to another purpose")
	}
}

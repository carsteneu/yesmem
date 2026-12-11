package proxy

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/carsteneu/yesmem/internal/models"
)

// Task C: a recorded shape that no active cap covers had no way to surface at
// all. The hint was hard-gated on resp.Pattern.MatchedCap == "" and the daemon
// query filtered to rows whose matched_cap is an active cap, so "build a cap for
// this" was unreachable by construction. The existing-cap text stays as it was;
// the no-match case now proposes building one, with a wording per dialect.

const capsBuildGlobalCaps = `[{"id":1,"project":"","source":"user_stated","meta":{"cap_name":"reddit_fetch","cap_description":"Reddit","cap_scripts":[]}}]`

func capsBuildUnmatchedPattern() string {
	return `{"pattern":{"id":7,"project":"","shape_hash":"deadbeefcafebabe","first_cmd_example":"tools.yesmem.hybrid_search -> tools.yesmem.get_learnings","matched_cap":"","count":4,"dismiss_count":0}}`
}

func capsBuildMatchedPattern(capName string) string {
	return `{"pattern":{"id":8,"project":"","shape_hash":"feedfacefeedface","first_cmd_example":"sqlite3 caps.db SELECT FROM cap_reddit__posts","matched_cap":"` + capName + `","count":5,"dismiss_count":0}}`
}

// capsBuildRequest is a request whose system prompt names a working directory, so
// the stage can anchor the hint on the project even when every cap is user-scoped.
// withShellWork adds the assistant turn a hint-worthy session has: the opencode
// branch only asks the daemon when the newest turn ran a recorder dialect.
func capsBuildRequest(withWorkdir, withShellWork bool) map[string]any {
	msgs := []any{map[string]any{"role": "user", "content": "run it"}}
	if withShellWork {
		msgs = append(msgs, map[string]any{"role": "assistant", "content": []any{
			map[string]any{"type": "tool_use", "name": "bash", "input": map[string]any{"command": "go test ./..."}},
		}})
	}
	req := map[string]any{"messages": append(msgs, map[string]any{"role": "user", "content": "do the thing"})}
	if withWorkdir {
		req["system"] = []any{
			map[string]any{"type": "text", "text": "Primary working directory: /home/tester/proj"},
		}
	}
	return req
}

func capsBuildLastUserContent(t *testing.T, req map[string]any) string {
	t.Helper()
	msgs, _ := req["messages"].([]any)
	if len(msgs) == 0 {
		t.Fatal("request has no messages")
	}
	last, _ := msgs[len(msgs)-1].(map[string]any)
	content, _ := last["content"].(string)
	return content
}

// capsBuildRun wires the two daemon answers the stage asks for and returns the
// params of the suggestion call (nil when it was never made).
func capsBuildRun(t *testing.T, profile models.PromptProfile, withWorkdir bool, suggestion string) (map[string]any, map[string]any) {
	t.Helper()
	var suggParams map[string]any
	queryFn := func(method string, params map[string]any) (json.RawMessage, error) {
		switch method {
		case "get_active_caps":
			return json.RawMessage(capsBuildGlobalCaps), nil
		case "get_repl_pattern_suggestion":
			suggParams = params
			return json.RawMessage(suggestion), nil
		}
		return nil, errors.New("unexpected: " + method)
	}
	req := capsBuildRequest(withWorkdir, true)
	if !injectCapabilitiesTurnImpl(req, "tid", "", profile, queryFn, nil, nil) {
		t.Fatalf("inject returned false")
	}
	return req, suggParams
}

// The opencode branch is new, and a synchronous daemon call per request is what
// YM-147 is about: a turn that ran no recorder dialect cannot have produced a
// shape worth suggesting, so it must not ask.
func TestCapsBuildHint_OpencodeWithoutShellWorkAsksNothing(t *testing.T) {
	calls := 0
	queryFn := func(method string, params map[string]any) (json.RawMessage, error) {
		if method == "get_repl_pattern_suggestion" {
			calls++
			return json.RawMessage(capsBuildUnmatchedPattern()), nil
		}
		return json.RawMessage(capsBuildGlobalCaps), nil
	}
	req := capsBuildRequest(true, false)
	if !injectCapabilitiesTurnImpl(req, "tid", "", models.ProfileOpencode, queryFn, nil, nil) {
		t.Fatalf("inject returned false")
	}
	if calls != 0 {
		t.Errorf("a turn without shell work asked for a suggestion %d time(s)", calls)
	}
}

// Cache stability (constraint of 09.12.2026): the hint goes into the last user
// message and nothing else may move. Everything before it is the cached prefix,
// and a byte change there invalidates the cache for the session.
func TestCapsBuildHint_MutatesOnlyTheLastMessage(t *testing.T) {
	for _, profile := range []models.PromptProfile{models.ProfileClaude, models.ProfileOpencode} {
		req, _ := capsBuildRun(t, profile, true, capsBuildUnmatchedPattern())

		msgs, _ := req["messages"].([]any)
		last := len(msgs) - 1
		// "wiederholt sich" is the hint's own opening; the catalog in message 0
		// mentions save_cap by itself and would match a save_cap marker.
		const marker = "wiederholt sich"
		var seen []string
		for i, m := range msgs {
			mm, _ := m.(map[string]any)
			s, _ := mm["content"].(string)
			if strings.Contains(s, marker) && i != last {
				t.Errorf("%v: the hint landed in message %d, not in the last one: %q", profile, i, s)
			}
			seen = append(seen, s)
		}
		if !strings.Contains(seen[last], marker) {
			t.Fatalf("%v: no hint in the last message: %q", profile, seen[last])
		}
		if !strings.HasPrefix(seen[last], "do the thing") {
			t.Errorf("%v: the last user turn was replaced instead of extended: %q", profile, seen[last])
		}
		// The original user turn before it is still exactly itself, so the cached
		// prefix did not move.
		found := false
		for _, s := range seen[:last] {
			if s == "run it" {
				found = true
			}
		}
		if !found {
			t.Errorf("%v: an earlier user message was rewritten: %v", profile, seen[:last])
		}
	}
}

// The whole point of the anchor: a thread whose caps are all user-scoped still
// has a project, and the recorder wrote the shapes under exactly that key
// (daemonProject(proj, projPath), proxy.go's detectReplPatternSuggestion call).
func TestCapsBuildHint_AnchorsOnTheRequestProjectWithoutProjectBoundCaps(t *testing.T) {
	_, params := capsBuildRun(t, models.ProfileClaude, true, capsBuildUnmatchedPattern())

	if params == nil {
		t.Fatal("the suggestion was never asked for: an all-globals thread has no project anchor in the caps response")
	}
	if got, _ := params["project"].(string); got != "/home/tester/proj" {
		t.Errorf("project param = %q, want the request's working directory /home/tester/proj", got)
	}
}

// No anchored project and no project-bound cap: nothing to scope the query with.
func TestCapsBuildHint_NoProjectAnywhereSkipsTheQuery(t *testing.T) {
	_, params := capsBuildRun(t, models.ProfileClaude, false, capsBuildUnmatchedPattern())
	if params != nil {
		t.Errorf("the query was made without a project: %+v", params)
	}
}

// The build hint names the concrete shape, says how often it ran, and names
// save_cap as the move.
func TestCapsBuildHint_NoMatchedCapProposesBuildingACap(t *testing.T) {
	pattern := `{"pattern":{"id":9,"project":"/home/tester/proj","shape_hash":"cafebabecafebabe","first_cmd_example":"sqlite3 caps.db SELECT * FROM cap_reddit__posts WHERE x","matched_cap":"","count":6,"dismiss_count":0}}`
	req, _ := capsBuildRun(t, models.ProfileClaude, true, pattern)
	body := capsBuildLastUserContent(t, req)

	for _, want := range []string{
		"save_cap",
		"cafebabecafebabe",
		"sqlite3 caps.db SELECT * FROM cap_reddit__posts WHERE x",
		"6",
		"dismiss_repl_pattern",
		"/home/tester/proj",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("build hint does not carry %q:\n%s", want, body)
		}
	}
}

// An opencode session runs in Code Mode; its shape is a tool-call sequence, and
// the hint has to look like something that session can act on — the same RPC, a
// Code-Mode wording, and never the Claude-only REPL construct.
func TestCapsBuildHint_CodeModeWordingForOpencode(t *testing.T) {
	req, _ := capsBuildRun(t, models.ProfileOpencode, true, capsBuildUnmatchedPattern())
	body := capsBuildLastUserContent(t, req)

	if strings.Contains(body, "REPL-Pattern") {
		t.Errorf("the Claude-only REPL hint reached an opencode session:\n%s", body)
	}
	for _, want := range []string{
		"Code-Mode",
		"tools.yesmem.hybrid_search -> tools.yesmem.get_learnings",
		"tools.yesmem.save_cap",
		"4",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("Code-Mode build hint does not carry %q:\n%s", want, body)
		}
	}
	// The dismiss path has to speak the same dialect as the build call in the same
	// text: bare name, not tools.yesmem (cold review, 09.12.2026).
	if !strings.Contains(body, "tools.yesmem.dismiss_repl_pattern") {
		t.Errorf("the Code-Mode hint names the dismiss call without its Code-Mode path:\n%s", body)
	}
}

// The existing-cap text belongs to Claude: an opencode session reaches a cap
// through execute_cap, not through a bare cap function.
func TestCapsBuildHint_OpencodeNeverGetsTheExistingCapText(t *testing.T) {
	req, params := capsBuildRun(t, models.ProfileOpencode, true, capsBuildMatchedPattern("reddit_fetch"))
	if params == nil {
		t.Fatal("the suggestion query is expected on the opencode path too")
	}
	body := capsBuildLastUserContent(t, req)
	if strings.Contains(body, "Wahrscheinlicher Cap") || strings.Contains(body, "REPL-Pattern") {
		t.Errorf("the Claude existing-cap hint reached an opencode session:\n%s", body)
	}
}

// A row matched to a cap that is not active says nothing actionable: the daemon
// used to filter those out before the unmatched case could be asked for, so the
// decision moved here and must not name a cap the session does not have.
func TestCapsBuildHint_MatchedCapOutsideTheActiveSetIsNotInjected(t *testing.T) {
	req, _ := capsBuildRun(t, models.ProfileClaude, true, capsBuildMatchedPattern("some_other_cap"))
	body := capsBuildLastUserContent(t, req)
	if strings.Contains(body, "some_other_cap") || strings.Contains(body, "Wahrscheinlicher Cap") {
		t.Errorf("a pattern matched to an inactive cap was proposed:\n%s", body)
	}
}

// The caller states what it can act on: an opencode hint only ever carries the
// build-a-cap answer, so it asks for unmatched rows only. Asking for both would
// consume a covered row's suggested_at and leave it silent for every session of
// the project.
func TestCapsBuildHint_OpencodeAsksForUnmatchedRowsOnly(t *testing.T) {
	_, params := capsBuildRun(t, models.ProfileOpencode, true, capsBuildUnmatchedPattern())
	if params == nil {
		t.Fatal("the suggestion was never asked for")
	}
	if got, _ := params["unmatched_only"].(bool); !got {
		t.Errorf("opencode did not ask for unmatched_only: %+v", params)
	}
	if _, ok := params["include_unmatched"]; ok {
		t.Errorf("opencode asked for include_unmatched as well: %+v", params)
	}
}

// The Claude path keeps the combined scope, so the existing-cap answer still
// reaches it while a covering cap is ready.
func TestCapsBuildHint_ClaudeAsksForBothScopes(t *testing.T) {
	_, params := capsBuildRun(t, models.ProfileClaude, true, capsBuildUnmatchedPattern())
	if params == nil {
		t.Fatal("the suggestion was never asked for")
	}
	if got, _ := params["include_unmatched"].(bool); !got {
		t.Errorf("the Claude path lost include_unmatched: %+v", params)
	}
	if _, ok := params["unmatched_only"]; ok {
		t.Errorf("the Claude path asked for unmatched_only: %+v", params)
	}
}

// A cap bound to a checkout stays in the active set for a request from a worktree
// below it — the yesloop situation. The daemon returned the row, so dropping it
// here made the existing-cap hint unreachable there.
func TestSameProjectOrGlobal_AcceptsAWorktreeBelowTheBinding(t *testing.T) {
	cases := []struct {
		capProject, project string
		want                bool
	}{
		{"", "/home/x/repo/.worktrees/w1", true},
		{"/home/x/repo", "/home/x/repo", true},
		{"/home/x/repo", "/home/x/repo/.worktrees/w1", true},
		{"/home/x/repo/", "/home/x/repo/.worktrees/w1", true},
		{"/home/x/other", "/home/x/repo", false},
		{"/home/x/repofoo", "/home/x/repo", false},
	}
	for _, tc := range cases {
		if got := sameProjectOrGlobal(tc.capProject, tc.project); got != tc.want {
			t.Errorf("sameProjectOrGlobal(%q, %q) = %v, want %v", tc.capProject, tc.project, got, tc.want)
		}
	}
}

// The existing branch stays what it was: identical text, from the same pattern.
func TestCapsBuildHint_ExistingCapTextIsUnchanged(t *testing.T) {
	req, _ := capsBuildRun(t, models.ProfileClaude, true, capsBuildMatchedPattern("reddit_fetch"))
	body := capsBuildLastUserContent(t, req)

	want := formatReplPatternSuggestion(ReplPatternSuggestion{
		ID:              8,
		ShapeHash:       "feedfacefeedface",
		FirstCmdExample: "sqlite3 caps.db SELECT FROM cap_reddit__posts",
		Count:           5,
		MatchedCap:      "reddit_fetch",
	}, "/home/tester/proj")
	if !strings.Contains(body, want) {
		t.Errorf("the existing-cap hint changed:\n got: %s\nwant: %s", body, want)
	}
}

// Codex has neither dialect recorded, so it gets no hint at all.
func TestCapsBuildHint_CodexGetsNoHint(t *testing.T) {
	req, params := capsBuildRun(t, models.ProfileCodex, true, capsBuildUnmatchedPattern())
	if params != nil {
		t.Errorf("codex asked for a pattern suggestion: %+v", params)
	}
	if body := capsBuildLastUserContent(t, req); strings.Contains(body, "save_cap") {
		t.Errorf("codex received a build hint:\n%s", body)
	}
}

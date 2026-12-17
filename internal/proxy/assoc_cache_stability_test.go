package proxy

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/carsteneu/yesmem/internal/config"
)

// Case 1 (GPT Responses, timestamps=false): the assistant annotation added on
// one request must still be there, byte-identical, on the next request whose
// history contains that assistant message unchanged.
func TestAssocCacheStability_ResponsesAssistantAnnotationStable(t *testing.T) {
	url, forwarded := recordingUpstream(t)
	s := los26aHandlerServer(t, url)
	s.cfg.OpenAITargetURL = url
	s.cfg.FeatureDefaults = &config.FeatureGates{AssocContext: true}
	los33GateDaemon(t, s)

	const threadID = "opencode:ses_resp_stable"
	s.responseTimes[threadID] = time.Now()

	first := `{"role":"user","content":"` + strings.Repeat("context ", 30) + `check the prompt profile routing"}`
	followUp := `[` + first + `,{"role":"assistant","content":"done"},{"role":"user","content":"ok"}]`
	initial := `[` + first + `]`

	send := func(session, input string) string {
		t.Helper()
		body := `{"model":"gpt-5.4","input":` + input + `}`
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
		req.Header.Set("x-opencode-session", session)
		w := httptest.NewRecorder()
		s.handleResponses(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", w.Code, w.Body)
		}
		return forwarded()
	}

	// Turn 1: single user message.
	got1 := send("ses_resp_stable", initial)
	if strings.Count(got1, "LOS33-ASSOC") != 1 {
		t.Fatalf("turn1 want one assoc hit, body: %s", got1)
	}

	// Turn 2: follow-up; the newest assistant turn gets [msg:N] now.
	got2 := send("ses_resp_stable", followUp)
	var up2 struct {
		Input []struct {
			Role    string
			Content string
		}
	}
	if err := json.Unmarshal([]byte(got2), &up2); err != nil || len(up2.Input) < 3 {
		t.Fatalf("turn2 invalid upstream input: %s", got2)
	}
	assistantTurn2 := up2.Input[1].Content
	if !strings.Contains(assistantTurn2, "[msg:") {
		t.Fatalf("turn2 assistant message want [msg:N] annotation, got %q", assistantTurn2)
	}

	// Turn 3: same history plus a new user turn; the assistant annotation from
	// turn 2 must survive unchanged.
	third := `[` + first + `,{"role":"assistant","content":"done"},{"role":"user","content":"ok"},{"role":"assistant","content":"fine"},{"role":"user","content":"again"}]`
	got3 := send("ses_resp_stable", third)
	var up3 struct {
		Input []struct {
			Role    string
			Content string
		}
	}
	if err := json.Unmarshal([]byte(got3), &up3); err != nil || len(up3.Input) < 5 {
		t.Fatalf("turn3 invalid upstream input: %s", got3)
	}
	assistantTurn3 := up3.Input[1].Content
	if assistantTurn3 != assistantTurn2 {
		t.Errorf("assistant annotation changed between turns:\nturn2: %q\nturn3: %q", assistantTurn2, assistantTurn3)
	}
	// The original assoc hit must still be present exactly once on the first message.
	if n := strings.Count(got3, "LOS33-ASSOC"); n != 1 {
		t.Errorf("turn3 want exactly one assoc hit, got %d: %s", n, got3)
	}
}

// Case 2 (Chat Completions, timestamps=true): an identical retry of the
// original question must keep its frozen hit instead of re-searching into
// suppression and overwriting the entry with empty.
func TestAssocCacheStability_ChatRetryKeepsHit(t *testing.T) {
	url, forwarded := recordingUpstream(t)
	s := los26aHandlerServer(t, url)
	s.cfg.OpenAITargetURL = url
	s.cfg.FeatureDefaults = &config.FeatureGates{Timestamps: true, AssocContext: true}
	los33GateDaemon(t, s)

	question := strings.Repeat("context ", 30) + "check the prompt profile routing"

	sendChat := func(msgs []OpenAIMessage) string {
		t.Helper()
		body, err := json.Marshal(OpenAIChatRequest{Model: "deepseek-chat", Messages: msgs})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("x-opencode-session", "ses_chat_stable")
		w := httptest.NewRecorder()
		s.handleOpenAICompletions(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", w.Code, w.Body)
		}
		return forwarded()
	}

	original := sendChat([]OpenAIMessage{{Role: "user", Content: question}})
	if n := strings.Count(original, "LOS33-ASSOC"); n != 1 {
		t.Fatalf("original want exactly one assoc hit, got %d: %s", n, original)
	}

	// Identical retry: the client resends the unannotated original question.
	retry := sendChat([]OpenAIMessage{{Role: "user", Content: question}})
	if n := strings.Count(retry, "LOS33-ASSOC"); n != 1 {
		t.Errorf("identical retry lost its hit (count=%d): %s", n, retry)
	}
	if retry != original {
		t.Errorf("identical retry bytes differ:\noriginal: %s\nretry:    %s", original, retry)
	}

	// Normal follow-up turn: earlier message keeps its hit byte-identical.
	follow := sendChat([]OpenAIMessage{
		{Role: "user", Content: question},
		{Role: "assistant", Content: "done"},
		{Role: "user", Content: "ok"},
	})
	if n := strings.Count(follow, "LOS33-ASSOC"); n != 1 {
		t.Errorf("follow-up want exactly one assoc hit, got %d: %s", n, follow)
	}
	// The first message content must match the original first message content.
	origUser := chatUserContent(t, original, "check the prompt profile routing")
	followUser := chatUserContent(t, follow, "check the prompt profile routing")
	if followUser != origUser {
		t.Errorf("question message changed on follow-up:\noriginal: %q\nfollow:   %q", origUser, followUser)
	}

	// Edited history (question edited, no longer last) must not receive the
	// stale hit on the edited message itself. A fresh search for the new
	// last question is legitimate and may hit again there.
	editedQ := strings.Replace(question, "routing", "settings", 1)
	edited := sendChat([]OpenAIMessage{
		{Role: "user", Content: editedQ},
		{Role: "assistant", Content: "done"},
		{Role: "user", Content: "ok"},
	})
	editedUser := chatUserContent(t, edited, "check the prompt profile settings")
	if strings.Contains(editedUser, "LOS33-ASSOC") {
		t.Errorf("edited question received a stale hit: %q", editedUser)
	}
}

// chatUserContent returns the content of the first user message containing
// needle in a forwarded Chat-Completions body.
func chatUserContent(t *testing.T, body, needle string) string {
	t.Helper()
	var req struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal([]byte(body), &req); err != nil {
		t.Fatalf("invalid forwarded body: %s", body)
	}
	for _, m := range req.Messages {
		if m.Role == "user" && strings.Contains(m.Content, needle) {
			return m.Content
		}
	}
	t.Fatalf("no user message containing %q in: %s", needle, body)
	return ""
}

// Case 3 (Anthropic Messages via OpenCode session, timestamps off): the hit
// must be frozen per message and replayed on the next normal turn and on a
// retry, exactly once.
func TestAssocCacheStability_AnthropicAssocReplay(t *testing.T) {
	url, forwarded := recordingUpstream(t)
	s := los26aHandlerServer(t, url)
	s.cfg.TargetURL = url
	s.cfg.FeatureDefaults = &config.FeatureGates{AssocContext: true}
	los33GateDaemon(t, s)

	question := strings.Repeat("context ", 30) + "check the prompt profile routing"

	send := func(msgs string) string {
		t.Helper()
		body := `{"model":"claude-sonnet-5","max_tokens":16,"stream":false,"thinking":{"type":"adaptive"},` +
			`"system":[{"type":"text","text":"Primary working directory: /home/tester/memory/yesmem"}],` +
			`"messages":[` + msgs + `]}`
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Claude-Code-Session-Id", "ses_anthropic_stable")
		w := httptest.NewRecorder()
		s.handleMessages(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", w.Code, w.Body)
		}
		return forwarded()
	}

	first := `{"role":"user","content":"start the task"},{"role":"assistant","content":"on it"},{"role":"user","content":"` + question + `"}`
	initial := first
	followUp := first + `,{"role":"assistant","content":"done"},{"role":"user","content":"ok"}`

	got1 := send(initial)
	if n := strings.Count(got1, "LOS33-ASSOC"); n != 1 {
		t.Fatalf("turn1 want exactly one assoc hit, got %d: %s", n, got1)
	}
	// Remember the delivered question-message content for byte comparison.
	questionContentTurn1 := anthropicUserContent(t, got1, "check the prompt profile routing")

	got2 := send(followUp)
	if n := strings.Count(got2, "LOS33-ASSOC"); n != 1 {
		t.Errorf("turn2 (normal follow-up) lost the hit (count=%d): %s", n, got2)
	}
	if c := anthropicUserContent(t, got2, "check the prompt profile routing"); c != questionContentTurn1 {
		t.Errorf("question message changed on turn2:\nturn1: %q\nturn2: %q", questionContentTurn1, c)
	}

	// Identical retry of the original three-message request.
	gotRetry := send(initial)
	if n := strings.Count(gotRetry, "LOS33-ASSOC"); n != 1 {
		t.Errorf("identical retry lost the hit (count=%d): %s", n, gotRetry)
	}
	if c := anthropicUserContent(t, gotRetry, "check the prompt profile routing"); c != questionContentTurn1 {
		t.Errorf("question message changed on retry:\nturn1: %q\nretry: %q", questionContentTurn1, c)
	}

	// Cold-review HOCH-1 regression: the retry must not poison the frozen
	// entry. A normal follow-up AFTER the retry still replays the hit.
	gotAfterRetry := send(followUp)
	if n := strings.Count(gotAfterRetry, "LOS33-ASSOC"); n != 1 {
		t.Errorf("follow-up after retry lost the hit (count=%d): %s", n, gotAfterRetry)
	}
	if c := anthropicUserContent(t, gotAfterRetry, "check the prompt profile routing"); c != questionContentTurn1 {
		t.Errorf("question message changed after retry:\nturn1: %q\nafter: %q", questionContentTurn1, c)
	}

	// Edited history (question edited, no longer last) must not receive the
	// stale hit.
	edited := `{"role":"user","content":"start the task"},{"role":"assistant","content":"on it"},{"role":"user","content":"` + strings.Replace(question, "routing", "settings", 1) + `"},{"role":"assistant","content":"done"},{"role":"user","content":"ok"}`
	gotEdited := send(edited)
	if strings.Contains(gotEdited, "LOS33-ASSOC") {
		t.Errorf("edited history received a stale hit: %s", gotEdited)
	}
}

// Review F1 regression: a derived-key (header-less) Anthropic thread must
// search exactly once per turn and deliver exactly once. The freeze block
// must not search for derived keys — the tail block below owns that path.
func TestAssocCacheStability_AnthropicDerivedKeySingleSearch(t *testing.T) {
	url, forwarded := recordingUpstream(t)
	s := los26aHandlerServer(t, url)
	s.cfg.TargetURL = url
	s.cfg.FeatureDefaults = &config.FeatureGates{AssocContext: true}

	searches := 0
	wireFakeDaemon(t, s, func(method string, _ map[string]any) string {
		switch method {
		case "hybrid_search":
			searches++
			// No parseable id on purpose (cold-review MITTEL-1): exactly-once
			// delivery must not depend on suppression of an id-carrying hit.
			return `{"results":[{"content":"LOS33-ASSOC","score":80,"origin_tool":"user","project":""}]}`
		default:
			return "null"
		}
	})

	question := strings.Repeat("context ", 30) + "check the prompt profile routing"
	body := `{"model":"claude-sonnet-5","max_tokens":16,"stream":false,"thinking":{"type":"adaptive"},` +
		`"system":[{"type":"text","text":"Primary working directory: /home/tester/memory/yesmem"}],` +
		`"messages":[{"role":"user","content":"start the task"},{"role":"assistant","content":"on it"},{"role":"user","content":"` + question + `"}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	// Deliberately no session headers: the thread key is derived.
	w := httptest.NewRecorder()
	s.handleMessages(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body)
	}
	if searches != 1 {
		t.Errorf("derived-key turn searched %d times, want exactly 1", searches)
	}
	if n := strings.Count(forwarded(), "LOS33-ASSOC"); n != 1 {
		t.Errorf("derived-key turn delivered %d hits, want exactly 1: %s", n, forwarded())
	}
}

// Review F4 regression: a session-keyed Anthropic assoc hit must feed the
// inline-reflection tracking (lastInjectedIDs, source "associative") just
// like the former per-turn injection did.
func TestAssocCacheStability_AnthropicAssocFeedsReflection(t *testing.T) {
	url, _ := recordingUpstream(t)
	s := los26aHandlerServer(t, url)
	s.cfg.TargetURL = url
	s.cfg.FeatureDefaults = &config.FeatureGates{AssocContext: true}
	los33GateDaemon(t, s)

	question := strings.Repeat("context ", 30) + "check the prompt profile routing"
	body := `{"model":"claude-sonnet-5","max_tokens":16,"stream":false,"thinking":{"type":"adaptive"},` +
		`"system":[{"type":"text","text":"Primary working directory: /home/tester/memory/yesmem"}],` +
		`"messages":[{"role":"user","content":"start the task"},{"role":"assistant","content":"on it"},{"role":"user","content":"` + question + `"}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Claude-Code-Session-Id", "ses_anthropic_reflect")
	w := httptest.NewRecorder()
	s.handleMessages(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body)
	}

	threadID, _ := anthropicThread(map[string]any{
		"messages": []any{map[string]any{"role": "user", "content": question}},
	}, req.Header)
	s.lastInjectedIDsMu.Lock()
	ids := s.lastInjectedIDs[threadID]
	s.lastInjectedIDsMu.Unlock()
	if ids == nil || ids[9001] != "associative" {
		t.Errorf("reflection tracking missing associative id 9001 for thread %q: %v", threadID, ids)
	}
}

// Review F2 regression (corrected by Proofboy): with a cold timestamp
// store (restart, never-seen history), NO assistant may receive a
// timestamp that is not its own. respTime describes only the newest
// assistant turn (the live response pair); earlier ones stay untouched
// and byte-stable. Turn 2 must not rewrite turn 1's bytes.
//
// Sequence: the session is served live first (turn 0 ends with a user
// message, setting lastRaw). Turn 1 then carries a history whose newest
// assistant is the direct successor — it may carry the real response
// time. The older assistant stays untouched. Turn 2 replays both.
func TestAssocCacheStability_ResponsesColdStoreAssistantsStable(t *testing.T) {
	url, forwarded := recordingUpstream(t)
	s := los26aHandlerServer(t, url)
	s.cfg.OpenAITargetURL = url
	s.cfg.FeatureDefaults = &config.FeatureGates{AssocContext: true}
	los33GateDaemon(t, s)

	const threadID = "opencode:ses_resp_cold"

	send := func(session, input string) string {
		t.Helper()
		body := `{"model":"gpt-5.4","input":` + input + `}`
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
		req.Header.Set("x-opencode-session", session)
		w := httptest.NewRecorder()
		s.handleResponses(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", w.Code, w.Body)
		}
		return forwarded()
	}

	// Turn 0: live question ends the request (lastRaw=3 afterwards).
	send("ses_resp_cold", `[{"role":"user","content":"first"},{"role":"assistant","content":"one"},{"role":"user","content":"second"}]`)
	s.responseTsMu.Lock()
	s.responseTimes[threadID] = time.Now()
	s.responseTsMu.Unlock()

	// Turn 1: "two" is the direct successor of the served request.
	hist := `[{"role":"user","content":"first"},{"role":"assistant","content":"one"},{"role":"user","content":"second"},{"role":"assistant","content":"two"},{"role":"user","content":"third"}]`
	got1 := send("ses_resp_cold", hist)
	assistants1 := responsesAssistantContents(t, got1)
	if len(assistants1) != 2 {
		t.Fatalf("want 2 assistant messages, got %d: %s", len(assistants1), got1)
	}
	// The older one ("one") is historical for this request: untouched.
	if assistants1[0] != "one" {
		t.Errorf("older historical assistant must stay untouched, got %q", assistants1[0])
	}
	// The newest is the live response pair: real response time allowed.
	if !strings.Contains(assistants1[1], "[msg:") {
		t.Errorf("newest (live) assistant want [msg:N] annotation, got %q", assistants1[1])
	}

	// Turn 2: same history plus one more exchange; earlier assistant bytes
	// must be identical (a restart-cold store must not rewrite them).
	hist2 := `[{"role":"user","content":"first"},{"role":"assistant","content":"one"},{"role":"user","content":"second"},{"role":"assistant","content":"two"},{"role":"user","content":"third"},{"role":"assistant","content":"three"},{"role":"user","content":"fourth"}]`
	got2 := send("ses_resp_cold", hist2)
	assistants2 := responsesAssistantContents(t, got2)
	if len(assistants2) != 3 {
		t.Fatalf("want 3 assistant messages, got %d: %s", len(assistants2), got2)
	}
	for i := range assistants1 {
		if assistants2[i] != assistants1[i] {
			t.Errorf("assistant %d changed between turns:\nturn1: %q\nturn2: %q", i, assistants1[i], assistants2[i])
		}
	}
}

// Proofboy regression (parity): a history that arrives WITHOUT a prior
// responseTimes entry (resumed/new session with existing history) must
// never receive an invented timestamp on its historical assistant
// messages. The first request delivers them as-is; later turns must keep
// those exact bytes.
func TestAssocCacheStability_ResponsesHistoricalAssistantsUntouched(t *testing.T) {
	url, forwarded := recordingUpstream(t)
	s := los26aHandlerServer(t, url)
	s.cfg.OpenAITargetURL = url
	s.cfg.FeatureDefaults = &config.FeatureGates{AssocContext: true}
	los33GateDaemon(t, s)
	// Deliberately NO s.responseTimes pre-seed for this thread.

	send := func(session, input string) string {
		t.Helper()
		body := `{"model":"gpt-5.4","input":` + input + `}`
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
		req.Header.Set("x-opencode-session", session)
		w := httptest.NewRecorder()
		s.handleResponses(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", w.Code, w.Body)
		}
		return forwarded()
	}

	hist := `[{"role":"user","content":"Hallo"},{"role":"assistant","content":"Hallo"},{"role":"user","content":"check the prompt profile routing"}]`
	got1 := send("ses_resp_hist", hist)
	a1 := responsesAssistantContents(t, got1)
	if len(a1) != 1 || a1[0] != "Hallo" {
		t.Fatalf("turn1 historical assistant must stay untouched, got %v: %s", a1, got1)
	}

	// Identical retry.
	gotRetry := send("ses_resp_hist", hist)
	aR := responsesAssistantContents(t, gotRetry)
	if len(aR) != 1 || aR[0] != "Hallo" {
		t.Errorf("retry changed historical assistant: %v", aR)
	}

	// Normal follow-up.
	hist2 := `[{"role":"user","content":"Hallo"},{"role":"assistant","content":"Hallo"},{"role":"user","content":"check the prompt profile routing"},{"role":"assistant","content":"ok"},{"role":"user","content":"next"}]`
	got2 := send("ses_resp_hist", hist2)
	a2 := responsesAssistantContents(t, got2)
	if len(a2) != 2 || a2[0] != "Hallo" {
		t.Errorf("follow-up changed historical assistant: %v", a2)
	}
}

// Proofboy regression (chat, timestamps=true): a historical assistant in a
// resumed history gets [msg:N] from InjectTimestamps on turn 1; it must
// never gain an invented [time] on a later turn.
func TestAssocCacheStability_ChatHistoricalAssistantStable(t *testing.T) {
	url, forwarded := recordingUpstream(t)
	s := los26aHandlerServer(t, url)
	s.cfg.OpenAITargetURL = url
	s.cfg.FeatureDefaults = &config.FeatureGates{Timestamps: true, AssocContext: true}
	los33GateDaemon(t, s)

	sendChat := func(msgs []OpenAIMessage) string {
		t.Helper()
		body, err := json.Marshal(OpenAIChatRequest{Model: "deepseek-chat", Messages: msgs})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("x-opencode-session", "ses_chat_hist")
		w := httptest.NewRecorder()
		s.handleOpenAICompletions(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", w.Code, w.Body)
		}
		return forwarded()
	}

	question := strings.Repeat("context ", 10) + "check the prompt profile routing"
	got1 := sendChat([]OpenAIMessage{
		{Role: "user", Content: "Hallo"},
		{Role: "assistant", Content: "Hallo"},
		{Role: "user", Content: question},
	})
	first := chatAssistantContent(t, got1)
	if !strings.Contains(first, "[msg:2]") || strings.Contains(first, "20") && strings.Contains(first, ":") && !strings.HasPrefix(first, "[msg:") {
		t.Fatalf("turn1 historical assistant shape unexpected: %q", first)
	}
	if strings.HasPrefix(first, "[So ") || strings.HasPrefix(first, "[Mo ") || strings.HasPrefix(first, "[Di ") || strings.HasPrefix(first, "[Mi ") || strings.HasPrefix(first, "[Do ") || strings.HasPrefix(first, "[Fr ") || strings.HasPrefix(first, "[Sa ") {
		t.Fatalf("turn1 historical assistant got an invented timestamp: %q", first)
	}

	got2 := sendChat([]OpenAIMessage{
		{Role: "user", Content: "Hallo"},
		{Role: "assistant", Content: "Hallo"},
		{Role: "user", Content: question},
		{Role: "assistant", Content: "ok"},
		{Role: "user", Content: "next"},
	})
	second := chatAssistantContent(t, got2)
	if second != first {
		t.Errorf("historical assistant changed:\nturn1: %q\nturn2: %q", first, second)
	}
}

// chatAssistantContent returns the content of the first assistant message
// in a forwarded Chat-Completions body.
func chatAssistantContent(t *testing.T, body string) string {
	t.Helper()
	var req struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal([]byte(body), &req); err != nil {
		t.Fatalf("invalid forwarded body: %s", body)
	}
	for _, m := range req.Messages {
		if m.Role == "assistant" {
			return m.Content
		}
	}
	t.Fatalf("no assistant message in: %s", body)
	return ""
}

// responsesAssistantContents returns the content of every assistant message
// in a forwarded Responses body, in order.
func responsesAssistantContents(t *testing.T, body string) []string {
	t.Helper()
	var up struct {
		Input []struct {
			Role    string
			Content string
		}
	}
	if err := json.Unmarshal([]byte(body), &up); err != nil {
		t.Fatalf("invalid forwarded body: %s", body)
	}
	var out []string
	for _, m := range up.Input {
		if m.Role == "assistant" {
			out = append(out, m.Content)
		}
	}
	return out
}

// anthropicPrefixEntries renders a forwarded Anthropic body the way the
// Proofboy check does: system first, then one JSON string per message.
func anthropicPrefixEntries(t *testing.T, body string) []string {
	t.Helper()
	var req struct {
		System   json.RawMessage   `json:"system"`
		Messages []json.RawMessage `json:"messages"`
	}
	if err := json.Unmarshal([]byte(body), &req); err != nil {
		t.Fatalf("invalid forwarded body: %s", body)
	}
	out := []string{string(req.System)}
	for _, m := range req.Messages {
		out = append(out, string(m))
	}
	return out
}

// Proofboy regression (Anthropic via OpenCode session header): the whole
// provider prefix — system plus every earlier message, including content
// shape (string vs block array) and reminder texts — must be byte-stable
// across retry and follow-up turns.
func TestAssocCacheStability_AnthropicOpenCodePrefixStable(t *testing.T) {
	url, forwarded := recordingUpstream(t)
	s := los26aHandlerServer(t, url)
	s.cfg.TargetURL = url
	s.cfg.SawtoothEnabled = true
	s.cfg.FeatureDefaults = &config.FeatureGates{
		AssocContext: true, Timestamps: true, SkillEval: true, ThinkReminder: true,
	}
	los33GateDaemon(t, s)

	wireFakeDaemon(t, s, func(method string, _ map[string]any) string {
		switch method {
		case "hybrid_search":
			return `{"results":[{"id":"9001","content":"ASSOC-CONTROL","score":80,"origin_tool":"user","project":""}]}`
		case "generate_briefing":
			return `{"text":"LOS33-BRIEFING","code_map":""}`
		default:
			return "null"
		}
	})
	s.skillTracker = newSkillHintTracker()

	send := func(msgs string) string {
		t.Helper()
		body := `{"model":"claude-sonnet-5","max_tokens":32,"stream":false,"thinking":{"type":"adaptive"},` +
			`"system":[{"type":"text","text":"Primary working directory: /home/tester/memory/yesmem"}],` +
			`"messages":[` + msgs + `]}`
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("x-opencode-session", "ses_anthropic_oc")
		w := httptest.NewRecorder()
		s.handleMessages(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", w.Code, w.Body)
		}
		return forwarded()
	}

	question := strings.Repeat("context ", 10) + "check the prompt profile routing oktober"
	first := `{"role":"user","content":"Hallo"},{"role":"assistant","content":"Hallo"},{"role":"user","content":"` + question + `"}`
	followUp := first + `,{"role":"assistant","content":"ok"},{"role":"user","content":"next one please"}`

	got1 := send(first)
	p1 := anthropicPrefixEntries(t, got1)
	if n := strings.Count(got1, "ASSOC-CONTROL"); n != 1 {
		t.Fatalf("turn1 want exactly one assoc hit, got %d: %s", n, got1)
	}

	// Identical retry: entire prefix byte-identical.
	gotRetry := send(first)
	pR := anthropicPrefixEntries(t, gotRetry)
	if len(pR) != len(p1) {
		t.Fatalf("retry prefix length differs: %d vs %d", len(p1), len(pR))
	}
	for i := range p1 {
		if pR[i] != p1[i] {
			t.Errorf("retry changed prefix entry %d:\nfirst: %s\nretry: %s", i, p1[i], pR[i])
		}
	}

	// Normal follow-up: every earlier entry byte-identical.
	got2 := send(followUp)
	p2 := anthropicPrefixEntries(t, got2)
	if len(p2) < len(p1) {
		t.Fatalf("follow-up prefix shrank: %d vs %d", len(p2), len(p1))
	}
	for i := range p1 {
		if p2[i] != p1[i] {
			t.Errorf("follow-up changed prefix entry %d:\nfirst: %s\nnext:  %s", i, p1[i], p2[i])
		}
	}
	if n := strings.Count(got2, "ASSOC-CONTROL"); n != 1 {
		t.Errorf("follow-up want exactly one assoc hit, got %d: %s", n, got2)
	}
}

// Consequence F1+F2 regression (Anthropic defaults: timestamps=false,
// skill_eval+think_reminder+briefing on): the frozen skill-eval and think
// reminder must actually reach the wire, and the briefing turn must still
// be injected when the think reminder was frozen.
func TestAssocCacheStability_AnthropicFrozenHintsReachWireAndBriefingStays(t *testing.T) {
	url, forwarded := recordingUpstream(t)
	s := los26aHandlerServer(t, url)
	s.cfg.TargetURL = url
	s.cfg.SawtoothEnabled = true
	// Prod-like defaults for claude (config.go): timestamps OFF.
	s.cfg.FeatureDefaults = &config.FeatureGates{
		AssocContext: true, SkillEval: true, ThinkReminder: true, Briefing: true,
	}
	wireFakeDaemon(t, s, func(method string, _ map[string]any) string {
		switch method {
		case "hybrid_search":
			return `{"results":[{"id":"9001","content":"ASSOC-CONTROL","score":80,"origin_tool":"user","project":""}]}`
		case "generate_briefing":
			return `{"text":"LOS33-BRIEFING","code_map":""}`
		default:
			return "null"
		}
	})
	s.skillTracker = newSkillHintTracker()

	question := strings.Repeat("context ", 10) + "check the prompt profile routing oktober"
	body := `{"model":"claude-sonnet-5","max_tokens":32,"stream":false,"thinking":{"type":"adaptive"},` +
		`"system":[{"type":"text","text":"Primary working directory: /home/tester/memory/yesmem"}],` +
		`"messages":[{"role":"user","content":"Hallo"},{"role":"assistant","content":"Hallo"},{"role":"user","content":"` + question + `"}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-opencode-session", "ses_anthropic_defaults")
	w := httptest.NewRecorder()
	s.handleMessages(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body)
	}
	got := forwarded()
	for _, marker := range []string{"ASSOC-CONTROL", "[skill-eval]", "hybrid_search() to check your memory", "LOS33-BRIEFING"} {
		if !strings.Contains(got, marker) {
			t.Errorf("defaults turn missing %q on the wire: %s", marker, got)
		}
	}
}

// Proofboy regression (pure hints, timestamps=false): a follow-up question
// WITHOUT an assoc hit still receives frozen skill/think hints. The next
// request must keep that exact message byte-identical instead of dropping
// the hints (and their [time] BuildMeta prefix) when no AssocAnchor exists.
func TestAssocCacheStability_ResponsesPureHintsNoHitStable(t *testing.T) {
	url, forwarded := recordingUpstream(t)
	s := los26aHandlerServer(t, url)
	s.cfg.OpenAITargetURL = url
	s.cfg.SawtoothEnabled = true
	// Prod-like: timestamps OFF, hints ON. The daemon only hits on "oktober".
	s.cfg.FeatureDefaults = &config.FeatureGates{
		AssocContext: true, SkillEval: true, ThinkReminder: true,
	}
	wireFakeDaemon(t, s, func(method string, params map[string]any) string {
		switch method {
		case "hybrid_search":
			if strings.Contains(fmt.Sprint(params["query"]), "oktober") {
				return `{"results":[{"id":"73315","content":"ASSOC-CONTROL","score":80,"origin_tool":"user","project":""}]}`
			}
			return `{"results":[]}`
		case "generate_briefing":
			return `{"text":"LOS33-BRIEFING","code_map":""}`
		default:
			return "null"
		}
	})
	s.skillTracker = newSkillHintTracker()

	send := func(input string) string {
		t.Helper()
		body := `{"model":"gpt-5.4","instructions":"Primary working directory: /home/tester/memory/yesmem","input":` + input + `}`
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
		req.Header.Set("x-opencode-session", "ses_resp_pure")
		req.Header.Set("User-Agent", "opencode")
		w := httptest.NewRecorder()
		s.handleResponses(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", w.Code, w.Body)
		}
		return forwarded()
	}

	base := `[{"role":"user","content":"Hallo"},{"role":"assistant","content":"Hallo"},{"role":"user","content":"` +
		strings.Repeat("context ", 10) + `was haben wir im Oktober gearbeitet?"}]`
	follow := `[{"role":"user","content":"Hallo"},{"role":"assistant","content":"Hallo"},{"role":"user","content":"` +
		strings.Repeat("context ", 10) + `was haben wir im Oktober gearbeitet?"},{"role":"assistant","content":"ok"},{"role":"user","content":"Erkläre die nächste Herausforderung"}]`
	third := `[{"role":"user","content":"Hallo"},{"role":"assistant","content":"Hallo"},{"role":"user","content":"` +
		strings.Repeat("context ", 10) + `was haben wir im Oktober gearbeitet?"},{"role":"assistant","content":"ok"},{"role":"user","content":"Erkläre die nächste Herausforderung"},{"role":"assistant","content":"gut"},{"role":"user","content":"und weiter?"}]`

	got1 := send(base)
	if n := strings.Count(got1, "ASSOC-CONTROL"); n != 1 {
		t.Fatalf("turn1 want one hit: %s", got1)
	}
	gotFollow := send(follow)
	followMsg := lastResponsesUserContent(t, gotFollow)
	if !strings.Contains(followMsg, "[skill-eval]") || !strings.Contains(followMsg, "[think-reminder]") {
		t.Fatalf("no-hit follow-up must still carry frozen hints: %q", followMsg)
	}
	if strings.Contains(followMsg, "ASSOC-CONTROL") {
		t.Fatalf("no-hit follow-up must not carry the assoc hit: %q", followMsg)
	}

	gotThird := send(third)
	entriesFollow := responsesPrefixEntries(t, gotFollow)
	entriesThird := responsesPrefixEntries(t, gotThird)
	for i := range entriesFollow {
		if entriesThird[i] != entriesFollow[i] {
			t.Errorf("pure-hint prefix changed at entry %d:\nfirst: %s\nnext:  %s", i, entriesFollow[i], entriesThird[i])
		}
	}
}

// lastResponsesUserContent returns the content of the last user message in
// a forwarded Responses body.
func lastResponsesUserContent(t *testing.T, body string) string {
	t.Helper()
	var up struct {
		Input []struct {
			Role    string
			Content string
		}
	}
	if err := json.Unmarshal([]byte(body), &up); err != nil {
		t.Fatalf("invalid forwarded body: %s", body)
	}
	for i := len(up.Input) - 1; i >= 0; i-- {
		if up.Input[i].Role == "user" {
			return up.Input[i].Content
		}
	}
	t.Fatalf("no user message in: %s", body)
	return ""
}

// responsesPrefixEntries renders a forwarded Responses body as
// instructions + one JSON string per input message.
func responsesPrefixEntries(t *testing.T, body string) []string {
	t.Helper()
	var up struct {
		Instructions string            `json:"instructions"`
		Input        []json.RawMessage `json:"input"`
	}
	if err := json.Unmarshal([]byte(body), &up); err != nil {
		t.Fatalf("invalid forwarded body: %s", body)
	}
	out := []string{up.Instructions}
	for _, m := range up.Input {
		out = append(out, string(m))
	}
	return out
}

// Proofboy regression (Anthropic/OpenCode, pure hints): same no-hit
// follow-up shape as the Responses case, via the x-opencode-session header.
func TestAssocCacheStability_AnthropicPureHintsNoHitStable(t *testing.T) {
	url, forwarded := recordingUpstream(t)
	s := los26aHandlerServer(t, url)
	s.cfg.TargetURL = url
	s.cfg.SawtoothEnabled = true
	s.cfg.FeatureDefaults = &config.FeatureGates{
		AssocContext: true, SkillEval: true, ThinkReminder: true, Briefing: true,
	}
	wireFakeDaemon(t, s, func(method string, params map[string]any) string {
		switch method {
		case "hybrid_search":
			if strings.Contains(fmt.Sprint(params["query"]), "oktober") {
				return `{"results":[{"id":"73315","content":"ASSOC-CONTROL","score":80,"origin_tool":"user","project":""}]}`
			}
			return `{"results":[]}`
		case "generate_briefing":
			return `{"text":"LOS33-BRIEFING","code_map":""}`
		default:
			return "null"
		}
	})
	s.skillTracker = newSkillHintTracker()

	send := func(msgs string) string {
		t.Helper()
		body := `{"model":"claude-sonnet-5","max_tokens":32,"stream":false,"thinking":{"type":"adaptive"},` +
			`"system":[{"type":"text","text":"Primary working directory: /home/tester/memory/yesmem"}],` +
			`"messages":[` + msgs + `]}`
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("x-opencode-session", "ses_anthropic_pure")
		req.Header.Set("User-Agent", "opencode")
		w := httptest.NewRecorder()
		s.handleMessages(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", w.Code, w.Body)
		}
		return forwarded()
	}

	question := strings.Repeat("context ", 10) + "was haben wir im Oktober gearbeitet?"
	first := `{"role":"user","content":"Hallo"},{"role":"assistant","content":"Hallo"},{"role":"user","content":"` + question + `"}`
	followUp := first + `,{"role":"assistant","content":"ok"},{"role":"user","content":"Erkläre die nächste Herausforderung"}`
	third := followUp + `,{"role":"assistant","content":"gut"},{"role":"user","content":"und weiter?"}`

	got1 := send(first)
	if n := strings.Count(got1, "ASSOC-CONTROL"); n != 1 {
		t.Fatalf("turn1 want one hit: %s", got1)
	}
	gotFollow := send(followUp)
	followEntries := anthropicPrefixEntries(t, gotFollow)
	last := followEntries[len(followEntries)-1]
	if !strings.Contains(last, "[skill-eval]") || !strings.Contains(last, "[think-reminder]") {
		t.Fatalf("no-hit follow-up must still carry frozen hints: %s", last)
	}
	if strings.Contains(last, "ASSOC-CONTROL") {
		t.Fatalf("no-hit follow-up must not carry the assoc hit: %s", last)
	}

	gotThird := send(third)
	thirdEntries := anthropicPrefixEntries(t, gotThird)
	for i := range followEntries {
		if thirdEntries[i] != followEntries[i] {
			t.Errorf("pure-hint prefix changed at entry %d:\nfirst: %s\nnext:  %s", i, followEntries[i], thirdEntries[i])
		}
	}
}

// anthropicUserContent returns the text of the first user message containing
// needle in a forwarded Anthropic body (string content or text blocks joined).
func anthropicUserContent(t *testing.T, body, needle string) string {
	t.Helper()
	var req struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal([]byte(body), &req); err != nil {
		t.Fatalf("invalid forwarded body: %s", body)
	}
	for _, m := range req.Messages {
		if m.Role != "user" {
			continue
		}
		var s string
		text := ""
		if err := json.Unmarshal(m.Content, &s); err == nil {
			text = s
		} else {
			var blocks []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			}
			if err := json.Unmarshal(m.Content, &blocks); err == nil {
				var sb strings.Builder
				for _, b := range blocks {
					if b.Type == "text" {
						sb.WriteString(b.Text)
					}
				}
				text = sb.String()
			}
		}
		if strings.Contains(text, needle) {
			return text
		}
	}
	t.Fatalf("no user message containing %q in: %s", needle, body)
	return ""
}

// F3: InjectTimestampsGated must not render hints whose feature is off.
func TestAssocCacheStability_InjectTimestampsGatedDisabledHints(t *testing.T) {
	ts := NewTimestampStore()
	msgs := []any{
		map[string]any{"role": "user", "content": "Hallo"},
		map[string]any{"role": "assistant", "content": "Hallo"},
		map[string]any{"role": "user", "content": strings.Repeat("context ", 10) + "was haben wir im Oktober gearbeitet?"},
	}
	ts.Store("sess-f3", 3, &TimestampMeta{
		Timestamp:      "Mo 2026-12-14 09:00:00",
		AssocAnchor:    collapseAnchor(msgs, 3),
		SkillEval:      "[skill-eval]LOS33-SKILL[/skill-eval]",
		ThinkReminder:  "LOS33-THINK",
		Rules:          "LOS33-RULES",
		LoopWarning:    "LOS33-LOOP",
		PlanCheckpoint: "LOS33-PLAN",
	})
	gates := &replayGates{assoc: true} // skill/think/rules/loop/plan off
	InjectTimestampsGated(ts, "sess-f3", msgs, 3, 0, 0, gates)
	text := extractTextFromMessage(msgs[2].(map[string]any))
	for _, leak := range []string{"LOS33-SKILL", "LOS33-THINK", "LOS33-RULES", "LOS33-LOOP", "LOS33-PLAN"} {
		if strings.Contains(text, leak) {
			t.Fatalf("disabled hint %q leaked via InjectTimestampsGated: %s", leak, text)
		}
	}
	if !strings.Contains(text, "[msg:3]") {
		t.Fatalf("timestamp line must still render: %s", text)
	}
}

// F4: Parity assistant replay must refuse foreign user entries (anchor/hints).
func TestAssocCacheStability_ResponsesAssistantRefusesForeignEntry(t *testing.T) {
	url, forwarded := recordingUpstream(t)
	s := los26aHandlerServer(t, url)
	s.cfg.OpenAITargetURL = url
	s.cfg.SawtoothEnabled = true
	s.cfg.FeatureDefaults = &config.FeatureGates{
		AssocContext: true, SkillEval: true, ThinkReminder: true,
	}
	wireFakeDaemon(t, s, func(method string, params map[string]any) string {
		switch method {
		case "hybrid_search":
			if strings.Contains(fmt.Sprint(params["query"]), "oktober") {
				return `{"results":[{"id":"73315","content":"ASSOC-CONTROL","score":80,"origin_tool":"user","project":""}]}`
			}
			return `{"results":[]}`
		case "generate_briefing":
			return `{"text":"LOS33-BRIEFING","code_map":""}`
		default:
			return "null"
		}
	})
	s.skillTracker = newSkillHintTracker()

	send := func(input string) string {
		t.Helper()
		body := `{"model":"gpt-5.4","instructions":"Primary working directory: /home/tester/memory/yesmem","input":` + input + `}`
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
		req.Header.Set("x-opencode-session", "ses_resp_f4")
		req.Header.Set("User-Agent", "opencode")
		w := httptest.NewRecorder()
		s.handleResponses(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", w.Code, w.Body)
		}
		return forwarded()
	}

	base := `[{"role":"user","content":"Hallo"},{"role":"assistant","content":"Hallo"},{"role":"user","content":"` +
		strings.Repeat("context ", 10) + `was haben wir im Oktober gearbeitet?"}]`
	got1 := send(base)
	if n := strings.Count(got1, "ASSOC-CONTROL"); n != 1 {
		t.Fatalf("turn1 want one hit: %s", got1)
	}
	// User entry at raw position 3 now carries the frozen timestamp+anchor.
	// Simulate an edit that turns that position into an assistant message:
	// the parity replay must not stamp the foreign user time onto it.
	edited := `[{"role":"user","content":"Hallo"},{"role":"assistant","content":"Hallo"},{"role":"assistant","content":"` +
		strings.Repeat("context ", 10) + `was haben wir im Oktober gearbeitet?"},{"role":"user","content":"Erkläre die nächste Herausforderung"}]`
	gotEdited := send(edited)
	entries := responsesPrefixEntries(t, gotEdited)
	if len(entries) < 4 {
		t.Fatalf("edited turn too short: %s", gotEdited)
	}
	// entries[0] is instructions; entries[3] is the edited assistant.
	if strings.Contains(entries[3], "[msg:") {
		t.Fatalf("foreign user timestamp leaked onto edited assistant: %s", entries[3])
	}
}

// F5: all-gated-off replay must still report replayed (no re-freeze), and a
// flip retry must not accumulate duplicate hint lines.
func TestAssocCacheStability_AllGatesOffReplayReturnsTrue(t *testing.T) {
	ts := NewTimestampStore()
	msgs := []any{
		map[string]any{"role": "user", "content": "Hallo"},
		map[string]any{"role": "user", "content": strings.Repeat("context ", 10) + "was haben wir im Oktober gearbeitet?"},
	}
	ts.Store("sess-f5", 2, &TimestampMeta{
		Timestamp:     "Mo 2026-12-14 09:00:00",
		AssocAnchor:   collapseAnchor(msgs, 2),
		SkillEval:     "[skill-eval]LOS33-SKILL[/skill-eval]",
		ThinkReminder: "LOS33-THINK",
	})
	off := &replayGates{} // all off
	if !ts.replayFrozenContextGated("sess-f5", msgs, 0, 0, false, off) {
		t.Fatalf("all-off replay of unchanged last message must return true")
	}
	// Retry flip: client resends the delivered bytes (hints already in the
	// text). The anchor was computed on those delivered bytes, so store it
	// that way here — exactly what a real frozen entry carries.
	on := &replayGates{skill: true, think: true}
	msgs2 := []any{
		map[string]any{"role": "user", "content": "Hallo"},
		map[string]any{"role": "user", "content": "[think-reminder] LOS33-THINK\n[skill-eval]LOS33-SKILL[/skill-eval]\n" + strings.Repeat("context ", 10) + "was haben wir im Oktober gearbeitet?"},
	}
	ts.Store("sess-f5", 2, &TimestampMeta{
		Timestamp:     "Mo 2026-12-14 09:00:00",
		AssocAnchor:   collapseAnchor(msgs2, 2),
		SkillEval:     "[skill-eval]LOS33-SKILL[/skill-eval]",
		ThinkReminder: "LOS33-THINK",
	})
	if !ts.replayFrozenContextGated("sess-f5", msgs2, 0, 0, false, on) {
		t.Fatalf("flip retry of already-delivered hints must return true")
	}
	text := extractTextFromMessage(msgs2[1].(map[string]any))
	if strings.Count(text, "LOS33-SKILL") != 1 || strings.Count(text, "LOS33-THINK") != 1 {
		t.Fatalf("hints duplicated after flip retry: %s", text)
	}
}

// Tool-result chain (Anthropic): a tool_result turn must never receive
// freeze hints. The freeze stamps ThinkReminder onto the tool_result
// (because lastUserTextLen scans back to the earlier real question), which
// turns isUserInputTurn true for the skill-eval tail below, and the
// unfrozen skill-eval block then vanishes on the next tool call — a cache
// break per tool step. Every delivered prefix entry, tool_result
// included, must stay byte-identical across the whole chain.
func TestAssocCacheStability_AnthropicToolResultChainStable(t *testing.T) {
	url, forwarded := recordingUpstream(t)
	s := los26aHandlerServer(t, url)
	s.cfg.TargetURL = url
	s.cfg.SawtoothEnabled = true
	s.cfg.FeatureDefaults = &config.FeatureGates{
		AssocContext: true, SkillEval: true, ThinkReminder: true, Briefing: true,
	}
	wireFakeDaemon(t, s, func(method string, params map[string]any) string {
		switch method {
		case "hybrid_search":
			if strings.Contains(fmt.Sprint(params["query"]), "oktober") {
				return `{"results":[{"id":"73315","content":"ASSOC-CONTROL","score":80,"origin_tool":"user","project":""}]}`
			}
			return `{"results":[]}`
		case "generate_briefing":
			return `{"text":"LOS33-BRIEFING","code_map":""}`
		default:
			return "null"
		}
	})
	s.skillTracker = newSkillHintTracker()

	send := func(msgs string) string {
		t.Helper()
		body := `{"model":"claude-sonnet-5","max_tokens":32,"stream":false,"thinking":{"type":"adaptive"},` +
			`"system":[{"type":"text","text":"Primary working directory: /home/tester/memory/yesmem"}],` +
			`"messages":[` + msgs + `]}`
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("x-opencode-session", "ses_anthropic_toolchain")
		req.Header.Set("User-Agent", "opencode")
		w := httptest.NewRecorder()
		s.handleMessages(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", w.Code, w.Body)
		}
		return forwarded()
	}

	question := strings.Repeat("context ", 10) + "was haben wir im Oktober gearbeitet?"
	stepUser := `{"role":"user","content":"` + question + `"}`
	stepAssistantTool := `{"role":"assistant","content":[{"type":"text","text":"Prüfe das."},{"type":"tool_use","id":"toolu_1","name":"read","input":{"file_path":"/tmp/x"}}]}`
	stepToolResult1 := `{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"Dateiinhalt eins"}]}`
	stepAssistantTool2 := `{"role":"assistant","content":[{"type":"text","text":"Weiter."},{"type":"tool_use","id":"toolu_2","name":"read","input":{"file_path":"/tmp/y"}}]}`
	stepToolResult2 := `{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_2","content":"Dateiinhalt zwei"}]}`
	stepAssistant := `{"role":"assistant","content":"Erledigt."}`
	stepNextUser := `{"role":"user","content":"Erkläre die nächste Herausforderung"}`

	turns := []struct {
		name string
		body string
	}{
		{"user", stepUser},
		{"tool1", stepUser + "," + stepAssistantTool + "," + stepToolResult1},
		{"tool2", stepUser + "," + stepAssistantTool + "," + stepToolResult1 + "," + stepAssistantTool2 + "," + stepToolResult2},
		{"final", stepUser + "," + stepAssistantTool + "," + stepToolResult1 + "," + stepAssistantTool2 + "," + stepToolResult2 + "," + stepAssistant + "," + stepNextUser},
	}

	var prev []string
	for ti, turn := range turns {
		got := send(turn.body)
		entries := anthropicPrefixEntries(t, got)
		// The tool_result turns must carry no think/skill hints at all:
		// freezing them there makes the skill-eval tail appear and vanish.
		for ei, e := range entries {
			if strings.Contains(e, `"tool_result"`) && (strings.Contains(e, "[think-reminder]") || strings.Contains(e, "[skill-eval]")) {
				t.Fatalf("turn %s entry %d: hint frozen onto tool_result: %s", turn.name, ei, e)
			}
		}
		// System entry 0 can gain the briefing block on the first load
		// (async); instance stability of the message prefix itself is
		// what this test pins. Compare from entry 1 onward.
		msgsNow := entries[1:]
		if ti > 0 {
			if len(msgsNow) < len(prev) {
				t.Fatalf("turn %s shrank prefix: %d < %d", turn.name, len(msgsNow), len(prev))
			}
			for i := range prev {
				if msgsNow[i] != prev[i] {
					t.Fatalf("turn %s changed prefix entry %d:\nprev: %s\nnext: %s", turn.name, i, prev[i], msgsNow[i])
				}
			}
		}
		prev = msgsNow
	}
}

// Tool-result chain (Responses parity): the same freeze must not stamp a
// function_call_output turn via the parity path.
func TestAssocCacheStability_ResponsesToolChainStable(t *testing.T) {
	url, forwarded := recordingUpstream(t)
	s := los26aHandlerServer(t, url)
	s.cfg.OpenAITargetURL = url
	s.cfg.SawtoothEnabled = true
	s.cfg.FeatureDefaults = &config.FeatureGates{
		AssocContext: true, SkillEval: true, ThinkReminder: true,
	}
	wireFakeDaemon(t, s, func(method string, params map[string]any) string {
		switch method {
		case "hybrid_search":
			if strings.Contains(fmt.Sprint(params["query"]), "oktober") {
				return `{"results":[{"id":"73315","content":"ASSOC-CONTROL","score":80,"origin_tool":"user","project":""}]}`
			}
			return `{"results":[]}`
		case "generate_briefing":
			return `{"text":"LOS33-BRIEFING","code_map":""}`
		default:
			return "null"
		}
	})
	s.skillTracker = newSkillHintTracker()

	send := func(input string) string {
		t.Helper()
		body := `{"model":"gpt-5.4","instructions":"Primary working directory: /home/tester/memory/yesmem","input":[` + input + `]}`
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
		req.Header.Set("x-opencode-session", "ses_resp_toolchain")
		req.Header.Set("User-Agent", "opencode")
		w := httptest.NewRecorder()
		s.handleResponses(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", w.Code, w.Body)
		}
		return forwarded()
	}

	question := strings.Repeat("context ", 10) + "was haben wir im Oktober gearbeitet?"
	userQ := `{"role":"user","content":"` + question + `"}`
	assistantCall := `{"type":"function_call","call_id":"call_1","name":"read","arguments":"{\"file_path\":\"/tmp/x\"}"}`
	toolOut := `{"type":"function_call_output","call_id":"call_1","output":"Dateiinhalt eins"}`
	assistantCall2 := `{"type":"function_call","call_id":"call_2","name":"read","arguments":"{\"file_path\":\"/tmp/y\"}"}`
	toolOut2 := `{"type":"function_call_output","call_id":"call_2","output":"Dateiinhalt zwei"}`
	assistantDone := `{"role":"assistant","content":"Erledigt."}`
	nextUser := `{"role":"user","content":"Erkläre die nächste Herausforderung"}`

	turns := []struct {
		name string
		body string
	}{
		{"user", userQ},
		{"tool1", userQ + "," + assistantCall + "," + toolOut},
		{"tool2", userQ + "," + assistantCall + "," + toolOut + "," + assistantCall2 + "," + toolOut2},
		{"final", userQ + "," + assistantCall + "," + toolOut + "," + assistantCall2 + "," + toolOut2 + "," + assistantDone + "," + nextUser},
	}

	var prev []string
	for _, turn := range turns {
		got := send(turn.body)
		entries := responsesPrefixEntries(t, got)
		for ei, e := range entries {
			if strings.Contains(e, `"call_id"`) && (strings.Contains(e, "[think-reminder]") || strings.Contains(e, "[skill-eval]")) {
				t.Fatalf("turn %s entry %d: hint frozen onto tool output: %s", turn.name, ei, e)
			}
		}
		if prev != nil {
			if len(entries) < len(prev)-1 {
				t.Fatalf("turn %s shrank prefix: %d < %d", turn.name, len(entries), len(prev))
			}
			for i := 0; i+1 < len(prev) && i < len(entries); i++ {
				if entries[i] != prev[i] {
					t.Fatalf("turn %s changed prefix entry %d:\nprev: %s\nnext: %s", turn.name, i, prev[i], entries[i])
				}
			}
		}
		prev = entries
	}
}

// Security (5.4, final round): an edited message reusing a frozen position
// must not inherit ANY frozen hint, not just AssocContext. The anchor
// binds every hint on the entry; on mismatch (or anchorless legacy entry)
// all hint fields are scrubbed before rendering.
func TestAssocCacheStability_InjectTimestampsAnchorMismatchScrubsAllHints(t *testing.T) {
	ts := NewTimestampStore()
	orig := []any{
		map[string]any{"role": "user", "content": "Hallo"},
		map[string]any{"role": "assistant", "content": "Hallo"},
		map[string]any{"role": "user", "content": strings.Repeat("context ", 10) + "was haben wir im Oktober gearbeitet?"},
	}
	ts.Store("sess-sec", 3, &TimestampMeta{
		Timestamp:      "Mo 2026-12-14 09:00:00",
		AssocAnchor:    collapseAnchor(orig, 3),
		AssocContext:   "LOS33-ASSOC",
		SkillEval:      "[skill-eval]LOS33-SKILL[/skill-eval]",
		ThinkReminder:  "LOS33-THINK",
		Rules:          "LOS33-RULES",
		LoopWarning:    "LOS33-LOOP",
		PlanCheckpoint: "LOS33-PLAN",
		PlanNudge:      "LOS33-NUDGE",
		DocsHint:       "LOS33-DOCS",
		Channel:        "LOS33-CHANNEL",
		DocContext:     "LOS33-DOCCTX",
	})
	gates := &replayGates{assoc: true, skill: true, think: true, rules: true, loopWarn: true, planCheckpoint: true}

	// Edited message at the same position: anchor no longer matches.
	edited := []any{
		map[string]any{"role": "user", "content": "Hallo"},
		map[string]any{"role": "assistant", "content": "Hallo"},
		map[string]any{"role": "user", "content": "Völlig neue Frage ohne Bezug zur alten"},
	}
	InjectTimestampsGated(ts, "sess-sec", edited, 3, 0, 0, gates)
	text := extractTextFromMessage(edited[2].(map[string]any))
	for _, leak := range []string{"LOS33-ASSOC", "LOS33-SKILL", "LOS33-THINK", "LOS33-RULES", "LOS33-LOOP", "LOS33-PLAN", "LOS33-NUDGE", "LOS33-DOCS", "LOS33-CHANNEL", "LOS33-DOCCTX"} {
		if strings.Contains(text, leak) {
			t.Fatalf("anchor-mismatched hint %q leaked into edited message: %s", leak, text)
		}
	}
	if !strings.Contains(text, "[msg:3]") {
		t.Fatalf("timestamp line must still render: %s", text)
	}

	// Anchorless legacy entry: same scrub, even with pure hints only.
	ts2 := NewTimestampStore()
	ts2.Store("sess-sec", 3, &TimestampMeta{
		Timestamp:     "Mo 2026-12-14 09:00:00",
		ThinkReminder: "LOS33-THINK",
		SkillEval:     "[skill-eval]LOS33-SKILL[/skill-eval]",
	})
	msgs := []any{
		map[string]any{"role": "user", "content": "Hallo"},
		map[string]any{"role": "assistant", "content": "Hallo"},
		map[string]any{"role": "user", "content": strings.Repeat("context ", 10) + "was haben wir im Oktober gearbeitet?"},
	}
	InjectTimestampsGated(ts2, "sess-sec", msgs, 3, 0, 0, gates)
	text2 := extractTextFromMessage(msgs[2].(map[string]any))
	for _, leak := range []string{"LOS33-THINK", "LOS33-SKILL"} {
		if strings.Contains(text2, leak) {
			t.Fatalf("anchorless hint %q leaked: %s", leak, text2)
		}
	}
}

package proxy

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// #137214 A5: the pre-collapse seam. A skill activated in this very turn
// (tool_use Skill in the history, no user input before the collapse) must be
// known when the collapse renders; otherwise the skill block is missing from
// the request that already collapsed. The daemon RPC for the content happens
// only here, once the block is selected.
func TestArchiv137214SkillObservedBeforeCollapse(t *testing.T) {
	var mu sync.Mutex
	var upstream string
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		upstream = string(raw)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"usage":{"input_tokens":10,"output_tokens":1}}`))
	}))
	defer backend.Close()

	s := los26aHandlerServer(t, backend.URL)
	wireFakeDaemon(t, s, func(method string, _ map[string]any) string {
		if method == "get_skill_content" {
			return `{"content":"skill-body-137214"}`
		}
		return `[]`
	})
	s.cfg.TokenThreshold = 32000

	filler := strings.Repeat(" filler", 1200)
	msgs := []any{
		map[string]any{"role": "user", "content": "start the task " + filler},
		map[string]any{"role": "assistant", "content": []any{
			map[string]any{"type": "tool_use", "id": "tu1", "name": "Skill", "input": map[string]any{"skill": "test-driven-development"}},
		}},
		map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": "tu1", "content": "skill loaded"},
		}},
	}
	for i := 0; i < 14; i++ {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		msgs = append(msgs, map[string]any{"role": role, "content": filler})
	}
	msgs = append(msgs, map[string]any{"role": "user", "content": "continue " + filler})

	payload, err := json.Marshal(map[string]any{
		"model":    "claude-opus-4-6",
		"stream":   false,
		"thinking": map[string]any{"type": "adaptive"},
		"system":   []any{map[string]any{"type": "text", "text": "Primary working directory: /home/tester/memory/yesmem"}},
		"messages": msgs,
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(string(payload)))
	req.Header.Set("X-Claude-Code-Session-Id", "ses_archiv137214_observe")
	rec := httptest.NewRecorder()
	s.handleMessages(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("handleMessages status %d: %s", rec.Code, rec.Body.String())
	}
	mu.Lock()
	body := upstream
	mu.Unlock()
	if !strings.Contains(body, "[Archiv:") {
		t.Fatal("no collapse happened; the fixture is below the threshold")
	}
	if !strings.Contains(body, "[skill:test-driven-development]") {
		t.Fatalf("skill activated in the same turn was not injected after the collapse")
	}
}

// Same seam on the OpenAI-parity path: the pipeline receives the
// Anthropic-shape history after translation (see briefing_stay_cached_test.go).
func TestArchiv137214SkillObservedBeforeCollapseOpenAIPath(t *testing.T) {
	s := los26aHandlerServer(t, "http://127.0.0.1:1")
	wireFakeDaemon(t, s, func(method string, _ map[string]any) string {
		if method == "get_skill_content" {
			return `{"content":"skill-body-137214"}`
		}
		return `[]`
	})
	s.cfg.TokenThreshold = 32000

	filler := strings.Repeat(" filler", 1200)
	msgs := []any{
		map[string]any{"role": "user", "content": "start the task " + filler},
		map[string]any{"role": "assistant", "content": []any{
			map[string]any{"type": "tool_use", "id": "tu1", "name": "Skill", "input": map[string]any{"skill": "test-driven-development"}},
		}},
		map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": "tu1", "content": "skill loaded"},
		}},
	}
	for i := 0; i < 14; i++ {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		msgs = append(msgs, map[string]any{"role": role, "content": filler})
	}
	msgs = append(msgs, map[string]any{"role": "user", "content": "continue " + filler})

	req := map[string]any{"model": "claude-opus-4-6", "messages": msgs}
	ctx := s.prepareOpenAIRequestContext(req, 1, "", "ses_archiv137214_observe", "opencode/1.2.3", nil)
	if !ctx.ThreadIsSession {
		t.Fatal("fixture thread is not session-keyed")
	}
	s.runOpenAIParityPipeline(req, &ctx)

	raw, err := json.Marshal(req["messages"])
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	if !strings.Contains(body, "[Archiv:") {
		t.Fatal("no collapse happened; the fixture is below the threshold")
	}
	if !strings.Contains(body, "[skill:test-driven-development]") {
		t.Fatalf("skill activated in the same turn was not injected after the collapse")
	}
}

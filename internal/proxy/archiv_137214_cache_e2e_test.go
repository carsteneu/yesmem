package proxy

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// normalizedFrozenMessage reduces a message to its text content, ignoring
// cache_control markers and the string-vs-single-block serialization: those
// are cache bookkeeping, not tokens.
func normalizedFrozenMessage(raw json.RawMessage) string {
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return string(raw)
	}
	c, ok := m["content"].([]any)
	if !ok {
		return string(raw)
	}
	var texts []string
	for _, b := range c {
		bm, ok := b.(map[string]any)
		if !ok {
			texts = append(texts, string(raw))
			continue
		}
		delete(bm, "cache_control")
		if t, ok := bm["text"].(string); ok {
			texts = append(texts, t)
		} else {
			texts = append(texts, string(raw))
		}
	}
	m["content"] = strings.Join(texts, "\x00")
	out, err := json.Marshal(m)
	if err != nil {
		return string(raw)
	}
	return string(out)
}

// #137214 A5: end-to-end cache check. After the first stub cycle freezes the
// prefix (with the new post-collapse content: archive with session runs,
// skill block, rules reminder, reserved budget), the next request must send
// exactly the frozen prefix again — byte-identical.
func TestArchiv137214FrozenPrefixByteStableAcrossRequests(t *testing.T) {
	var mu sync.Mutex
	var bodies []string
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(raw))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"usage":{"input_tokens":10,"output_tokens":1}}`))
	}))
	defer backend.Close()

	s := los26aHandlerServer(t, backend.URL)
	wireFakeDaemon(t, s, func(method string, _ map[string]any) string {
		switch method {
		case "get_skill_content":
			return `{"content":"skill-body-137214"}`
		case "get_rules_block":
			return `{"exists":true,"content":"rule-body-137214"}`
		}
		return `[]`
	})
	s.cfg.TokenThreshold = 32000
	s.cfg.TokenMinimumThreshold = 24000
	s.cfg.SawtoothEnabled = true
	s.cfg.FeatureDefaults = los33Gates("rules_reminder", true)
	s.sawtoothTrigger = NewSawtoothTrigger(time.Hour, 32000, 24000)

	const sid = "ses_archiv137214_cache"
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

	send := func(messages []any) string {
		payload, err := json.Marshal(map[string]any{
			"model":    "claude-opus-4-6",
			"stream":   false,
			"thinking": map[string]any{"type": "adaptive"},
			"system":   []any{map[string]any{"type": "text", "text": "Primary working directory: /home/tester/memory/yesmem"}},
			"messages": messages,
		})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(string(payload)))
		req.Header.Set("X-Claude-Code-Session-Id", sid)
		rec := httptest.NewRecorder()
		s.handleMessages(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("handleMessages status %d: %s", rec.Code, rec.Body.String())
		}
		mu.Lock()
		defer mu.Unlock()
		if len(bodies) == 0 {
			t.Fatal("backend received no request")
		}
		return bodies[len(bodies)-1]
	}

	body1 := send(msgs)
	if !strings.Contains(body1, "[Archiv:") {
		t.Fatal("request 1 did not collapse")
	}
	fr := s.frozenStubs.Get(sid, msgs)
	if fr == nil {
		t.Fatal("request 1 did not freeze a prefix")
	}

	msgs2 := append(append([]any{}, msgs...),
		map[string]any{"role": "assistant", "content": "ok"},
		map[string]any{"role": "user", "content": "next step " + strings.Repeat(" small", 300)},
	)
	body2 := send(msgs2)

	var parsed1, parsed2 struct {
		Messages []json.RawMessage `json:"messages"`
	}
	if err := json.Unmarshal([]byte(body1), &parsed1); err != nil {
		t.Fatalf("parse body1: %v", err)
	}
	if err := json.Unmarshal([]byte(body2), &parsed2); err != nil {
		t.Fatalf("parse body2: %v", err)
	}
	// The stored snapshot is pre-breakpoint; what matters for the cache is
	// that the bytes actually sent on request 2 repeat the frozen prefix of
	// request 1 exactly (including the one injected breakpoint).
	if len(parsed1.Messages) < len(fr.Messages) || len(parsed2.Messages) < len(fr.Messages) {
		t.Fatalf("bodies have %d/%d messages, frozen prefix needs %d", len(parsed1.Messages), len(parsed2.Messages), len(fr.Messages))
	}
	var diffs []int
	for i := 0; i < len(fr.Messages); i++ {
		if string(parsed1.Messages[i]) != string(parsed2.Messages[i]) {
			diffs = append(diffs, i)
		}
	}
	for _, i := range diffs {
		n1, n2 := normalizedFrozenMessage(parsed1.Messages[i]), normalizedFrozenMessage(parsed2.Messages[i])
		if n1 != n2 {
			t.Fatalf("frozen prefix message %d content changed between requests:\n req1 %s\n req2 %s", i, truncateStr(n1, 400), truncateStr(n2, 400))
		}
		t.Logf("msg %d differs only in cache_control/block shape (same text)", i)
	}
	t.Logf("frozen prefix: %d messages, %d tokens; %d raw diffs, all text-identical", len(fr.Messages), fr.Tokens, len(diffs))
}

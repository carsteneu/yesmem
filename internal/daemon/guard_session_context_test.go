package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/carsteneu/yesmem/internal/guard"
)

// promptRecorder is a stub endpoint that keeps the prompt of every call it answers.
type promptRecorder struct {
	mu      sync.Mutex
	prompts []string
}

func (p *promptRecorder) server(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Content any `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		var prompt strings.Builder
		for _, message := range body.Messages {
			encoded, _ := json.Marshal(message.Content)
			prompt.Write(encoded)
		}
		p.mu.Lock()
		p.prompts = append(p.prompts, prompt.String())
		p.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": `{"decision":"PASS"}`}}},
		})
	}))
}

func (p *promptRecorder) sent() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.prompts...)
}

// The nudge's context is the user's own message and nothing else: skill_nudge sends it from the request it is
// looking at, so there is no captured conversation to attribute. Dropping it would leave an empty question and
// silently disable the semantic skill suggestion — the exception is load-bearing, and this test holds it.
func TestHandleGuardCheckKeepsTheNudgeContextWithoutASessionID(t *testing.T) {
	const marker = "NUDGE-USER-MESSAGE"
	recorder := &promptRecorder{}
	server := recorder.server(t)
	defer server.Close()
	h, cwd := guardHandlerEnv(t, server.URL)
	writeGuardFile(t, filepath.Join(cwd, "RULES.md"), "## Skill Catalog\n- tdd: use before implementing\n")

	resp := h.handleGuardCheck(map[string]any{
		"tool":       "skill",
		"tool_input": map[string]any{},
		"cwd":        cwd,
		"context":    marker,
		"purpose":    "nudge",
	})
	if resp.Error != "" {
		t.Fatalf("unexpected error: %s", resp.Error)
	}

	sent := recorder.sent()
	if len(sent) != 1 {
		t.Fatalf("prompts = %d, want 1: the nudge asks a model", len(sent))
	}
	if !strings.Contains(sent[0], marker) {
		t.Fatalf("prompt = %q, want the user message the nudge matches against", sent[0])
	}
}

// The daemon has no session view of its own: the context is the plugin's addendum, and it is only worth
// anything when it can be attributed to the session the call belongs to. A context that arrives without a
// session id would judge this call against another session's turn, which is the defect the capture fix
// removed at the source (#128348) — the daemon must not put it back.
func TestHandleGuardCheckDropsAContextWithoutSessionID(t *testing.T) {
	const marker = "FOREIGN-SESSION-CONTEXT"
	// "" is the purpose the guard asks by default, and it is the same question.
	for _, purpose := range []string{"guard", "tools", ""} {
		t.Run(purpose, func(t *testing.T) {
			recorder := &promptRecorder{}
			server := recorder.server(t)
			defer server.Close()
			h, cwd := guardHandlerEnv(t, server.URL)

			call := func(params map[string]any) {
				t.Helper()
				params["tool"] = "shell"
				params["tool_input"] = map[string]any{"command": "ls"}
				params["cwd"] = cwd
				params["context"] = marker
				params["purpose"] = purpose
				if resp := h.handleGuardCheck(params); resp.Error != "" {
					t.Fatalf("unexpected error: %s", resp.Error)
				}
			}

			// Discriminating half: with a session id the context is the plugin's addendum and travels.
			call(map[string]any{"session_id": "ses_owner"})
			// Without one it cannot be attributed, so it must not reach the prompt. The answer cache is
			// cleared in between so this pair tests the context, not the cache key.
			guard.ResetState()
			call(map[string]any{})

			sent := recorder.sent()
			if len(sent) != 2 {
				t.Fatalf("prompts = %d, want 2", len(sent))
			}
			if !strings.Contains(sent[0], marker) {
				t.Fatalf("prompt 1 = %q, want the attributed context", sent[0])
			}
			if strings.Contains(sent[1], marker) {
				t.Fatalf("prompt 2 = %q, want a dropped context without a session id", sent[1])
			}
			// No change of shape: the answer is still a decision the caller can read.
			if !strings.Contains(sent[1], "PROPOSED") && !strings.Contains(sent[1], "PROPOSED CALL") {
				t.Errorf("prompt 2 = %q, want the call still described", fmt.Sprint(sent[1]))
			}
		})
	}
}

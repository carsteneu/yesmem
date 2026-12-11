package proxy

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// opencodeHandlerRun sends one opencode-shaped request through the OpenAI
// handler and returns the system text the upstream received plus the handler's
// log output.
func opencodeHandlerRun(t *testing.T, systemText string) (upstreamSystem, logs string) {
	t.Helper()

	var upstream bytes.Buffer
	upstream.Reset()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode upstream request: %v", err)
		}
		messages, _ := req["messages"].([]any)
		for _, m := range messages {
			msg, _ := m.(map[string]any)
			if msg["role"] != "system" {
				continue
			}
			content, _ := msg["content"].(string)
			upstreamSystem += content
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(OpenAIChatResponse{
			ID:     "chatcmpl-code-mode",
			Object: "chat.completion",
			Model:  "fake",
			Choices: []OpenAIChoice{{
				Index:        0,
				Message:      OpenAIMessage{Role: "assistant", Content: "ok"},
				FinishReason: "stop",
			}},
		})
	}))
	defer server.Close()

	var logBuf bytes.Buffer
	s := &Server{
		cfg: Config{
			TargetURL:          server.URL,
			OpenAITargetURL:    server.URL,
			CustomSystemPrompt: CustomSystemPromptConfig{EnabledOpenCode: true},
		},
		customSystemPrompt: []byte("TEMPLATE-MARKER"),
		httpClient:         http.DefaultClient,
		logger:             log.New(&logBuf, "", 0),
	}

	body, _ := json.Marshal(OpenAIChatRequest{
		Model: "fake",
		Messages: []OpenAIMessage{
			{Role: "system", Content: systemText},
			{Role: "user", Content: "hi"},
		},
	})
	req := httptest.NewRequest("POST", "/v1/chat/completions", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-opencode-session", "ses_codemode_probe")
	req.Header.Set("Authorization", "Bearer sk-test-123")
	rec := httptest.NewRecorder()

	s.handleOpenAICompletions(rec, req)

	if rec.Result().StatusCode != http.StatusOK {
		t.Fatalf("status = %d, body: %s", rec.Result().StatusCode, rec.Body.String())
	}
	return upstreamSystem, logBuf.String()
}

// TestOpenAIHandler_CustomSystemPromptKeepsCodeMode is the end-to-end proof for
// the defect: opencode packs agent prompt and instructions into one system
// message, the handler replaces that message with SYSTEM.md, and the Code Mode
// catalog has to reach the upstream anyway.
func TestOpenAIHandler_CustomSystemPromptKeepsCodeMode(t *testing.T) {
	upstreamSystem, logs := opencodeHandlerRun(t, opencodeSystemFixture(t))

	if !strings.Contains(upstreamSystem, "TEMPLATE-MARKER") {
		t.Errorf("upstream system prompt misses the template text")
	}
	if n := strings.Count(upstreamSystem, "## Code Mode tools (call only inside `execute`)"); n != 1 {
		t.Errorf("Code Mode catalog reaches upstream %d times, want exactly 1", n)
	}
	if n := strings.Count(upstreamSystem, "<available_skills>"); n != 1 {
		t.Errorf("skills block reaches upstream %d times, want exactly 1", n)
	}
	if strings.Contains(logs, "rendering changed") {
		t.Errorf("warning fired for a catalog that was found:\n%s", logs)
	}
}

// TestOpenAIHandler_CustomSystemPromptWarnsOnRenderingBreak pins the order of
// the warning: it has to read the original prompt, so a check that runs after
// the replacement sees the template and stays silent forever.
func TestOpenAIHandler_CustomSystemPromptWarnsOnRenderingBreak(t *testing.T) {
	broken := "# Agent\nbody\n\nCode Mode tools are listed below.\n## Code Mode Tools\n- ns (1 tools)\n"
	_, logs := opencodeHandlerRun(t, broken)

	if !strings.Contains(logs, "rendering changed, catalog dropped") {
		t.Errorf("no warning for a Code Mode mention without a section:\n%s", logs)
	}
}

func TestOpenAIHandler_CustomSystemPromptStaysQuietWithoutCodeMode(t *testing.T) {
	_, logs := opencodeHandlerRun(t, "# Agent\nbody\n")

	if strings.Contains(logs, "rendering changed") {
		t.Errorf("warning fired although the prompt never mentions Code Mode:\n%s", logs)
	}
}

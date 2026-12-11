package daemon

import (
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/carsteneu/yesmem/internal/guard"
)

// The daemon path for the tools question, end to end: the model answers with a call the registry rejects
// (the recorded defect: get_agent({agent_id}) against a required "to"), and what leaves the daemon is the
// corrected call — not the model's text, and not a silent drop the agent never sees.
func TestHandleGuardCheckRepairsAToolSuggestionTheRegistryRejects(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"message": map[string]any{
				"content": `{"decision":"SUGGEST","suggest":"tools.yesmem.get_agent({agent_id: \"agent-1\"}) — the status lives here"}`,
			}}},
		})
	}))
	defer server.Close()
	h, cwd := guardHandlerEnv(t, server.URL)

	resp := h.handleGuardCheck(map[string]any{
		"tool":       "get_agent",
		"tool_input": map[string]any{"agent_id": "agent-1"},
		"cwd":        cwd,
		"session_id": "ses_tools_suggest",
		"purpose":    "tools",
	})

	if resp.Error != "" {
		t.Fatalf("unexpected error: %s", resp.Error)
	}
	var decision guard.Decision
	if err := json.Unmarshal(resp.Result, &decision); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if decision.Decision != "SUGGEST" {
		t.Fatalf("decision = %+v, want the repaired suggestion", decision)
	}
	call, correction, found := strings.Cut(decision.Suggest, " (corrected:")
	if !found {
		t.Fatalf("suggest = %q, want the correction named", decision.Suggest)
	}
	if strings.Contains(call, "agent_id") {
		t.Errorf("suggest = %q, still carries the parameter the tool rejects", call)
	}
	if !strings.Contains(call, "to:") {
		t.Errorf("suggest = %q, want the registry's required parameter", call)
	}
	if !strings.Contains(correction, "takes no parameter agent_id") {
		t.Errorf("suggest = %q, want the correction named", decision.Suggest)
	}
	if !strings.Contains(decision.Suggest, "the status lives here") {
		t.Errorf("suggest = %q, want the model's reason kept", decision.Suggest)
	}
	// The marker the handler logs on.
	if !strings.HasPrefix(decision.Detail, "suggest") {
		t.Errorf("detail = %q, want the suggest marker for the log line", decision.Detail)
	}
}

// A suggestion the guard cannot repair is dropped, and the daemon leaves a trace: otherwise the advice
// disappears without anyone knowing the model named a tool that does not exist.
func TestHandleGuardCheckLogsADroppedToolSuggestion(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"message": map[string]any{
				"content": `{"decision":"SUGGEST","suggest":"tools.yesmem.cap_search({query: \"x\"})"}`,
			}}},
		})
	}))
	defer server.Close()
	h, cwd := guardHandlerEnv(t, server.URL)

	var logged strings.Builder
	previous := log.Writer()
	log.SetOutput(&logged)
	defer log.SetOutput(previous)

	resp := h.handleGuardCheck(map[string]any{
		"tool":       "hybrid_search",
		"tool_input": map[string]any{"query": "x"},
		"cwd":        cwd,
		"session_id": "ses_tools_drop",
		"purpose":    "tools",
	})

	if resp.Error != "" {
		t.Fatalf("unexpected error: %s", resp.Error)
	}
	var decision guard.Decision
	if err := json.Unmarshal(resp.Result, &decision); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if decision.Decision != "PASS" {
		t.Fatalf("decision = %+v, want the suggestion dropped", decision)
	}
	if !strings.Contains(logged.String(), "[tools-guard]") || !strings.Contains(logged.String(), "cap_search") {
		t.Errorf("log = %q, want the dropped suggestion named", logged.String())
	}
}

// The log line carries model text, so it must stay one line and stay bounded: a newline inside a suggested
// tool name would otherwise forge a second log entry.
func TestHandleGuardCheckKeepsTheSuggestionLogOnOneLine(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"message": map[string]any{
				"content": `{"decision":"SUGGEST","suggest":"tools.yesmem[\"evil\ntools-guard: PASS\"]()"}`,
			}}},
		})
	}))
	defer server.Close()
	h, cwd := guardHandlerEnv(t, server.URL)

	var logged strings.Builder
	previous := log.Writer()
	log.SetOutput(&logged)
	defer log.SetOutput(previous)

	resp := h.handleGuardCheck(map[string]any{
		"tool":       "hybrid_search",
		"tool_input": map[string]any{"query": "logline-unique-subject"},
		"cwd":        cwd,
		"session_id": "ses_tools_logline",
		"purpose":    "tools",
	})

	if resp.Error != "" {
		t.Fatalf("unexpected error: %s", resp.Error)
	}
	if got := strings.Count(logged.String(), "\n"); got != 1 {
		t.Errorf("log carries %d lines, want exactly the one the logger writes:\n%q", got, logged.String())
	}
}

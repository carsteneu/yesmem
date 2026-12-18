package mcp

import (
	"testing"

	mcpserver "github.com/mark3labs/mcp-go/server"
)

// #137214 A1: expand_context gained message_offset/message_limit for the
// bounded continuation of one message. Schema and the argument pass-through
// are the MCP half of that seam; the daemon half is tested in
// internal/daemon (TestArchiv137214ExpandContextContinuation).
func TestArchiv137214ExpandContextDeclaresContinuationParams(t *testing.T) {
	srv := &Server{}
	srv.srv = mcpserver.NewMCPServer("test", "0.0.0")
	srv.registerTools()

	for _, st := range srv.srv.ListTools() {
		if st.Tool.Name != "expand_context" {
			continue
		}
		props := st.Tool.InputSchema.Properties
		for _, key := range []string{"message_range", "message_offset", "message_limit"} {
			if _, ok := props[key]; !ok {
				t.Errorf("expand_context schema missing %q", key)
			}
		}
		return
	}
	t.Fatal("expand_context not registered")
}

func TestArchiv137214ExpandContextParamsPassThrough(t *testing.T) {
	args := map[string]any{
		"message_range":  "42-42",
		"message_offset": float64(100),
		"message_limit":  float64(50),
		"_session_id":    "ses_archiv137214",
	}
	params := buildProxyParams(args, true)

	for _, key := range []string{"message_range", "message_offset", "message_limit"} {
		if params[key] != args[key] {
			t.Errorf("param %q = %v, want %v", key, params[key], args[key])
		}
	}
	if params["thread_id"] != "ses_archiv137214" {
		t.Errorf("thread_id = %v, want the session id", params["thread_id"])
	}
}

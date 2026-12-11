package mcp

import "testing"

// Under opencode v2 every session shares one service process, so YESMEM_SESSION_ID
// in the MCP child's environment names the session created last — not the caller.
// The per-call id the plugin injects is the caller's own. Copying the environment
// id into thread_id turned that leak into a *named* identity that the daemon's
// env-source check could no longer reject, and the caps handlers wrote activation
// rows for the wrong session (cold review, 24.11.2026).
func TestBuildProxyParamsDoesNotNameTheEnvSessionAsThread(t *testing.T) {
	for _, k := range []string{"CLAUDE_SESSION_ID", "CLAUDE_CODE_SESSION_ID", "CODEX_THREAD_ID"} {
		t.Setenv(k, "")
	}
	t.Setenv("YESMEM_SOURCE_AGENT", "opencode")
	t.Setenv("YESMEM_SESSION_ID", "ses_last_created")
	withParentHost(t, "opencode")

	params := buildProxyParams(map[string]any{}, true)

	if got, exists := params["thread_id"]; exists {
		t.Errorf("thread_id = %v — the env session id names the last created session, not the caller, and must not become a named identity", got)
	}
	if params["_session_id_source"] != sessionIDSourceEnv {
		t.Errorf("_session_id_source = %v, want %q so the daemon can reject it", params["_session_id_source"], sessionIDSourceEnv)
	}
}

// The caller's own per-call id keeps travelling as thread_id: the caps handlers
// key their activation rows on it.
func TestBuildProxyParamsKeepsTheCallersOwnThread(t *testing.T) {
	t.Setenv("YESMEM_SOURCE_AGENT", "opencode")
	t.Setenv("YESMEM_SESSION_ID", "ses_last_created")

	params := buildProxyParams(map[string]any{
		"_session_id":   "opencode:ses_caller",
		"_source_agent": "opencode",
	}, true)

	if got := params["thread_id"]; got != "opencode:ses_caller" {
		t.Errorf("thread_id = %v, want the caller's per-call id", got)
	}
}

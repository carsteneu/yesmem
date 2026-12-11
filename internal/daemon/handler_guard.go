package daemon

import (
	"encoding/json"
	"log"
	"strings"

	"github.com/carsteneu/yesmem/internal/guard"
)

// handleGuardCheck judges one tool call for a harness that is not Claude Code. The opencode plugin dials it:
// the plugin owns the event wiring and the rendering, the daemon owns the rules, the model and the policy,
// exactly as the hook does through the same internal/guard core.
func (h *Handler) handleGuardCheck(params map[string]any) Response {
	tool := stringOr(params, "tool", "")
	if tool == "" {
		return errorResponse("guard_check: tool is required")
	}
	cwd := stringOr(params, "cwd", "")
	// An empty rules text is not a reason to skip the call: the deterministic half of the guard needs no rules,
	// and Check answers PASS with a reason when there is nothing to judge against. The tools question reads no
	// rules at all — its catalogue is a constant — and this path runs once per turn, so the file reads are
	// skipped for it.
	purpose := stringOr(params, "purpose", "")
	rules := ""
	if purpose != guard.PurposeTools {
		rules = guard.LoadRules(h.dataDir, cwd)
	}
	sessionID := stringOr(params, "session_id", "")
	context := stringOr(params, "context", "")
	// A context that carries a conversation is only meaningful for the session it came from: the plugin
	// builds it from that session's messages. Without a session id the daemon cannot tell whose turn it is,
	// and folding it in anyway judges this call against another session's conversation (#128348). Dropped
	// instead of guessed — and said out loud, because a silent drop looks exactly like a quiet guard.
	//
	// The rule is the exception, not a list of purposes: the nudge carries the user's own message, which is
	// the question itself, so it is the one purpose with nothing to attribute. Everything dropped with it —
	// the plugin's test-file note and branch note included — makes the verdict stricter, never more permissive.
	if context != "" && sessionID == "" && purpose != guard.PurposeNudge {
		log.Printf("[guard] dropped context without a session id purpose=%s chars=%d", truncatStr(logSafe(purpose), 40), len(context))
		context = ""
	}
	req := guard.Request{
		Tool:      tool,
		ToolInput: toolInputJSON(params["tool_input"]),
		CWD:       cwd,
		SessionID: sessionID,
		// One RPC, three templates: the nudge suggests a skill, the tools question suggests a tool, the
		// guard judges a call.
		Purpose: purpose,
		// The harness's own addendum (recent conversation, branch note). The daemon has no session view for an
		// opencode session, so the plugin builds it.
		Context: context,
		Rules:   rules,
		DataDir: h.dataDir,
	}
	// The tools question is answered with material only the daemon holds: the capability catalogue and the
	// calling thread's plan. The other purposes read neither.
	if req.Purpose == guard.PurposeTools {
		req = h.guardToolsRequest(req, params)
	}
	decision := guard.Check(req)
	// A dropped or rewritten suggestion is the one tools answer that changes the agent's next call, and the
	// hint only reaches the agent when it survives the check. The guard marks that case with a "suggest"
	// detail, which is what this line prints. The detail carries model text — a tool name, parameter names — so
	// it is stripped of control characters and bounded like every other line that carries foreign text.
	if req.Purpose == guard.PurposeTools && strings.HasPrefix(decision.Detail, "suggest") {
		log.Printf("[tools-guard] %s", truncatStr(logSafe(decision.Detail), 500))
	}
	return jsonResponse(decision)
}

// toolInputJSON keeps the call's arguments as JSON. A missing or unreadable value becomes an empty object:
// the guard must still see the tool rather than fail on a malformed field.
func toolInputJSON(value any) json.RawMessage {
	if value == nil {
		return json.RawMessage("{}")
	}
	encoded, err := json.Marshal(value)
	if err != nil || string(encoded) == "null" {
		return json.RawMessage("{}")
	}
	return encoded
}

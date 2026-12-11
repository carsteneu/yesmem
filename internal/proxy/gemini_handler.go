package proxy

// Handler for the Gemini Interactions API (/v1beta/interactions, /v1/interactions),
// the wire format opencode's google provider uses. Without this adapter the
// request falls through to the raw passthrough: no system prompt, no briefing,
// no context management — and the Gemini URI would be forwarded to the Anthropic
// target. The path family is translated in, run through the same parity pipeline
// as the OpenAI and Responses adapters, and translated back out.

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
)

// isGeminiInteractionsPath matches the Interactions endpoint of every API
// version. Gemini's legacy :generateContent paths do not match: they stay on the
// passthrough because the adapter models the Interactions API only.
func isGeminiInteractionsPath(r *http.Request) bool {
	if r.Method != "POST" {
		return false
	}
	return strings.HasSuffix(strings.TrimSuffix(r.URL.Path, "/"), "/interactions")
}

// isGeminiLegacyPath matches Gemini's generateContent wire, which the adapter
// does not model. handleRequest warns about it instead of letting the raw
// passthrough ship a Gemini URI to the Anthropic target in silence.
func isGeminiLegacyPath(r *http.Request) bool {
	if r.Method != "POST" {
		return false
	}
	path := r.URL.Path
	if !strings.Contains(path, "/models/") {
		return false
	}
	return strings.HasSuffix(path, ":generateContent") || strings.HasSuffix(path, ":streamGenerateContent")
}

// defaultGeminiTarget is the Generative Language API; the target every
// Interactions request goes to unless provider_targets names another upstream.
const defaultGeminiTarget = "https://generativelanguage.googleapis.com"

// resolveGeminiTarget returns the upstream for an Interactions request: an
// explicit provider_targets entry (the exact "google" key first, then a model
// prefix such as "gemini"), else the Generative Language API. Auto-discovered
// targets are deliberately not consulted — they are read from the opencode
// config, which points google at this proxy, and resolving them here would loop.
// A configured target that names this proxy's own listener is refused for the
// same reason.
func (s *Server) resolveGeminiTarget(model string) string {
	target := ""
	if url, ok := s.cfg.ProviderTargets["google"]; ok && url != "" {
		target = url
	} else if url, ok := matchProviderTarget(model, s.cfg.ProviderTargets); ok {
		target = url
	}
	if target == "" {
		return defaultGeminiTarget
	}
	target = strings.TrimRight(target, "/")
	if s.targetIsSelf(target) {
		s.warnOnce("gemini-self-target", fmt.Sprintf(
			"[routing] provider_targets sends Gemini requests back to this proxy (%s) — using %s instead",
			target, defaultGeminiTarget))
		return defaultGeminiTarget
	}
	return target
}

// targetIsSelf reports a target that resolves to this proxy's own listener, which
// would re-enter the pipeline on every hop.
func (s *Server) targetIsSelf(target string) bool {
	u, err := url.Parse(target)
	if err != nil || u.Host == "" {
		return false
	}
	listenPort := parsePort(s.cfg.ListenAddr)
	if listenPort <= 0 || parsePort(u.Host) != listenPort {
		return false
	}
	switch u.Hostname() {
	case "127.0.0.1", "localhost", "::1", "0.0.0.0":
		return true
	}
	if host, _, err := net.SplitHostPort(s.cfg.ListenAddr); err == nil && host != "" {
		return host == u.Hostname()
	}
	return false
}

func (s *Server) handleGeminiInteractions(w http.ResponseWriter, r *http.Request) {
	reqIdx := int(s.requestIdx.Add(1))

	if reqIdx%50 == 0 {
		s.pruneIdleThreadState(reqIdx)
	}

	body, err := io.ReadAll(r.Body)
	r.Body.Close()
	if err != nil {
		http.Error(w, "read body: "+err.Error(), http.StatusBadRequest)
		return
	}

	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		http.Error(w, "parse request: "+err.Error(), http.StatusBadRequest)
		return
	}

	model := extractModelFromBody(body)
	route := forwardRoute{TargetURL: s.resolveGeminiTarget(model), Model: model, SkipFork: true}
	stream, _ := raw["stream"].(bool)
	s.logger.Printf("%s %sGemini adapter: model=%s stream=%v%s",
		fmtReq(reqIdx, s.version), colorBlue, journalToken(model), stream, colorReset)

	anthReq, err := translateGeminiInteractionsToAnthropic(raw)
	if err != nil {
		// A shape the adapter cannot model (an agent call, a continuation) is
		// forwarded unchanged rather than failed: the client keeps working, just
		// without injections.
		s.logger.Printf("%s %sGemini adapter: %v — forwarding unchanged%s",
			fmtReq(reqIdx, s.version), colorOrange, err, colorReset)
		s.forwardWithRoute(w, r, body, reqIdx, nil, "", "", 0, 0, false, false, geminiParser{}, route)
		return
	}

	ocSessionID := opencodeSessionID(r.Header)
	if ocSessionID != "" {
		s.logger.Printf("%s %sopencode session=%s%s", fmtReq(reqIdx, s.version), colorGreen, journalToken(ocSessionID), colorReset)
	}
	ctx := s.prepareOpenAIRequestContext(anthReq, reqIdx, r.Header.Get("X-Claude-Code-Session-Id"), ocSessionID, r.Header.Get("User-Agent"), r.Header)
	ctx.Model = model
	s.trackOpencodeSessionIdentity(r, ocSessionID)

	allowChildMCP := r.Header.Get("x-yesmem-allow-mcp") == "1"
	headerClaudeSession := r.Header.Get("X-Claude-Code-Session-Id")
	ua := strings.ToLower(r.Header.Get("User-Agent"))
	isCodex := strings.Contains(ua, "codex") || strings.Contains(ua, "codexcli")
	// A codex client carries no session header; its mailbox is resolved from the
	// process behind the connection, exactly as on the OpenAI path.
	if isCodex && ocSessionID == "" && headerClaudeSession == "" {
		s.registerCodexIdentity(&ctx, r.RemoteAddr)
	}

	if ocSessionID == "" && headerClaudeSession == "" && !isCodex && !allowChildMCP {
		s.logger.Printf("%s non-interactive request — skipping proxy pipeline", fmtReq(reqIdx, s.version))
	} else {
		if s.cfg.CustomSystemPrompt.EnabledOpenCode && s.customSystemPrompt != nil {
			total, codeMode, skill := s.applyOpenCodeSystemPrompt(anthReq, ctx.Model)
			s.logger.Printf("%s %sCUSTOM-SYSTEM: applied (%d bytes, skillBlock=%d, codeModeBlock=%d)%s",
				fmtReq(reqIdx, s.version), colorGreen, total, skill, codeMode, colorReset)
		}
		s.runOpenAIParityPipeline(anthReq, &ctx)
	}

	outReq, err := translateAnthropicToGeminiInteractions(raw, anthReq)
	if err != nil {
		s.logger.Printf("%s %sGemini adapter: reverse translate failed: %v — forwarding unchanged%s",
			fmtReq(reqIdx, s.version), colorRed, err, colorReset)
		s.forwardWithRoute(w, r, body, reqIdx, ctx.ToolUseIDs, daemonProject(ctx.Project, ctx.ProjectDir), ctx.ThreadID, ctx.EstimatedTokens, ctx.MessageCount, ctx.Subagent, ctx.SawtoothCollapsed, geminiParser{}, route)
		return
	}

	outBody, err := json.Marshal(outReq)
	if err != nil {
		http.Error(w, "marshal: "+err.Error(), http.StatusInternalServerError)
		return
	}

	s.forwardWithRoute(w, r, outBody, reqIdx, ctx.ToolUseIDs, daemonProject(ctx.Project, ctx.ProjectDir), ctx.ThreadID, ctx.EstimatedTokens, ctx.MessageCount, ctx.Subagent, ctx.SawtoothCollapsed, geminiParser{}, route)
}

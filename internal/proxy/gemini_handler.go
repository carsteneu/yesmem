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
// version, including a custom method appended to the resource
// (:createPerUserQuota, which opencode's google-ai-plan OAuth provider
// rewrites the request URI to). The path is anchored to
// /v<version>/interactions so a lookalike resource deeper in the tree
// (/v1beta/foo/interactions) is not claimed. Gemini's legacy
// :generateContent paths do not match: they stay on the passthrough
// because the adapter models the Interactions API only.
func isGeminiInteractionsPath(r *http.Request) bool {
	if r.Method != "POST" {
		return false
	}
	path := strings.TrimSuffix(r.URL.Path, "/")
	base, method, hasMethod := strings.Cut(path, ":")
	if hasMethod && !isInteractionsMethod(method) {
		return false
	}
	seg := strings.Split(base, "/")
	return len(seg) == 3 && seg[0] == "" && isVersionSegment(seg[1]) && seg[2] == "interactions"
}

// isInteractionsMethod reports whether s is a legal custom-method token:
// a letter or underscore followed by letters, digits or underscores.
func isInteractionsMethod(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c == '_':
		case i > 0 && c >= '0' && c <= '9':
		default:
			return false
		}
	}
	return true
}

// isVersionSegment reports whether s is an API version segment (v1, v1beta,
// v4, ...): a "v" followed by a digit.
func isVersionSegment(s string) bool {
	return len(s) >= 2 && s[0] == 'v' && s[1] >= '0' && s[1] <= '9'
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
// explicit provider_targets entry chosen by the caller's credential scheme
// (an Authorization Bearer header is the google-ai-plan OAuth wire,
// x-goog-api-key is the google wire; the other exact key is the fallback,
// then a model prefix such as "gemini"), else the Generative Language API.
// The scheme decides because the same model names exist under both
// providers — a model match cannot tell an OAuth caller from an API-key
// caller. Auto-discovered targets are deliberately not consulted — they are
// read from the opencode config, which points google at this proxy, and
// resolving them here would loop. A configured target that names this
// proxy's own listener is refused for the same reason.
func (s *Server) resolveGeminiTarget(model string, r *http.Request) string {
	keys := []string{"google", "google-ai-plan"}
	if isBearerScheme(r) {
		keys[0], keys[1] = keys[1], keys[0]
	}
	target := ""
	for _, key := range keys {
		if url, ok := s.cfg.ProviderTargets[key]; ok && url != "" {
			target = url
			break
		}
	}
	if target == "" {
		if url, ok := matchProviderTarget(model, s.cfg.ProviderTargets); ok {
			target = url
		}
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
	return normalizeGeminiTargetPath(target, r)
}

// isBearerScheme reports whether the request carries an Authorization
// header whose scheme token is "bearer" (case-insensitive per RFC 9110,
// separated from the credentials by any whitespace). It only decides the
// target key; the header itself is forwarded verbatim.
func isBearerScheme(r *http.Request) bool {
	if r == nil {
		return false
	}
	fields := strings.Fields(r.Header.Get("Authorization"))
	return len(fields) >= 2 && strings.EqualFold(fields[0], "bearer")
}

// normalizeGeminiTargetPath appends the request's API version segment to a
// target mounted under a non-version path prefix (https://gw/api becomes
// https://gw/api/v1beta for a /v1beta request). forwardWithRoute strips the
// version from the request URI whenever the target carries a path; for a
// version-trailing target that is exactly right, but for a bare prefix it
// would drop the version the gateway expects. Host-only targets and
// version-trailing targets pass through unchanged.
func normalizeGeminiTargetPath(target string, r *http.Request) string {
	if r == nil {
		return target
	}
	u, err := url.Parse(target)
	if err != nil || u.Path == "" {
		return target
	}
	seg := strings.Split(strings.TrimSuffix(u.Path, "/"), "/")
	if isVersionSegment(seg[len(seg)-1]) {
		return target
	}
	reqSeg := strings.Split(r.URL.Path, "/")
	if len(reqSeg) < 2 || !isVersionSegment(reqSeg[1]) {
		return target
	}
	u.Path += "/" + reqSeg[1]
	return u.String()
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
	route := forwardRoute{TargetURL: s.resolveGeminiTarget(model, r), Model: model, SkipFork: true}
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

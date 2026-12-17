package proxy

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

// isResponsesPath returns true if the request targets the OpenAI Responses API endpoint.
func isResponsesPath(r *http.Request) bool {
	return r.Method == "POST" && strings.HasPrefix(r.URL.Path, "/v1/responses")
}

// handleResponses handles OpenAI Responses API /v1/responses requests.
// Flow: parse Responses → translate to Anthropic internal → run compression pipeline →
// translate back to Responses → forward to OpenAI upstream → passthrough response.
func (s *Server) handleResponses(w http.ResponseWriter, r *http.Request) {
	reqIdx := int(s.requestIdx.Add(1))

	// Process-wide housekeeping, not per-session work: this handler returns
	// before the Anthropic handler's prune block, so it has to run it itself.
	if reqIdx%50 == 0 {
		s.pruneIdleThreadState(reqIdx)
	}

	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "read body: "+err.Error(), http.StatusBadRequest)
		return
	}

	var reqMap map[string]any
	if err := json.Unmarshal(body, &reqMap); err != nil {
		http.Error(w, "parse request: "+err.Error(), http.StatusBadRequest)
		return
	}

	model, _ := reqMap["model"].(string)
	wantsStream, _ := reqMap["stream"].(bool)

	inputCount := 0
	switch input := reqMap["input"].(type) {
	case string:
		inputCount = 1
	case []any:
		inputCount = len(input)
	}

	s.logger.Printf("[req %d] %sResponses adapter: model=%s stream=%v input=%d%s",
		reqIdx, colorBlue, journalToken(model), wantsStream, inputCount, colorReset)

	anthReq, err := translateResponsesToAnthropic(reqMap)
	if err != nil {
		http.Error(w, "translate request: "+err.Error(), http.StatusBadRequest)
		return
	}

	ocSessionID := opencodeSessionID(r.Header)
	if ocSessionID != "" {
		s.logger.Printf("[req %d] %sopencode session=%s%s", reqIdx, colorGreen, journalToken(ocSessionID), colorReset)
	}
	ctx := s.prepareOpenAIRequestContext(anthReq, reqIdx, r.Header.Get("X-Claude-Code-Session-Id"), ocSessionID, r.Header.Get("User-Agent"), r.Header)
	ctx.Model = model

	// Persist active opencode session so whoami can resolve it.
	// OpenCode has no hooks — the proxy is the only source of session identity.
	if ocSessionID != "" {
		s.queryDaemon("set_proxy_state", map[string]any{
			"key":   "active_session_opencode",
			"value": "opencode:" + ocSessionID,
		})
		// Deterministische Instanz-Identität: Peer-Socket → PID → register_pid.
		if pid := peerSessionPID(s.cfg.ListenAddr, r.RemoteAddr); pid > 0 {
			s.queryDaemon("register_pid", map[string]any{
				"session_id":   "opencode:" + ocSessionID,
				"pid":          float64(pid),
				"source_agent": "opencode",
			})
		}
	}

	// Non-interactive requests (CLI tools, extraction pipeline) have no session headers.
	// Skip the entire proxy pipeline — no MCP calls, no associative context, no system blocks.
	headerClaudeSession := r.Header.Get("X-Claude-Code-Session-Id")
	ua := strings.ToLower(r.Header.Get("User-Agent"))
	isCodex := strings.Contains(ua, "codex") || strings.Contains(ua, "codexcli")
	// A codex request carries no session header, so its mailbox is resolved from
	// the process behind the connection. The lookup walks /proc; it runs for that
	// one client only, never for the harnesses that bring their own id.
	if isCodex && ocSessionID == "" && headerClaudeSession == "" {
		s.registerCodexIdentity(&ctx, r.RemoteAddr)
	}
	if ocSessionID == "" && headerClaudeSession == "" && !isCodex {
		s.logger.Printf("[req %d] non-interactive request — skipping proxy pipeline", reqIdx)
	} else if ocSessionID != "" {
		// OpenCode on this wire (GPT-6 and friends) carries its system prompt as
		// a leading developer message, hoisted into system[] by the translator.
		// Replace it with the custom template the same way the chat-completions
		// path does, preserving the Code Mode catalog and the skills block.
		if s.cfg.CustomSystemPrompt.EnabledOpenCode && s.customSystemPrompt != nil {
			codeModeBroken := codeModeSectionLooksBroken(anthReq)
			total, codeMode, skill := s.applyOpenCodeSystemPrompt(anthReq, ctx.Model)
			s.logger.Printf("[req %d] %sCUSTOM-SYSTEM: applied (%d bytes, skillBlock=%d, codeModeBlock=%d)%s",
				reqIdx, colorGreen, total, skill, codeMode, colorReset)
			if skill == 0 {
				s.logger.Printf("[req %d] %sCUSTOM-SYSTEM: no <available_skills> found in original prompt%s",
					reqIdx, colorOrange, colorReset)
			}
			if codeModeBroken {
				s.logger.Printf("[req %d] %sCUSTOM-SYSTEM: Code Mode is mentioned but no section was found — rendering changed, catalog dropped%s",
					reqIdx, colorOrange, colorReset)
			}
		}
		s.runOpenAIParityPipeline(anthReq, &ctx)
	} else {
		// Replace default system prompt with custom template (if enabled and loaded)
		if s.cfg.CustomSystemPrompt.EnabledCodex && s.customSystemPrompt != nil {
			skillBlock := extractSkillBlock(anthReq)
			workDir := extractWorkingDirectory(anthReq)
			tplCtx := buildSystemContext(buildSystemContextOpts{
				WorkingDir:       workDir,
				ModelID:          ctx.Model,
				ModelDisplayName: modelDisplayName(ctx.Model),
				HostAgentName:    "Codex",
			})
			tpl := s.resolveSystemTemplateForDir(workDir, ctx.Model)
			if tpl == nil {
				tpl = s.customSystemPrompt
			}
			filled := fillSystemTemplate(tpl, tplCtx)
			filled = append(filled, []byte(skillBlock)...)
			replaceFirstSystemBlock(anthReq, string(filled))
			s.logger.Printf("[req %d] %sCUSTOM-SYSTEM: applied (%d bytes, skillBlock=%d)%s",
				reqIdx, colorGreen, len(filled), len(skillBlock), colorReset)
		}
		s.runOpenAIParityPipeline(anthReq, &ctx)
	}

	outReq, err := translateAnthropicToResponses(anthReq)
	if err != nil {
		http.Error(w, "translate request: "+err.Error(), http.StatusInternalServerError)
		return
	}
	outReq["stream"] = wantsStream
	copyResponsesPassthroughFields(outReq, reqMap)

	outBody, err := json.Marshal(outReq)
	if err != nil {
		http.Error(w, "marshal: "+err.Error(), http.StatusInternalServerError)
		return
	}
	s.forwardOpenAIWithTracking(w, r, outBody, reqIdx, ctx.ToolUseIDs, daemonProject(ctx.Project, ctx.ProjectDir), ctx.ThreadID, ctx.EstimatedTokens, ctx.MessageCount, ctx.Subagent, ctx.SawtoothCollapsed, responsesParser{})
}

func copyResponsesPassthroughFields(dst, src map[string]any) {
	skip := map[string]bool{
		"model":             true,
		"input":             true,
		"instructions":      true,
		"tools":             true,
		"stream":            true,
		"max_output_tokens": true,
		"temperature":       true,
		"top_p":             true,
		"metadata":          true,
	}
	for key, value := range src {
		if skip[key] {
			continue
		}
		if _, exists := dst[key]; exists {
			continue
		}
		dst[key] = value
	}
}

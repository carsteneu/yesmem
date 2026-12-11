package proxy

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// oneLineForJournal renders text this proxy did not write for the journal: the
// log is read line by line and re-read in terminals and editors, so a newline
// would forge a second entry and a control character would corrupt every reader.
func oneLineForJournal(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || r == 0x2028 || r == 0x2029 {
			return ' '
		}
		return r
	}, s)
}

// journalToken renders a client-supplied identifier for the journal. An id is a
// token: a bracket or a space would end the "[req N tid=...] " prefix early,
// which lets the id plant a status header of its own, so everything outside the
// id alphabet is dropped rather than replaced. The cap keeps one request from
// writing an identifier-sized block into every line of its journal entry.
//
// "/" stays: provider-qualified model ids are the main content of the model slot
// and the operator needs the prefix to act on the routing warning. It is not part
// of the discriminator either, because the cap's counters key on "upstream 429:"
// and friends, and the space in front of the code is what a token cannot keep.
func journalToken(s string) string {
	const maxJournalTokenBytes = 64
	if len(s) > maxJournalTokenBytes {
		s = s[:maxJournalTokenBytes]
	}
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			return r
		case r == '_' || r == '-' || r == '.' || r == ':' || r == '/':
			return r
		}
		return -1
	}, s)
}

// upstreamBodyForLog renders an upstream error body for the journal. The text is
// capped like every other body in these lines; the cap's counters read the
// status header only, so a body that quotes counter vocabulary cannot move them.
func upstreamBodyForLog(body []byte) string {
	if len(body) == 0 {
		return "(empty body)"
	}
	return oneLineForJournal(truncateBytes(body, 500))
}

// forwardWithAnnotation forwards the request and extracts annotations from the SSE response.
func (s *Server) forwardWithAnnotation(w http.ResponseWriter, origReq *http.Request, body []byte, reqIdx int, toolUseIDs []string, proj string, projDir string, threadID string, msgCount int, isSubagent bool, estimatedTokens ...int) {
	// Debug: dump forwarded request body for inspection (enable with YESMEM_PROXY_DEBUG=1)
	if p := writeDebugDump(s.cfg.DataDir, threadID, dumpKindBody, reqIdx, body); p != "" {
		s.logger.Printf("[req %d] body-dump %dk to %s", reqIdx, len(body)/1024, p)
	}

	target := s.resolveAnthropicTarget(extractModelFromBody(body))
	targetURL := target + origReq.URL.RequestURI()

	// Strip provider prefix before forwarding (opencode sends "providerID/modelID"
	// but Anthropic API expects bare model names). No-op when body has no prefix.
	body = stripProviderPrefixFromBody(body)

	proxyReq, err := http.NewRequestWithContext(origReq.Context(), origReq.Method, targetURL, bytes.NewReader(body))
	if err != nil {
		s.logger.Printf("create request error: %v", err)
		http.Error(w, "failed to create proxy request", http.StatusBadGateway)
		return
	}

	for key, vals := range origReq.Header {
		for _, v := range vals {
			proxyReq.Header.Add(key, v)
		}
	}
	proxyReq.Header.Set("Content-Length", strconv.Itoa(len(body)))
	proxyReq.Header.Del("Connection")
	proxyReq.Header.Del("Accept-Encoding") // Force uncompressed for SSE parsing

	resp, err := s.httpClient.Do(proxyReq)
	if err != nil {
		s.logger.Printf("upstream error: %v", err)
		http.Error(w, "upstream error: "+err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	// Decompress gzip response if needed (API may compress regardless of Accept-Encoding)
	responseBody := resp.Body
	if strings.EqualFold(resp.Header.Get("Content-Encoding"), "gzip") {
		gzReader, gzErr := gzip.NewReader(resp.Body)
		if gzErr == nil {
			responseBody = gzReader
			defer gzReader.Close()
			resp.Header.Del("Content-Encoding")
			resp.Header.Del("Content-Length")
		}
	}

	// Parse rate-limit headers before forwarding to client
	rlInfo := ParseRateLimitHeaders(resp.Header)
	var rlJSON string
	if rlInfo != nil {
		if b, err := json.Marshal(rlInfo); err == nil {
			rlJSON = string(b)
		}
	}

	for key, vals := range resp.Header {
		for _, v := range vals {
			w.Header().Add(key, v)
		}
	}
	w.WriteHeader(resp.StatusCode)

	// Check if this is an SSE stream
	ct := resp.Header.Get("Content-Type")
	isSSE := strings.Contains(ct, "text/event-stream")
	if !isSSE {
		// Non-SSE response — track stream start/stop
		isSub, parentThread := s.subagentStreamInfo(origReq, body)
		if threadID != "" {
			go s.trackStreamState(threadID, true, 0, isSub, projDir, parentThread)
		}

		// Read body to extract usage, then write to client
		bodyBytes, readErr := io.ReadAll(responseBody)
		if readErr != nil {
			// A body that breaks off is a failed call like any other, and the
			// wording is the marker proxy_health reads: "upstream error:" counts
			// it as a provider failure, while a bare "read error:" with an i/o
			// timeout lands in the daemon-timeout bucket (YM-380). Same line as
			// the OpenAI path, which was fixed the same way in los 32f.
			s.logger.Printf("%s[req %d] upstream error: read from upstream: %v%s", colorRed, reqIdx, readErr, colorReset)
			if threadID != "" {
				go s.trackStreamState(threadID, false, 0, isSub, projDir, parentThread)
			}
			return
		}
		w.Write(bodyBytes)

		if resp.StatusCode != 200 {
			s.logger.Printf("%s[req %d tid=%s] upstream %d: %s%s", colorRed, reqIdx, journalToken(threadID), resp.StatusCode, upstreamBodyForLog(bodyBytes), colorReset)
		}

		if threadID != "" {
			go s.trackStreamState(threadID, false, int64(len(bodyBytes)), isSub, projDir, parentThread)
		}

		// Parse usage from JSON response
		var jsonResp struct {
			Usage struct {
				InputTokens              int `json:"input_tokens"`
				OutputTokens             int `json:"output_tokens"`
				CacheReadInputTokens     int `json:"cache_read_input_tokens"`
				CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
				CacheCreation            struct {
					Ephemeral1hInputTokens int `json:"ephemeral_1h_input_tokens"`
				} `json:"cache_creation"`
			} `json:"usage"`
		}
		// A pure cache hit reports input_tokens=0 and the cached prefix in
		// cache_read_input_tokens, so the gate has to look at the total. The
		// streaming path feeds that same total into every consumer below.
		if err := json.Unmarshal(bodyBytes, &jsonResp); err == nil &&
			jsonResp.Usage.InputTokens+jsonResp.Usage.CacheReadInputTokens+jsonResp.Usage.CacheCreationInputTokens > 0 {
			// Sawtooth: track actual tokens for trigger decisions (non-streaming path).
			// Total, not InputTokens: input_tokens excludes the cached prefix, and the
			// streaming path feeds TotalInputTokens into the same calibration sample.
			totalInputTokens := jsonResp.Usage.InputTokens + jsonResp.Usage.CacheReadInputTokens + jsonResp.Usage.CacheCreationInputTokens
			if s.cfg.SawtoothEnabled && threadID != "" && s.sawtoothTrigger != nil {
				sent := sentMessageCount(body, msgCount)
				s.sawtoothTrigger.UpdateAfterResponse(threadID, totalInputTokens, sent, sent != msgCount)
			}
			// Report token usage to daemon for agent budget tracking
			if threadID != "" {
				go s.queryDaemon("_track_usage", map[string]any{
					"thread_id":          threadID,
					"project":            projDir,
					"input_tokens":       totalInputTokens,
					"output_tokens":      jsonResp.Usage.OutputTokens,
					"cache_read_tokens":  jsonResp.Usage.CacheReadInputTokens,
					"cache_write_tokens": jsonResp.Usage.CacheCreationInputTokens,
				})
			}
			// Persist rate-limit snapshot (independent of threadID)
			if rlJSON != "" {
				go s.queryDaemon("_persist_rate_limits", map[string]any{"rate_limits": rlJSON})
			}
			// Update cache status writer
			s.cacheStatusWriter.Update(time.Now(),
				totalInputTokens, jsonResp.Usage.CacheReadInputTokens, jsonResp.Usage.CacheCreationInputTokens, threadID)
			var fwdModel struct {
				Model string `json:"model"`
			}
			json.Unmarshal(body, &fwdModel)
			s.cacheStatusWriter.UpdateThresholdForThread(threadID, s.effectiveTokenThreshold(threadID, fwdModel.Model))
			// Feed TTL detector and reset keepalive (non-streaming path)
			if s.cacheTTLDetector != nil {
				s.recordCacheResponse(threadID, jsonResp.Usage.CacheReadInputTokens, jsonResp.Usage.CacheCreationInputTokens, jsonResp.Usage.CacheCreation.Ephemeral1hInputTokens)
			}
			if s.cacheKeepalive != nil {
				apiKey := origReq.Header.Get("x-api-key")
				if apiKey == "" {
					apiKey = origReq.Header.Get("Authorization")
				}
				s.cacheKeepalive.Reset(threadID, body, apiKey, origReq.Header.Get("anthropic-beta"))
			}
			// Store response timestamp (non-streaming path)
			if threadID != "" {
				s.responseTsMu.Lock()
				s.responseTimes[threadID] = time.Now()
				s.responseTsMu.Unlock()
			}
		}
		return
	}

	// SSE streaming with annotation extraction
	flusher, canFlush := w.(http.Flusher)
	reader := bufio.NewReaderSize(responseBody, 8192)

	var firstTextCollected bool
	var textAccum strings.Builder
	const maxAnnotationLen = 120

	// Deflation is a Claude Code only convenience: other Anthropic-path clients
	// render the reported number and must see the real usage.
	deflateClient := shouldDeflateUsage(origReq.Header, s.cfg.UsageDeflationFactor)

	// Task #3: Usage tracking from SSE stream
	usage := &UsageTracker{}

	// Accumulate full response text for async reflection call
	var fullResponseText strings.Builder

	// Stream tracking: notify daemon on first event and track total client bytes
	var streamStarted bool
	var totalClientBytes int64
	isSub, parentThread := s.subagentStreamInfo(origReq, body)

	for {
		line, readErr := reader.ReadBytes('\n')
		if len(line) > 0 {
			trimmedLine := bytes.TrimSpace(line)

			if bytes.HasPrefix(trimmedLine, []byte("data: ")) {
				// Stream tracking: notify daemon on first SSE event
				if !streamStarted && threadID != "" {
					streamStarted = true
					go s.trackStreamState(threadID, true, 0, isSub, projDir, parentThread)
				}
				data := bytes.TrimPrefix(trimmedLine, []byte("data: "))
				data = bytes.TrimSpace(data)

				if !firstTextCollected {
					s.parseSSEForAnnotation(data, &textAccum, &firstTextCollected, maxAnnotationLen)
				}

				// Accumulate response text for reflection call
				if bytes.Contains(data, []byte(`"text_delta"`)) {
					var delta struct {
						Delta struct {
							Text string `json:"text"`
						} `json:"delta"`
					}
					if json.Unmarshal(data, &delta) == nil && delta.Delta.Text != "" {
						fullResponseText.WriteString(delta.Delta.Text)
					}
				}

				// Task #3: Extract real token counts + Task #8: message_stop detection
				usage.ParseSSEEvent(data)

				// Deflate input_tokens in message_start so CC sees lower context usage.
				// This prevents the "Context low" warning since our proxy manages context.
				// Real values are already captured in usage tracker above.
				if deflateClient && bytes.Contains(data, []byte(`"message_start"`)) {
					if deflated := deflateUsage(data, s.cfg.UsageDeflationFactor); deflated != nil {
						deflatedLine := append([]byte("data: "), deflated...)
						deflatedLine = append(deflatedLine, '\n')
						if _, writeErr := w.Write(deflatedLine); writeErr != nil {
							s.logger.Printf("[req %d] write error: %v", reqIdx, writeErr)
							if threadID != "" {
								go s.trackStreamState(threadID, false, totalClientBytes, isSub, projDir, parentThread)
							}
							return
						}
						totalClientBytes += int64(len(deflatedLine))
						if canFlush {
							flusher.Flush()
						}
						// Skip normal write for this line
						goto skipWrite
					}
				}
			}

			if _, writeErr := w.Write(line); writeErr != nil {
				s.logger.Printf("[req %d] write error: %v", reqIdx, writeErr)
				if threadID != "" {
					go s.trackStreamState(threadID, false, totalClientBytes, isSub, projDir, parentThread)
				}
				return
			}
			totalClientBytes += int64(len(line))
			if canFlush {
				flusher.Flush()
			}
		skipWrite:
		}
		if readErr != nil {
			break
		}
	}

	// Notify daemon that stream ended
	if threadID != "" {
		go s.trackStreamState(threadID, false, totalClientBytes, isSub, projDir, parentThread)
	}

	// Task #3: Log real usage
	if usage.TotalInputTokens() > 0 || usage.OutputTokens > 0 {
		est := 0
		if len(estimatedTokens) > 0 {
			est = estimatedTokens[0]
		}
		s.logger.Printf("%s %s", fmtReq(reqIdx, s.version), usage.LogLine(reqIdx, 0, est, threadID))

		// Sawtooth: track actual tokens for trigger decisions
		if s.cfg.SawtoothEnabled && threadID != "" {
			// The pair must describe what went upstream: when the payload carries
			// fewer messages than the client sent, the prefix was substituted by
			// stubs and the measured total counts those stubs, not the history they
			// stand for. Recording the client's count next to it makes the next
			// estimate too small by the whole archived part.
			sent := sentMessageCount(body, msgCount)
			s.sawtoothTrigger.UpdateAfterResponse(threadID, usage.TotalInputTokens(), sent, sent != msgCount)
		}

		// Report token usage to daemon for agent budget tracking
		if threadID != "" {
			go s.queryDaemon("_track_usage", map[string]any{
				"thread_id":          threadID,
				"project":            projDir,
				"input_tokens":       usage.TotalInputTokens(),
				"output_tokens":      usage.OutputTokens,
				"cache_read_tokens":  usage.CacheReadInputTokens,
				"cache_write_tokens": usage.CacheCreationInputTokens,
			})
		}
		// Persist rate-limit snapshot (independent of threadID)
		if rlJSON != "" {
			go s.queryDaemon("_persist_rate_limits", map[string]any{"rate_limits": rlJSON})
		}

		// Update cache status writer (background goroutine writes to disk every second)
		s.cacheStatusWriter.Update(time.Now(),
			usage.TotalInputTokens(), usage.CacheReadInputTokens, usage.CacheCreationInputTokens, threadID)
		var fwdModel struct {
			Model string `json:"model"`
		}
		json.Unmarshal(body, &fwdModel)
		s.cacheStatusWriter.UpdateThresholdForThread(threadID, s.effectiveTokenThreshold(threadID, fwdModel.Model))

		// Feed TTL detector and reset keepalive timer
		if s.cacheTTLDetector != nil {
			s.recordCacheResponse(threadID, usage.CacheReadInputTokens, usage.CacheCreationInputTokens, usage.Ephemeral1hInputTokens)
		}
		if s.cacheKeepalive != nil {
			apiKey := origReq.Header.Get("x-api-key")
			if apiKey == "" {
				apiKey = origReq.Header.Get("Authorization")
			}
			s.cacheKeepalive.Reset(threadID, body, apiKey, origReq.Header.Get("anthropic-beta"))
		}

		// Store response timestamp for next-request annotation
		if threadID != "" {
			s.responseTsMu.Lock()
			s.responseTimes[threadID] = time.Now()
			s.responseTsMu.Unlock()
		}

		// Persist proxy usage tokens (fire-and-forget)
		go func(u *UsageTracker) {
			s.queryDaemon("track_proxy_usage", map[string]any{
				"input_tokens":          u.InputTokens,
				"output_tokens":         u.OutputTokens,
				"cache_read_tokens":     u.CacheReadInputTokens,
				"cache_creation_tokens": u.CacheCreationInputTokens,
			})
		}(usage)

		// Fire forked agents (async, fire-and-forget). A subagent shares the
		// parent's thread ID, so its response must not spend the parent's budget.
		if usage.Complete && usage.CacheReadInputTokens > 0 && !s.forkState.IsDisabled(threadID) && isRealUserSession(threadID) {
			totalTokens := usage.TotalInputTokens()
			hasCache := usage.CacheReadInputTokens > 0
			if s.forkState.ShouldFork(threadID, totalTokens, hasCache, isSubagent) {
				// Snapshot injected IDs for fork context
				s.lastInjectedIDsMu.Lock()
				injectedCopy := make(map[int64]string)
				for k, v := range s.lastInjectedIDs[threadID] {
					injectedCopy[k] = v
				}
				s.lastInjectedIDsMu.Unlock()

				go s.fireForkedAgents(ForkContext{
					OriginalBody:      body,
					SourceFormat:      "anthropic",
					AssistantResponse: fullResponseText.String(),
					ThreadID:          threadID,
					Project:           proj,
					ReqIdx:            reqIdx,
					TokensUsed:        totalTokens,
					CacheReadTokens:   usage.CacheReadInputTokens,
					MessageCount:      msgCount,
					InjectedIDs:       injectedCopy,
					LastExtractedIdx:  reqIdx - 2, // previous turn
					SessionID:         threadID,
					AuthHeader:        origReq.Header,
					SourceTarget:      target,
				}, s.forkConfigs)
			}
		}
	}

	// Task #8: Only commit annotation when message completed successfully
	if usage.Complete && textAccum.Len() > 0 && len(toolUseIDs) > 0 {
		annotation := strings.TrimSpace(textAccum.String())
		if len([]rune(annotation)) > maxAnnotationLen {
			annotation = string([]rune(annotation)[:maxAnnotationLen])
		}
		s.mu.Lock()
		// Evict old entries if map is too large
		if len(s.annotations) > maxAnnotations {
			s.evictOldAnnotations()
		}
		for _, id := range toolUseIDs {
			if _, exists := s.annotations[id]; !exists {
				s.annotations[id] = annotation
			}
		}
		s.mu.Unlock()
	}
}

// forwardRaw forwards a request to the upstream API without any annotation extraction.
func (s *Server) forwardRaw(w http.ResponseWriter, origReq *http.Request, body []byte, reqIdx int) {
	targetURL := s.resolveAnthropicTarget(extractModelFromBody(body)) + origReq.URL.RequestURI()

	// Strip provider prefix before forwarding (opencode sends "providerID/modelID"
	// but Anthropic API expects bare model names). No-op when body has no prefix.
	body = stripProviderPrefixFromBody(body)

	proxyReq, err := http.NewRequestWithContext(origReq.Context(), origReq.Method, targetURL, bytes.NewReader(body))
	if err != nil {
		s.logger.Printf("create request error: %v", err)
		http.Error(w, "failed to create proxy request", http.StatusBadGateway)
		return
	}

	for key, vals := range origReq.Header {
		for _, v := range vals {
			proxyReq.Header.Add(key, v)
		}
	}
	proxyReq.Header.Set("Content-Length", strconv.Itoa(len(body)))
	proxyReq.Header.Del("Connection")
	proxyReq.Header.Del("Accept-Encoding") // Force uncompressed for SSE parsing

	resp, err := s.httpClient.Do(proxyReq)
	if err != nil {
		s.logger.Printf("upstream error: %v", err)
		http.Error(w, "upstream error: "+err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	for key, vals := range resp.Header {
		for _, v := range vals {
			w.Header().Add(key, v)
		}
	}
	w.WriteHeader(resp.StatusCode)

	flusher, canFlush := w.(http.Flusher)
	buf := make([]byte, 4096)
	// This path streams the answer through, so a non-200 body cannot be read
	// after the fact. The first bytes are captured while they pass: without a
	// status line a bypassed or unparsable request left no trace of a failed
	// upstream answer in the journal (YM-380). The body is only reported when the
	// read completed, because a broken body already has its own error line and
	// proxy_health would count both as a separate failure.
	var bodyPrefix []byte
	var readFailed bool
	if resp.StatusCode != 200 {
		bodyPrefix = make([]byte, 0, 500)
	}
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			if len(bodyPrefix) < cap(bodyPrefix) {
				room := cap(bodyPrefix) - len(bodyPrefix)
				if n < room {
					room = n
				}
				bodyPrefix = append(bodyPrefix, buf[:room]...)
			}
			if _, writeErr := w.Write(buf[:n]); writeErr != nil {
				s.logger.Printf("write error: %v", writeErr)
				return
			}
			if canFlush {
				flusher.Flush()
			}
		}
		if readErr != nil {
			// io.EOF is the ordinary end of the body. A cancelled request is the
			// caller leaving, not the provider failing, so it stays out of the
			// journal for the same reason as on the OpenAI path (los 32f).
			// The status rides in this line instead of a second one: "upstream
			// error:" and "upstream 5xx:" are two API errors for the health cap,
			// and the status must not get lost with the suppressed status line.
			if readErr != io.EOF && !errors.Is(readErr, context.Canceled) {
				readFailed = true
				s.logger.Printf("%s[req %d] upstream error: read from upstream (HTTP %d): %v%s", colorRed, reqIdx, resp.StatusCode, readErr, colorReset)
			}
			break
		}
	}

	// The "] upstream NNN: " shape is what the health cap truncates the line at
	// before it reads its structural counters, so an upstream body cannot move
	// them (YM-380).
	if resp.StatusCode != 200 && !readFailed {
		s.logger.Printf("%s[req %d] upstream %d: %s%s", colorRed, reqIdx, resp.StatusCode, upstreamBodyForLog(bodyPrefix), colorReset)
	}
}

// passthrough has no request counter, so the journal names it with index 0.
func (s *Server) passthrough(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	r.Body.Close()
	if err != nil {
		http.Error(w, "failed to read request body", http.StatusBadGateway)
		return
	}
	s.forwardRaw(w, r, body, 0)
}

// parseSSEForAnnotation extracts text from SSE content_block_delta events.
func (s *Server) parseSSEForAnnotation(data []byte, accum *strings.Builder, done *bool, maxLen int) {
	if *done || len(data) == 0 || data[0] != '{' {
		return
	}

	var event struct {
		Type  string `json:"type"`
		Delta struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"delta"`
	}

	if err := json.Unmarshal(data, &event); err != nil {
		return
	}

	if event.Type == "content_block_delta" && event.Delta.Type == "text_delta" {
		accum.WriteString(event.Delta.Text)
		if accum.Len() >= maxLen {
			*done = true
		}
	}

	if event.Type == "content_block_stop" && accum.Len() > 0 {
		*done = true
	}
}

// evictOldAnnotations removes half the entries when the map exceeds maxAnnotations.
// Must be called with s.mu held.
func (s *Server) evictOldAnnotations() {
	target := maxAnnotations / 2
	count := 0
	for id := range s.annotations {
		if count >= target {
			break
		}
		delete(s.annotations, id)
		count++
	}
	s.logger.Printf("evicted %d annotations (was %d, now %d)", count, maxAnnotations, len(s.annotations))
}

// trackStreamState notifies the daemon about SSE stream state changes.
// Must be called via goroutine (fire-and-forget) so it never blocks the SSE forward loop.
func (s *Server) trackStreamState(threadID string, active bool, bytesSoFar int64, isSubagent bool, projectDir string, parentThread string) {
	if s.cfg.DataDir == "" {
		return
	}
	s.queryDaemon("track_stream_state", map[string]any{
		"thread_id":     threadID,
		"stream_active": active,
		"bytes_so_far":  bytesSoFar,
		"is_subagent":   isSubagent,
		"project":       projectDir,
		"parent_thread": parentThread,
	})
}

// parentHeaderNames lists the subagent parent-session headers in precedence
// order. x-opencode-parent-session-id is primary: since the 1.18.34 fork merge
// (builds >= 1.18.34-patched.173, Learning #96632) the fork sends that header
// (upstream #52370) and no longer sends X-Opencode-Agent-Type /
// X-Opencode-Parent-Session. The remaining names are backward compat for older
// fork builds only.
var parentHeaderNames = []string{"X-Opencode-Parent-Session-Id", "X-Parent-Session-Id", "X-Opencode-Parent-Session"}

// subagentStreamInfo resolves stream-tracking attribution for a request.
// Claude Code subagents are detected via metadata.user_id in the body.
// opencode subagents are detected via headers, from either fork generation:
//   - builds >= .173: x-opencode-parent-session-id (no agent-type header)
//   - builds < .173: X-Opencode-Agent-Type: subagent + X-Opencode-Parent-Session
//
// A parent-session header is only sent when a parent session exists, so its
// mere presence implies a subagent; the legacy agent-type header is honoured on
// its own so a parent-header-less old fork still counts.
func (s *Server) subagentStreamInfo(r *http.Request, body []byte) (isSub bool, parentThread string) {
	if isSubagentFromBody(body) {
		return true, ""
	}
	// Legacy fork (< .173): explicit agent-type.
	if strings.EqualFold(headerCI(r.Header, "X-Opencode-Agent-Type"), "subagent") {
		if parent := firstHeader(r, parentHeaderNames...); parent != "" {
			return true, "opencode:" + parent
		}
		return true, ""
	}
	if parent := firstHeader(r, parentHeaderNames...); parent != "" {
		return true, "opencode:" + parent
	}
	return false, ""
}

// firstHeader returns the first non-empty value among the given header names.
func firstHeader(r *http.Request, names ...string) string {
	for _, n := range names {
		if v := headerCI(r.Header, n); v != "" {
			return v
		}
	}
	return ""
}

// headerCI reads a header, falling back to a case-insensitive map scan.
// net/http canonicalizes the names of headers it parses, so Header.Get already
// matches what the fork sends over the wire; the scan covers requests whose
// Header map was built programmatically with non-canonical keys (tests, and any
// future in-process caller). Multi-value semantics match Header.Get: first value.
func headerCI(h http.Header, name string) string {
	if v := h.Get(name); v != "" {
		return v
	}
	for k, vs := range h {
		if len(vs) > 0 && vs[0] != "" && strings.EqualFold(k, name) {
			return vs[0]
		}
	}
	return ""
}

// isSubagentFromBody checks whether the request body indicates a subagent.
// Parses metadata.user_id.agent_type from the JSON body.
func isSubagentFromBody(body []byte) bool {
	var req struct {
		Metadata struct {
			UserID string `json:"user_id"`
		} `json:"metadata"`
	}
	if json.Unmarshal(body, &req) != nil || req.Metadata.UserID == "" {
		return false
	}
	var parsed struct {
		AgentType string `json:"agent_type"`
	}
	if json.Unmarshal([]byte(req.Metadata.UserID), &parsed) != nil {
		return false
	}
	return parsed.AgentType == "subagent"
}

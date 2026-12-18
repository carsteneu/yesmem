package proxy

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/carsteneu/yesmem/internal/models"
)

// briefingData holds both briefing text and code map from a single daemon RPC call.
type briefingData struct {
	Text    string
	CodeMap string
}

// briefingRetryBackoff is how long an empty briefing entry (failed or empty
// daemon load) is served from cache before the next request retries the load.
// Long enough that a hung daemon does not block every request for the full
// RPC timeout, short enough that a transient failure heals quickly.
const briefingRetryBackoff = 60 * time.Second

// briefingEntry is a per-thread cache slot that remembers which project the
// snapshot was loaded for. A thread may switch working directory mid-session
// (e.g. when the user moves into a worktree), so we evict on project change.
type briefingEntry struct {
	project  string
	text     string
	codeMap  string
	loadedAt time.Time
}

// persistBriefingSnapshot writes a thread's briefing snapshot to proxy_state
// so a proxy restart mid-session can restore the exact bytes instead of
// regenerating a changed briefing. The guard lives HERE, at the write: only
// a key that names a session may carry the snapshot. A derived thread id
// (ThreadIsSession=false) is the same string for every session of that
// client, so persisting under it would replay one session's briefing into
// the next (#136960). Callers on the Anthropic path pass threadIsSession;
// the parity path passes ctx.ThreadIsSession.
func (s *Server) persistBriefingSnapshot(threadID string, isSession bool, e briefingEntry) {
	if s.briefingPersistFunc == nil || !isSession || threadID == "" || e.text == "" {
		return
	}
	data, err := json.Marshal(persistedBriefing{Project: e.project, Text: e.text, CodeMap: e.codeMap})
	if err != nil {
		return
	}
	s.briefingPersistFunc(briefingPersistKey(threadID), string(data))
}

// deletePersistedBriefing removes the snapshot so a later restart cannot
// resurrect an invalidated or refreshed-away briefing.
func (s *Server) deletePersistedBriefing(threadID string) {
	if s.briefingPersistFunc == nil || threadID == "" {
		return
	}
	s.briefingPersistFunc(briefingPersistKey(threadID), "")
}

// restoreBriefingFromStore reads a persisted snapshot back into the RAM
// cache. It refuses a snapshot whose project differs from the requested one
// (the thread switched CWD while the proxy was down) and leaves the cache
// untouched then, so the caller falls through to a fresh daemon load.
func (s *Server) restoreBriefingFromStore(threadID, project string) bool {
	if s.briefingLoadFunc == nil || threadID == "" || project == "" {
		return false
	}
	raw, ok := s.briefingLoadFunc(briefingPersistKey(threadID))
	if !ok || raw == "" {
		return false
	}
	var snap persistedBriefing
	if json.Unmarshal([]byte(raw), &snap) != nil || snap.Project != project {
		return false
	}
	if snap.Text == "" && snap.CodeMap == "" {
		// An empty snapshot is a failed load that was persisted before the
		// guard existed (or by a foreign writer): treat it as a miss so the
		// caller retries the daemon load instead of caching the empty entry
		// as a fresh hit and starving the retry.
		return false
	}
	s.briefingMu.Lock()
	if s.briefingCache == nil {
		s.briefingCache = make(map[string]briefingEntry)
	}
	s.briefingCache[threadID] = briefingEntry{
		project:  snap.Project,
		text:     snap.Text,
		codeMap:  snap.CodeMap,
		loadedAt: time.Now(),
	}
	s.briefingMu.Unlock()
	return true
}

// persistedBriefing is the proxy_state shape of a briefing snapshot.
type persistedBriefing struct {
	Project string `json:"project"`
	Text    string `json:"text"`
	CodeMap string `json:"code_map"`
}

// briefingPersistKey namespaces briefing snapshots inside proxy_state,
// mirroring the "timestamps:<threadID>" prefix of the TimestampStore.
func briefingPersistKey(threadID string) string {
	return "briefing:" + threadID
}

// getCachedBriefing returns the cached briefing + code map for a given thread.
// A miss (ok=false) happens when:
//   - the thread has no entry yet,
//   - the threadID or project is empty (we refuse to cache unattributable data),
//   - the cached entry was loaded for a different project (thread switched CWD),
//   - the cached entry is fully empty (no text, no code map — the shape of a
//     failed daemon load) and older than briefingRetryBackoff, so a transient
//     daemon error does not disable the briefing for the rest of the thread.
//     Non-empty entries never expire: the injected turns must stay
//     byte-stable for the prompt cache.
//
// Keying by threadID is deliberate: frozenStubs and capsCache are both per-thread,
// so the briefing cache MUST follow the same scope. A project-scoped cache would
// let a sawtooth refreeze on thread A invalidate thread B's message-prefix hash.
func (s *Server) getCachedBriefing(threadID, project string) (text, codeMap string, ok bool) {
	if threadID == "" || project == "" {
		return "", "", false
	}
	s.briefingMu.RLock()
	defer s.briefingMu.RUnlock()
	entry, exists := s.briefingCache[threadID]
	if !exists || entry.project != project {
		return "", "", false
	}
	if entry.isEmpty() && time.Since(entry.loadedAt) >= briefingRetryBackoff {
		return "", "", false
	}
	return entry.text, entry.codeMap, true
}

func (e briefingEntry) isEmpty() bool {
	return e.text == "" && e.codeMap == ""
}

// setCachedBriefing stores the briefing + code map for a specific thread.
// Empty threadID or project is ignored — we refuse to cache briefings we could
// not attribute. Writing a new (threadID, project) pair overwrites any previous
// entry for THAT thread (project switch eviction for the same thread), except
// that a fully empty write never replaces a non-empty entry of the same
// project (a late failed load must not downgrade a good briefing).
func (s *Server) setCachedBriefing(threadID, project, text, codeMap string) {
	if threadID == "" || project == "" {
		return
	}
	s.briefingMu.Lock()
	if s.briefingCache == nil {
		s.briefingCache = make(map[string]briefingEntry)
	}
	next := briefingEntry{
		project:  project,
		text:     text,
		codeMap:  codeMap,
		loadedAt: time.Now(),
	}
	if prev, exists := s.briefingCache[threadID]; exists && prev.project == project && !prev.isEmpty() && next.isEmpty() {
		s.briefingMu.Unlock()
		return
	}
	s.briefingCache[threadID] = next
	s.briefingMu.Unlock()
	// No persistence here: setCachedBriefing has no session verdict (the
	// Anthropic path derives threadIsSession in handleMessages, the parity
	// path carries ctx.ThreadIsSession). The call sites that know the verdict
	// persist via persistBriefingSnapshot — see injectBriefingTurn and
	// runOpenAIParityPipeline.
}

// invalidateBriefingForThread drops the cached briefing+codemap for one thread
// so the next request on that thread reloads from the daemon. Sawtooth refreeze
// calls this via invalidateThreadCaches; other threads stay untouched.
func (s *Server) invalidateBriefingForThread(threadID string) {
	if threadID == "" {
		return
	}
	s.briefingMu.Lock()
	delete(s.briefingCache, threadID)
	s.briefingMu.Unlock()
	// The persisted snapshot goes with the RAM entry: a restart must not
	// resurrect a briefing the sawtooth cycle just invalidated.
	s.deletePersistedBriefing(threadID)
}

// composeBriefingText returns the base briefing text with the rendered narrative
// appended after a blank-line separator. Nil or empty-Render narrative leaves the
// base text unchanged. This is called inside loadBriefing so the sawtooth refresh
// path captures the current narrative state into the cached briefing; the turn
// pair stays byte-stable until the next sawtooth refresh fires.
func composeBriefingText(base string, n *Narrative) string {
	if n == nil {
		return base
	}
	narrative := n.Render()
	if narrative == "" {
		return base
	}
	if base == "" {
		return narrative
	}
	return base + "\n\n" + narrative
}

// loadBriefing fetches the briefing text and code map from the daemon via generate_briefing RPC.
// The rendered narrative is appended from threadID's own narrative — never
// another thread's.
func (s *Server) loadBriefing(project, projectDir, threadID string) briefingData {
	if project == "" {
		s.logger.Printf("[briefing] skipped: no project name")
		return briefingData{}
	}
	params := map[string]any{
		"project":     daemonProject(project, projectDir),
		"project_dir": projectDir,
		// Same key the proxy registers in register_pid (anthropicThreadID):
		// the daemon resolves agent rows and the source_agent profile from it.
		"session_id": threadID,
	}
	// The messages path never calls register_pid (only the OpenAI paths do), so
	// the daemon gets the agent kind here. opencode thread ids carry the
	// "opencode:" prefix that anthropicThreadID builds; a codex client speaks the
	// OpenAI wire but its briefing is loaded through the same helper, and a
	// wrong label makes the briefing address the user as Claude.
	switch {
	case strings.HasPrefix(threadID, "opencode:"):
		params["source_agent"] = models.SourceAgentOpencode
	case strings.HasPrefix(threadID, "codex:"):
		params["source_agent"] = models.SourceAgentCodex
	}
	result, err := s.queryDaemon("generate_briefing", params)
	if err != nil {
		s.logger.Printf("%s[briefing] daemon error: %v%s", colorRed, err, colorReset)
		return briefingData{}
	}
	var resp struct {
		Text    string `json:"text"`
		CodeMap string `json:"code_map"`
	}
	if json.Unmarshal(result, &resp) != nil {
		text := strings.Trim(string(result), "\"")
		// Guard the empty threadID: getNarrative("") would be a shared entry,
		// letting unrelated sessions cross-contaminate narratives.
		if threadID == "" {
			return briefingData{}
		}
		composed := composeBriefingText(text, s.getNarrative(threadID))
		s.logger.Printf("[briefing] loaded (raw): %db (composed %db w/ narrative)", len(text), len(composed))
		return briefingData{Text: composed}
	}
	composedText := resp.Text
	if threadID != "" {
		composedText = composeBriefingText(resp.Text, s.getNarrative(threadID))
	}
	if composedText != "" {
		s.logger.Printf("[briefing] loaded: %db composed (base %db) + %db code_map for project=%s", len(composedText), len(resp.Text), len(resp.CodeMap), journalToken(project))
	} else {
		s.logger.Printf("[briefing] empty response for project=%s", journalToken(project))
	}
	return briefingData{Text: composedText, CodeMap: resp.CodeMap}
}

// loadBriefingData loads via the briefingLoader test seam when set, otherwise
// from the daemon.
func (s *Server) loadBriefingData(project, projectDir, threadID string) briefingData {
	if s.briefingLoader != nil {
		return s.briefingLoader(project, projectDir, threadID)
	}
	return s.loadBriefing(project, projectDir, threadID)
}

// refreshBriefing forces a briefing reload for one thread only. Called during
// sawtooth stub-cycles via invalidateThreadCaches: when thread X refreezes
// we reload its briefing+codemap so the next request rebuilds its cached
// prefix from scratch. Other threads sharing this project are untouched.
// The refreshed snapshot is persisted for session keys so a restart restores
// the post-refresh bytes; a failed (empty) reload keeps the old snapshot.
func (s *Server) refreshBriefing(threadID, project, projectDir string, isSession bool) {
	if data := s.loadBriefingData(project, projectDir, threadID); data.Text != "" {
		s.setCachedBriefing(threadID, project, data.Text, data.CodeMap)
		s.persistBriefingSnapshot(threadID, isSession, briefingEntry{project: project, text: data.Text, codeMap: data.CodeMap})
		s.logger.Printf("[briefing] refreshed during stub-cycle: tid=%s %db text + %db codemap", journalToken(threadID), len(data.Text), len(data.CodeMap))
	}
}

// recentLearningItem represents a recently remembered learning with its ID.
type recentLearningItem struct {
	ID   int64  `json:"id"`
	Text string `json:"text"`
}

// injectBriefingTurn prepends the briefing as a user/assistant turn pair at the
// beginning of the messages array. Returns true if injection happened.
// The turns are static per session → stable prefix → cacheable.
// isSession is the caller's verdict (threadIsSession from anthropicThread or
// ctx.ThreadIsSession on the parity path): only a session key may persist its
// snapshot. A bare Claude session id carries no prefix, so the verdict must
// never be guessed from the string shape.
func (s *Server) injectBriefingTurn(req map[string]any, reqIdx int, proj, threadID string, isSession bool) bool {
	text, _, ok := s.getCachedBriefing(threadID, proj)

	// Lazy-init: load briefing + code map on first request for this thread, or
	// reload when the thread switched project (rare — usually means a new CWD).
	// Per-thread scoping prevents sawtooth refreezes on one thread from
	// invalidating another thread's cached message prefix.
	if !ok && proj != "" && threadID != "" {
		if isSession {
			// Proxy restart mid-session: restore the persisted snapshot so
			// the bytes stay identical instead of regenerating a changed
			// briefing.
			s.restoreBriefingFromStore(threadID, proj)
			text, _, ok = s.getCachedBriefing(threadID, proj)
		}
		if !ok {
			data := s.loadBriefingData(proj, extractWorkingDirectory(req), threadID)
			s.setCachedBriefing(threadID, proj, data.Text, data.CodeMap)
			// Persist the snapshot for restart stability — session keys only.
			s.persistBriefingSnapshot(threadID, isSession, briefingEntry{project: proj, text: data.Text, codeMap: data.CodeMap})
			text = data.Text
		}
	}

	if text == "" {
		if proj != "" {
			s.logger.Printf("%s[briefing] WARN: empty briefing for project=%s, injection skipped%s", colorOrange, journalToken(proj), colorReset)
		}
		return false
	}

	msgs, ok := req["messages"].([]any)
	if !ok || len(msgs) == 0 {
		return false
	}

	// Check if already injected (first message contains our marker)
	if first, ok := msgs[0].(map[string]any); ok {
		if content, ok := first["content"].(string); ok {
			if strings.Contains(content, "<system-reminder>\nYour full session briefing") {
				return false
			}
		}
	}

	// Prepend user/assistant turn pair
	briefingTurns := []any{
		map[string]any{
			"role":    "user",
			"content": "<system-reminder>\n" + text + "\n</system-reminder>",
		},
		map[string]any{
			"role":    "assistant",
			"content": "Understood. I've read the session briefing.",
		},
	}
	req["messages"] = append(briefingTurns, msgs...)
	s.logger.Printf("[briefing] injected user/assistant turn: %db for tid=%s", len(text), journalToken(threadID))
	return true
}

// injectCodeMapTurn appends the code map as a user/assistant turn after the briefing.
// Same pattern: static per session, cacheable, dedup-protected.
func (s *Server) injectCodeMapTurn(req map[string]any, reqIdx int, proj, threadID string) bool {
	_, cm, _ := s.getCachedBriefing(threadID, proj)

	if cm == "" {
		s.logger.Printf("[codemap] skip: empty for project=%s", journalToken(proj))
		return false
	}

	msgs, ok := req["messages"].([]any)
	if !ok || len(msgs) == 0 {
		return false
	}

	// Check if already injected (our specific marker, not generic "## Code Map")
	for _, m := range msgs[:min(4, len(msgs))] {
		if msg, ok := m.(map[string]any); ok {
			if content, ok := msg["content"].(string); ok {
				if strings.Contains(content, "Understood. I've read the code map.") {
					return false
				}
			}
		}
	}

	// Find insertion point: after briefing turn pair (index 2) or at start
	insertAt := 0
	if len(msgs) >= 2 {
		if first, ok := msgs[0].(map[string]any); ok {
			if content, ok := first["content"].(string); ok {
				if strings.Contains(content, "<system-reminder>\nYour full session briefing") {
					insertAt = 2
				}
			}
		}
	}

	codeMapTurns := []any{
		map[string]any{
			"role":    "user",
			"content": "<system-reminder>\n" + cm + "\n</system-reminder>",
		},
		map[string]any{
			"role":    "assistant",
			"content": "Understood. I've read the code map.",
		},
	}

	// Insert at position
	newMsgs := make([]any, 0, len(msgs)+2)
	newMsgs = append(newMsgs, msgs[:insertAt]...)
	newMsgs = append(newMsgs, codeMapTurns...)
	newMsgs = append(newMsgs, msgs[insertAt:]...)
	req["messages"] = newMsgs
	s.logger.Printf("[codemap] injected user/assistant turn: %db for tid=%s", len(cm), journalToken(threadID))
	return true
}

// Deprecated: popRecentRemember is no longer called from the proxy pipeline.
// Fresh remember injection caused echo-loops: Claude saved a learning, saw it
// again next turn as [yesmem fresh memory], and reacted to its own output.
// Recovery after /clear is handled by recovery.go, subagents get their own briefing.
// The daemon-side handler (pop_recent_remember) still exists but is effectively dead code.
func (s *Server) popRecentRemember() []recentLearningItem {
	result, err := s.queryDaemon("pop_recent_remember", map[string]any{})
	if err != nil {
		return nil
	}
	var resp struct {
		Items []recentLearningItem `json:"items"`
	}
	if json.Unmarshal(result, &resp) != nil {
		return nil
	}
	return resp.Items
}

// getPivotMoments returns cached pivot moment texts (refreshed every 5 minutes).
func (s *Server) getPivotMoments() []string {
	s.pivotMu.RLock()
	if time.Since(s.pivotCached) < 5*time.Minute && s.pivotTexts != nil {
		defer s.pivotMu.RUnlock()
		return s.pivotTexts
	}
	s.pivotMu.RUnlock()

	result, err := s.queryDaemon("get_learnings", map[string]any{
		"category": "pivot_moment",
	})
	if err != nil {
		s.logger.Printf("pivot moments query failed (continuing without): %v", err)
		return nil
	}

	var learnings []struct {
		Content string `json:"content"`
	}
	if err := json.Unmarshal(result, &learnings); err != nil {
		s.logger.Printf("pivot moments parse error: %v", err)
		return nil
	}

	texts := make([]string, len(learnings))
	for i, l := range learnings {
		texts[i] = l.Content
	}

	s.pivotMu.Lock()
	s.pivotTexts = texts
	s.pivotCached = time.Now()
	s.pivotMu.Unlock()

	s.logger.Printf("cached %d pivot moments from daemon", len(texts))
	return texts
}

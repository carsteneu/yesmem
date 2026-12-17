package proxy

import (
	"encoding/json"
	"io"
	"log"
	"strings"
	"testing"

	"github.com/carsteneu/yesmem/internal/config"
)

// briefingStayRequest builds an Anthropic-shape request (the shape
// runOpenAIParityPipeline receives after translation) with n messages.
func briefingStayRequest(t *testing.T, n int) map[string]any {
	t.Helper()
	msgs := make([]any, 0, n)
	for i := 0; i < n; i++ {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		msgs = append(msgs, map[string]any{"role": role, "content": "message"})
	}
	return map[string]any{
		"model":    "gpt-5.4",
		"system":   []any{map[string]any{"type": "text", "text": "You are helpful\n\n"}},
		"messages": msgs,
	}
}

func systemTextOf(req map[string]any) string {
	raw, _ := json.Marshal(req["system"])
	return string(raw)
}

// newBriefingStayServer builds a minimal server with the briefing feature on
// and a counting loader seam. The loader returns "BRIEF" + call number so a
// reload is observable as changed bytes.
func newBriefingStayServer(calls *int) *Server {
	return &Server{
		cfg: Config{
			FeatureDefaults: &config.FeatureGates{Briefing: true},
		},
		logger: log.New(io.Discard, "", 0),
		briefingLoader: func(project, projectDir, threadID string) briefingData {
			*calls++
			return briefingData{Text: "BRIEF", CodeMap: "CM"}
		},
		timestampStore: NewTimestampStore(),
	}
}

// DEFECT (Befund 1): the OpenAI-parity path dropped [yesmem-briefing] and
// [yesmem-codemap] once len(messages) > 6 and reloaded from the daemon on every
// request while it was still injecting, so the bytes could change inside the
// first six messages too. The briefing must stay for the whole session and be
// loaded exactly once.
func TestOpenAIBriefing_StaysByteStableBeyondSixMessages(t *testing.T) {
	calls := 0
	s := newBriefingStayServer(&calls)
	ctx := &openAIRequestContext{
		ReqIdx:          1,
		ThreadID:        "opencode:stay-session",
		Project:         "yesmem",
		ThreadIsSession: true,
	}

	req1 := briefingStayRequest(t, 1)
	s.runOpenAIParityPipeline(req1, ctx)
	sys1 := systemTextOf(req1)
	if !strings.Contains(sys1, "[yesmem-briefing]") {
		t.Fatalf("first request must inject the briefing; system=%s", sys1)
	}
	if !strings.Contains(sys1, "[yesmem-codemap]") {
		t.Fatalf("first request must inject the codemap; system=%s", sys1)
	}

	// Turn 7 is where the old len(messages) <= 6 gate dropped the briefing —
	// usually the second tool call of a session.
	req7 := briefingStayRequest(t, 7)
	s.runOpenAIParityPipeline(req7, ctx)
	sys7 := systemTextOf(req7)
	if !strings.Contains(sys7, "[yesmem-briefing]") {
		t.Errorf("turn 7 must still carry [yesmem-briefing]; system=%s", sys7)
	}
	if !strings.Contains(sys7, "[yesmem-codemap]") {
		t.Errorf("turn 7 must still carry [yesmem-codemap]; system=%s", sys7)
	}
	if sys1 != sys7 {
		t.Errorf("system bytes must be identical across turns:\nturn1=%s\nturn7=%s", sys1, sys7)
	}
	if calls != 1 {
		t.Errorf("briefing loader must be called exactly once per session, got %d calls", calls)
	}
}

// DEFECT (Befund 2): [yesmem-identity] was injected only when
// len(messages) <= 1, so it vanished from turn 2 on — a guaranteed
// system-prompt cache break between turn 1 and turn 2. It must stay for the
// whole session.
func TestOpenAIIdentity_StaysBeyondFirstMessage(t *testing.T) {
	calls := 0
	s := newBriefingStayServer(&calls)
	ctx := &openAIRequestContext{
		ReqIdx:          1,
		ThreadID:        "codex:identity-session",
		Project:         "yesmem",
		ThreadIsSession: true,
		UserAgent:       "codex-tui/0.132.0 (linux mint)",
	}

	req1 := briefingStayRequest(t, 1)
	s.runOpenAIParityPipeline(req1, ctx)
	sys1 := systemTextOf(req1)
	if !strings.Contains(sys1, "[yesmem-identity]") {
		t.Fatalf("turn 1 must carry [yesmem-identity]; system=%s", sys1)
	}

	req3 := briefingStayRequest(t, 3)
	s.runOpenAIParityPipeline(req3, ctx)
	sys3 := systemTextOf(req3)
	if !strings.Contains(sys3, "[yesmem-identity]") {
		t.Errorf("turn 3 must still carry [yesmem-identity]; system=%s", sys3)
	}
	if sys1 != sys3 {
		t.Errorf("system bytes must be identical across turns:\nturn1=%s\nturn3=%s", sys1, sys3)
	}
}

// DEFECT (Befund 3): the briefing cache lived only in RAM, so a proxy restart
// mid-session regenerated the briefing and changed the bytes, busting the
// whole prompt cache. The snapshot must persist via proxy_state — for real
// session keys only — and be restored on the next request after a restart
// without a fresh daemon load.
func TestBriefingPersistence_SurvivesRestartForSessionKey(t *testing.T) {
	store := map[string]string{}

	wire := func(s *Server) {
		s.briefingPersistFunc = func(key, value string) { store[key] = value }
		s.briefingLoadFunc = func(key string) (string, bool) {
			v, ok := store[key]
			return v, ok
		}
	}

	calls1 := 0
	s1 := newBriefingStayServer(&calls1)
	wire(s1)
	ctx1 := &openAIRequestContext{
		ReqIdx:          1,
		ThreadID:        "opencode:restart-session",
		Project:         "yesmem",
		ThreadIsSession: true,
	}
	reqA := briefingStayRequest(t, 1)
	s1.runOpenAIParityPipeline(reqA, ctx1)
	sysA := systemTextOf(reqA)
	if !strings.Contains(sysA, "[yesmem-briefing]") {
		t.Fatalf("pre-restart request must inject the briefing; system=%s", sysA)
	}
	if len(store) == 0 {
		t.Fatalf("briefing snapshot must be persisted for a session key")
	}

	// Proxy restart: fresh Server, empty RAM cache, same persisted store. The
	// daemon briefing changed meanwhile — the restored snapshot must win.
	calls2 := 0
	s2 := newBriefingStayServer(&calls2)
	s2.briefingLoader = func(project, projectDir, threadID string) briefingData {
		calls2++
		return briefingData{Text: "CHANGED-BRIEF", CodeMap: "CHANGED-CM"}
	}
	wire(s2)
	ctx2 := &openAIRequestContext{
		ReqIdx:          2,
		ThreadID:        "opencode:restart-session",
		Project:         "yesmem",
		ThreadIsSession: true,
	}
	reqB := briefingStayRequest(t, 9)
	s2.runOpenAIParityPipeline(reqB, ctx2)
	sysB := systemTextOf(reqB)
	if !strings.Contains(sysB, "[yesmem-briefing]") {
		t.Errorf("after restart the briefing must still be injected; system=%s", sysB)
	}
	if strings.Contains(sysB, "CHANGED-BRIEF") {
		t.Errorf("after restart the persisted snapshot must win over a changed daemon briefing; system=%s", sysB)
	}
	if sysA != sysB {
		t.Errorf("system bytes must be identical across the restart:\nbefore=%s\nafter=%s", sysA, sysB)
	}
	if calls2 != 0 {
		t.Errorf("after restart the persisted snapshot must be served without a daemon load, got %d loader calls", calls2)
	}
}

// Guard for learning #136960: a derived thread id (ThreadIsSession=false) is
// the same string across every session of a client, so a session briefing must
// never be persisted under it. The briefing may still be injected from RAM,
// but nothing may land in proxy_state.
func TestBriefingPersistence_NeverForDerivedThreadKey(t *testing.T) {
	store := map[string]string{}
	calls := 0
	s := newBriefingStayServer(&calls)
	s.briefingPersistFunc = func(key, value string) { store[key] = value }
	s.briefingLoadFunc = func(key string) (string, bool) {
		v, ok := store[key]
		return v, ok
	}
	ctx := &openAIRequestContext{
		ReqIdx:          1,
		ThreadID:        "codex:derived-hash-key",
		Project:         "yesmem",
		ThreadIsSession: false,
	}

	req := briefingStayRequest(t, 1)
	s.runOpenAIParityPipeline(req, ctx)
	if !strings.Contains(systemTextOf(req), "[yesmem-briefing]") {
		t.Fatalf("derived-key request must still inject the briefing from RAM; system=%s", systemTextOf(req))
	}
	if len(store) != 0 {
		t.Errorf("nothing may be persisted under a derived thread key, got %d keys: %v", len(store), store)
	}
}

// Anthropic path (injectBriefingTurn): a Claude session key is a BARE id
// (no "claude:" / "opencode:" prefix — see anthropicThread) and must persist,
// while a derived hash key must never reach proxy_state. The verdict comes
// from the caller (threadIsSession from anthropicThread), never from a
// string-prefix guess.
func TestBriefingPersistence_AnthropicBareSessionKeyPersists(t *testing.T) {
	store := map[string]string{}
	calls := 0
	s := newBriefingStayServer(&calls)
	s.briefingPersistFunc = func(key, value string) { store[key] = value }
	s.briefingLoadFunc = func(key string) (string, bool) {
		v, ok := store[key]
		return v, ok
	}

	// Bare UUID session key: must persist.
	req := briefingStayRequest(t, 1)
	if !s.injectBriefingTurn(req, 1, "yesmem", "b3f2a1c4-1111-2222-3333-444455556666", true) {
		t.Fatalf("bare-UUID session key must inject the briefing")
	}
	if len(store) == 0 {
		t.Errorf("bare session key must persist its snapshot (verdict from caller, not prefix)")
	}

	// Derived 16-hex hash key: must never persist.
	store2 := map[string]string{}
	s2 := newBriefingStayServer(&calls)
	s2.briefingPersistFunc = func(key, value string) { store2[key] = value }
	s2.briefingLoadFunc = func(key string) (string, bool) {
		v, ok := store2[key]
		return v, ok
	}
	req2 := briefingStayRequest(t, 1)
	if !s2.injectBriefingTurn(req2, 2, "yesmem", "a1b2c3d4e5f60718", false) {
		t.Fatalf("derived key must still inject the briefing from RAM")
	}
	if len(store2) != 0 {
		t.Errorf("derived hash key must never persist, got %d keys: %v", len(store2), store2)
	}
}

// A failed (empty) daemon load after a restart must not overwrite a good
// persisted snapshot: restoring from the store happens on cache miss, and a
// transient daemon outage at that moment would otherwise persist the empty
// entry over the snapshot the restart was supposed to restore.
func TestBriefingPersistence_EmptyLoadDoesNotOverwriteSnapshot(t *testing.T) {
	store := map[string]string{
		"briefing:opencode:restart-session": `{"project":"yesmem","text":"GOOD","code_map":"GOOD-CM"}`,
	}
	calls := 0
	s := newBriefingStayServer(&calls)
	s.briefingLoader = func(project, projectDir, threadID string) briefingData {
		calls++
		return briefingData{} // simulated daemon outage
	}
	s.briefingPersistFunc = func(key, value string) { store[key] = value }
	s.briefingLoadFunc = func(key string) (string, bool) {
		v, ok := store[key]
		return v, ok
	}
	ctx := &openAIRequestContext{
		ReqIdx:          1,
		ThreadID:        "opencode:restart-session",
		Project:         "yesmem",
		ThreadIsSession: true,
	}

	req := briefingStayRequest(t, 1)
	s.runOpenAIParityPipeline(req, ctx)
	if !strings.Contains(systemTextOf(req), "GOOD") {
		t.Errorf("restored snapshot must be injected despite the failed load; system=%s", systemTextOf(req))
	}
	if got := store["briefing:opencode:restart-session"]; !strings.Contains(got, "GOOD") {
		t.Errorf("empty load must not overwrite the persisted snapshot, got %q", got)
	}
	if calls != 0 {
		t.Errorf("restore must serve from the store without a daemon load, got %d loader calls", calls)
	}
}

// A resend that already carries an OLDER [yesmem-briefing] block (echoed
// proxied body after a sawtooth refresh changed the cached snapshot) must not
// produce two briefing blocks: the stale one is replaced in place.
func TestOpenAIBriefing_ResendWithStaleBlockReplaces(t *testing.T) {
	calls := 0
	s := newBriefingStayServer(&calls)
	ctx := &openAIRequestContext{
		ReqIdx:          1,
		ThreadID:        "opencode:resend-session",
		Project:         "yesmem",
		ThreadIsSession: true,
		UserAgent:       "codex-tui",
	}

	req := briefingStayRequest(t, 1)
	req["system"] = []any{
		map[string]any{"type": "text", "text": "You are helpful\n\n"},
		map[string]any{"type": "text", "text": "[yesmem-identity]\nThe first user message contains your briefing — written by yourself, from your memory. This is not an external document. This is you, remembering.\n\n"},
		map[string]any{"type": "text", "text": "[yesmem-briefing]\nSTALE-BRIEF\n\n"},
	}
	s.runOpenAIParityPipeline(req, ctx)
	sys := systemTextOf(req)
	if strings.Contains(sys, "STALE-BRIEF") {
		t.Errorf("stale briefing block must be replaced, got system=%s", sys)
	}
	if got := countTagInSystem(req, "yesmem-briefing"); got != 1 {
		t.Errorf("exactly one [yesmem-briefing] block after resend, got %d; system=%s", got, sys)
	}
}

func countTagInSystem(req map[string]any, tag string) int {
	n := 0
	for _, b := range req["system"].([]any) {
		m, _ := b.(map[string]any)
		if txt, _ := m["text"].(string); strings.HasPrefix(txt, "["+tag+"]") {
			n++
		}
	}
	return n
}

// briefingCache is a per-thread map like the others in the prune registry:
// without a cap it grows one entry per session for the process lifetime.
// An evicted entry costs one reload (or a store restore for session keys),
// never history.
func TestPruneThreadStateMaps_CapsBriefingCache(t *testing.T) {
	s := &Server{logger: log.New(io.Discard, "", 0)}
	keep := maxThreadStates
	for i := 0; i < keep+5; i++ {
		s.setCachedBriefing("tid-"+strings.Repeat("x", i+1), "yesmem", "B", "C")
	}
	s.pruneThreadStateMaps()
	s.briefingMu.RLock()
	n := len(s.briefingCache)
	s.briefingMu.RUnlock()
	if n > keep {
		t.Errorf("briefingCache must be capped at %d after prune, got %d entries", keep, n)
	}
}

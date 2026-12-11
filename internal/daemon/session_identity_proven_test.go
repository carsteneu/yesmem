package daemon

import (
	"bytes"
	"encoding/json"
	"log"
	"strings"
	"testing"

	"github.com/carsteneu/yesmem/internal/storage"
)

// The daemon must never answer with, or write to, an identity it cannot attribute.
// The global last-writer-wins state (active_session_opencode) names whichever
// session touched the proxy last, so a caller that brings no identity of its own
// used to be handed that one. These tests pin the opposite contract: no identity
// claim, no identity — and no foreign row.
//
// "Claim" is the honest word: the sources arrive over a same-UID socket, so an
// explicit session id is the caller's own statement, and the PID and cwd proofs
// are evidence this process can check, not credentials.

// seedForeignKeyState plants the global fallback a foreign session leaves behind,
// so a test can prove it is no longer read for identity.
func seedForeignKeyState(t *testing.T, s *storage.Store, foreign string) {
	t.Helper()
	if err := s.SetProxyState("active_session_opencode", foreign); err != nil {
		t.Fatalf("seed active_session_opencode: %v", err)
	}
}

// seedForeignAgent stores a running opencode agent with a phase and a heartbeat
// the write paths would overwrite if they resolved the foreign identity.
func seedForeignAgent(t *testing.T, h *Handler, a storage.Agent) *storage.Agent {
	t.Helper()
	agent := newStoredAgent(t, h, a)
	// AgentCreate persists neither phase nor heartbeat, so they are written here.
	if err := h.store.AgentUpdate(agent.ID, map[string]any{
		"phase":        "Phase 1/7 ANALYZE",
		"heartbeat_at": "2020-01-01T00:00:00Z",
	}); err != nil {
		t.Fatalf("seed phase and heartbeat: %v", err)
	}
	reloaded, err := h.store.AgentGet(agent.ID)
	if err != nil || reloaded == nil {
		t.Fatalf("reload seeded agent: %v", err)
	}
	return reloaded
}

func TestWhoami_UnknownCallerGetsNoIdentity(t *testing.T) {
	h, s := mustHandler(t)
	isolateHome(t)
	seedForeignKeyState(t, s, "opencode:ses_FOREIGN")

	for name, params := range map[string]map[string]any{
		"no params":              {},
		"opencode-flagged only":  {"_source_agent": "opencode"},
		"no identity, with cwd":  {"_source_agent": "opencode", "_cwd": "/no/such/dir"},
		"empty session_id param": {"session_id": ""},
	} {
		resp := h.Handle(Request{Method: "whoami", Params: params})
		if resp.Error != "" {
			t.Fatalf("%s: whoami error: %s", name, resp.Error)
		}
		var out map[string]any
		if err := json.Unmarshal(resp.Result, &out); err != nil {
			t.Fatalf("%s: decode: %v", name, err)
		}
		if got, _ := out["session_id"].(string); got != "" {
			t.Errorf("%s: session_id = %q, want none — the caller proved no identity", name, got)
		}
		if out["is_agent"] != false {
			t.Errorf("%s: is_agent = %v, want false", name, out["is_agent"])
		}
		if _, ok := out["agent_id"]; ok {
			t.Errorf("%s: agent_id present (%v), want no agent identity", name, out["agent_id"])
		}
	}
}

func TestUpdateAgentStatus_UnknownCallerLeavesForeignRowAlone(t *testing.T) {
	h, s := mustHandler(t)
	isolateHome(t)
	const foreignOpencode = "ses_FOREIGN"
	agent := seedForeignAgent(t, h, storage.Agent{
		ID: "agent-foreign", Project: "/repo/foreign", Section: "foreign-sec",
		SessionID: "opencode:" + foreignOpencode, Status: "running", Backend: "opencode",
		OpencodeSessionID: foreignOpencode,
	})
	seedForeignKeyState(t, s, "opencode:"+foreignOpencode)

	resp := h.Handle(Request{Method: "update_agent_status", Params: map[string]any{
		"phase": "Phase 9/9 HIJACKED",
	}})
	if resp.Error == "" {
		t.Fatal("update_agent_status without any identity returned no error")
	}
	if !strings.Contains(resp.Error, "caller identity unknown") {
		t.Errorf("error = %q, want it to name the unknown caller", resp.Error)
	}

	reloaded, err := s.AgentGet(agent.ID)
	if err != nil || reloaded == nil {
		t.Fatalf("reload agent: %v", err)
	}
	if reloaded.Phase != "Phase 1/7 ANALYZE" {
		t.Errorf("phase = %q, want the foreign agent's phase untouched", reloaded.Phase)
	}
	if reloaded.HeartbeatAt != "2020-01-01T00:00:00Z" {
		t.Errorf("heartbeat = %q, want the foreign agent's heartbeat untouched", reloaded.HeartbeatAt)
	}
}

func TestScratchpadWrite_UnknownCallerClaimsNoOwner(t *testing.T) {
	h, s := mustHandler(t)
	isolateHome(t)
	const foreignOpencode = "ses_FOREIGN_SCRATCH"
	seedForeignAgent(t, h, storage.Agent{
		ID: "agent-foreign-scratch", Project: "/repo/foreign", Section: "foreign-sec",
		SessionID: "opencode:" + foreignOpencode, Status: "running", Backend: "opencode",
		OpencodeSessionID: foreignOpencode,
	})
	seedForeignKeyState(t, s, "opencode:"+foreignOpencode)

	resp := h.Handle(Request{Method: "scratchpad_write", Params: map[string]any{
		"project": "proj-anon", "section": "sec-anon", "content": "status: working",
	}})
	if resp.Error != "" {
		t.Fatalf("scratchpad_write: %s", resp.Error)
	}
	sections, err := s.ScratchpadRead("proj-anon", "sec-anon")
	if err != nil || len(sections) != 1 {
		t.Fatalf("read section: %v, %d rows", err, len(sections))
	}
	if sections[0].Owner != "" {
		t.Errorf("owner = %q, want none — the caller proved no identity", sections[0].Owner)
	}
	foreign, err := s.AgentGetAnyBySession("opencode:" + foreignOpencode)
	if err != nil || foreign == nil {
		t.Fatalf("reload foreign agent: %v", err)
	}
	if foreign.HeartbeatAt != "2020-01-01T00:00:00Z" {
		t.Errorf("foreign agent heartbeat = %q, want untouched", foreign.HeartbeatAt)
	}
}

func TestSpawnAgent_UnknownCallerGetsNoGuessedCallerSession(t *testing.T) {
	h, s := mustHandler(t)
	isolateHome(t)
	seedForeignKeyState(t, s, "opencode:ses_FOREIGN_SPAWN")

	resp := h.Handle(Request{Method: "spawn_agent", Params: map[string]any{
		"project":  "proj-spawn-anon",
		"section":  "sec-spawn-anon",
		"work_dir": t.TempDir(),
	}})
	if resp.Error != "" {
		t.Fatalf("spawn_agent: %s", resp.Error)
	}
	var out map[string]any
	if err := json.Unmarshal(resp.Result, &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	id, _ := out["id"].(string)
	if id == "" {
		t.Fatalf("no agent id in response: %s", resp.Result)
	}
	agent, err := s.AgentGet(id)
	if err != nil || agent == nil {
		t.Fatalf("reload spawned agent: %v", err)
	}
	if agent.CallerSession != "" {
		t.Errorf("caller_session = %q, want none — a guessed orchestrator would receive this agent's DONE", agent.CallerSession)
	}
	if warning, _ := out["warning"].(string); !strings.Contains(warning, "DONE") {
		t.Errorf("warning = %q, want the response to say that a DONE without a caller session is not delivered", warning)
	}
}

func TestResolveSessionID_NoIdentityWithoutProof(t *testing.T) {
	h, s := mustHandler(t)
	isolateHome(t)
	seedForeignKeyState(t, s, "opencode:ses_FOREIGN_RESOLVE")

	if got := h.resolveSessionID(map[string]any{}, "missing"); got != "" {
		t.Errorf("resolveSessionID on the global active session = %q, want none", got)
	}
	if got := h.resolveSessionID(map[string]any{"_source_agent": "opencode"}, "missing"); got != "" {
		t.Errorf("resolveSessionID via active_session_opencode = %q, want none", got)
	}
}

// An attribution is reported once, not on every request: the paths that reach it
// run per tool call, so a repeated line would be the loudest thing in the log.
func TestAttributionLogIsThrottled(t *testing.T) {
	var buf bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(previous)

	for i := 0; i < 3; i++ {
		logAttributedSession("ses_throttle_probe", "_cwd", `"/probe"`)
	}
	if got := strings.Count(buf.String(), "ses_throttle_probe"); got != 1 {
		t.Errorf("the same attribution was logged %d times, want 1", got)
	}
}

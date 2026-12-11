package daemon

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/carsteneu/yesmem/internal/opencode"
	"github.com/carsteneu/yesmem/internal/storage"
)

// stopInterruptService is a stub opencode service for the stop paths. It records
// every call in one ordered list (the daemon's own stop actions share it, so a
// test can prove what ran before what), answers the activity read with "no
// turn" unless told otherwise, and serves child sessions by parent id.
type stopInterruptService struct {
	mu            sync.Mutex
	order         []string
	interrupts    []string
	children      map[string][]string
	failInterrupt bool
	activeTurn    bool
	// abortedTurn answers the activity read with the settlement an interrupt
	// writes: a failed turn whose error is "aborted".
	abortedTurn bool
}

func (s *stopInterruptService) note(event string) {
	s.mu.Lock()
	s.order = append(s.order, event)
	s.mu.Unlock()
}

func (s *stopInterruptService) events() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.order...)
}

func (s *stopInterruptService) interruptCalls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.interrupts...)
}

func (s *stopInterruptService) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	writeJSON := func(v any) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(v)
	}
	path := r.URL.Path
	switch {
	case strings.HasPrefix(path, "/api/session/") && strings.HasSuffix(path, "/interrupt"):
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/api/session/"), "/interrupt")
		s.mu.Lock()
		s.order = append(s.order, "interrupt:"+id)
		s.interrupts = append(s.interrupts, id)
		fail := s.failInterrupt
		s.mu.Unlock()
		if fail {
			w.WriteHeader(http.StatusInternalServerError)
			writeJSON(map[string]any{"message": "boom"})
			return
		}
		writeJSON(map[string]any{"interrupted": true})
	case path == "/api/session":
		parent := r.URL.Query().Get("parentID")
		s.mu.Lock()
		kids := s.children[parent]
		s.mu.Unlock()
		data := make([]map[string]any, 0, len(kids))
		for _, id := range kids {
			data = append(data, map[string]any{"id": id, "parentID": parent})
		}
		writeJSON(map[string]any{"data": data})
	case strings.HasPrefix(path, "/api/session/") && strings.HasSuffix(path, "/message"):
		s.mu.Lock()
		active := s.activeTurn
		aborted := s.abortedTurn
		s.mu.Unlock()
		now := time.Now().UnixMilli()
		if aborted {
			writeJSON(map[string]any{"data": []map[string]any{
				{"id": "m_aborted", "type": "assistant",
					"time":  map[string]any{"created": now - 5000, "completed": now},
					"error": map[string]any{"type": "aborted", "message": "Step interrupted"}},
			}})
			return
		}
		if !active {
			writeJSON(map[string]any{"data": []any{}})
			return
		}
		// A turn stamped at the read, so it lands after any stop decision.
		writeJSON(map[string]any{"data": []map[string]any{
			{"id": "m1", "type": "assistant", "time": map[string]any{"created": now, "completed": now}},
		}})
	default:
		http.NotFound(w, r)
	}
}

// stubStopInterruptService points the service seam at svc.
func stubStopInterruptService(t *testing.T, svc *stopInterruptService) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(svc)
	t.Cleanup(srv.Close)
	prev := opencodeV2Service
	opencodeV2Service = func() *opencode.Client {
		return opencode.NewClient(opencode.Service{ID: "stop-interrupt-stub", URL: srv.URL})
	}
	t.Cleanup(func() { opencodeV2Service = prev })
	return srv
}

// stopInterruptRow seeds one agent row for the stop tests below.
func stopInterruptRow(t *testing.T, s *storage.Store, id, backend, opencodeSessionID string, pid int) {
	t.Helper()
	if err := s.AgentCreate(storage.Agent{
		ID:                id,
		Project:           "stop-interrupt-project",
		Section:           "yesloop-" + id,
		SessionID:         "sess-" + id,
		Status:            "running",
		Backend:           backend,
		OpencodeSessionID: opencodeSessionID,
		PID:               pid,
		CreatedAt:         time.Now().Format(time.RFC3339),
	}); err != nil {
		t.Fatalf("AgentCreate(%s): %v", id, err)
	}
}

func stopInterruptResult(t *testing.T, h *Handler, id string) map[string]any {
	t.Helper()
	resp := h.Handle(Request{Method: "stop_agent", Params: map[string]any{"to": id}})
	if resp.Error != "" {
		t.Fatalf("stop_agent(%s): %s", id, resp.Error)
	}
	var result map[string]any
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("decode stop_agent result %s: %v", resp.Result, err)
	}
	return result
}

// TestStopAgentInterruptsTheSessionBeforeTheSignal: the session lives in the
// opencode server, so killing the TUI leaves it working (incident #124538). The
// stop must ask the service to interrupt it first — before the process signal,
// because the interrupt is what ends the turn.
func TestStopAgentInterruptsTheSessionBeforeTheSignal(t *testing.T) {
	requireProcTable(t)
	h, s := mustHandler(t)
	pinProcessTable(t)
	stubProcCmdline(t, "/home/tester/.opencode/bin/opencode\x00--theme\x00yesmem-loop")

	bystander, _ := startBystander(t)
	svc := &stopInterruptService{}
	stubStopInterruptService(t, svc)

	prevSignal := agentProcSignal
	agentProcSignal = func(pid int, sig syscall.Signal) error {
		svc.note("signal")
		return prevSignal(pid, sig)
	}
	t.Cleanup(func() { agentProcSignal = prevSignal })

	stopInterruptRow(t, s, "agent-stop-interrupt", "opencode", "ses_stop_interrupt", bystander.Process.Pid)

	result := stopInterruptResult(t, h, "agent-stop-interrupt")

	if got := result["session_interrupted"]; got != true {
		t.Errorf("session_interrupted = %v, want true: %v", got, result)
	}
	events := svc.events()
	want := []string{"interrupt:ses_stop_interrupt", "signal"}
	if len(events) < 2 || events[0] != want[0] || events[1] != want[1] {
		t.Errorf("order = %v, want %v (the interrupt ends the turn, the signal ends the process)", events, want)
	}
	// The session was interrupted and nothing ran afterwards: no residual.
	if residual, ok := result["residual"]; ok {
		t.Errorf("residual = %v, want none for an interrupted, quiet session", residual)
	}
}

// TestStopAgentStillStopsWhenTheInterruptFails: an unreachable or failing
// service must not turn stop_agent into a no-op. The process is still signalled,
// the row closes, and the answer says what went wrong.
func TestStopAgentStillStopsWhenTheInterruptFails(t *testing.T) {
	requireProcTable(t)
	h, s := mustHandler(t)
	pinProcessTable(t)
	stubProcCmdline(t, "/home/tester/.opencode/bin/opencode\x00--theme\x00yesmem-loop")

	bystander, exited := startBystander(t)
	svc := &stopInterruptService{failInterrupt: true}
	stubStopInterruptService(t, svc)

	stopInterruptRow(t, s, "agent-stop-failing", "opencode", "ses_failing", bystander.Process.Pid)

	result := stopInterruptResult(t, h, "agent-stop-failing")

	if result["status"] != "stopped" {
		t.Errorf("status = %v, want stopped despite the interrupt failure: %v", result["status"], result)
	}
	msg, ok := result["session_interrupted"].(string)
	if !ok || !strings.HasPrefix(msg, "error:") {
		t.Errorf("session_interrupted = %v, want an \"error: ...\" string", result["session_interrupted"])
	}
	select {
	case <-exited:
	case <-time.After(3 * time.Second):
		t.Error("a failed interrupt kept the process signal from running")
	}
	a, err := s.AgentGet("agent-stop-failing")
	if err != nil || a == nil {
		t.Fatalf("AgentGet: %v", err)
	}
	if a.Status != "stopped" {
		t.Errorf("row status = %q, want stopped", a.Status)
	}
}

// TestStopAgentDoesNotFollowASelfLinkedChild: the child walk is bounded by depth
// anyway, but a service that reports a session as its own child must not make
// every level interrupt the same id again.
func TestStopAgentDoesNotFollowASelfLinkedChild(t *testing.T) {
	h, s := mustHandler(t)
	svc := &stopInterruptService{children: map[string][]string{
		"ses_self_link": {"ses_self_link"},
	}}
	stubStopInterruptService(t, svc)

	stopInterruptRow(t, s, "agent-self-link", "opencode", "ses_self_link", los38sDeadPID(t))

	stopInterruptResult(t, h, "agent-self-link")

	if calls := svc.interruptCalls(); len(calls) != 1 || calls[0] != "ses_self_link" {
		t.Errorf("interrupt calls = %v, want exactly the session itself", calls)
	}
}

// TestStopAgentDoesNotInterruptANonOpencodeAgent: only opencode sessions live
// outside the process. The row carries a session id, so the only thing that can
// prevent the request is the backend — a claude agent's id must not be sent to
// the opencode service.
func TestStopAgentDoesNotInterruptANonOpencodeAgent(t *testing.T) {
	h, s := mustHandler(t)
	svc := &stopInterruptService{}
	stubStopInterruptService(t, svc)

	stopInterruptRow(t, s, "agent-stop-claude", "claude", "ses_not_opencode", los38sDeadPID(t))

	result := stopInterruptResult(t, h, "agent-stop-claude")

	if calls := svc.interruptCalls(); len(calls) != 0 {
		t.Errorf("interrupt calls = %v, want none for a claude agent", calls)
	}
	if _, ok := result["session_interrupted"]; ok {
		t.Errorf("session_interrupted present for a claude agent: %v", result)
	}
}

// TestStopAgentInterruptsChildSessions: the service interrupts one session, not
// its tree (packages/core/src/tool/plugin/session-interrupt.ts:28-35 walks the
// children explicitly). A parent stop that leaves its subagents running is the
// same defect one level down.
func TestStopAgentInterruptsChildSessions(t *testing.T) {
	h, s := mustHandler(t)
	svc := &stopInterruptService{children: map[string][]string{
		"ses_parent_tree": {"ses_child_tree"},
	}}
	stubStopInterruptService(t, svc)

	stopInterruptRow(t, s, "agent-stop-tree", "opencode", "ses_parent_tree", los38sDeadPID(t))

	stopInterruptResult(t, h, "agent-stop-tree")

	calls := svc.interruptCalls()
	if len(calls) != 2 || calls[0] != "ses_parent_tree" || calls[1] != "ses_child_tree" {
		t.Errorf("interrupt calls = %v, want the parent then its child", calls)
	}
}

// TestStopAgentNamesAnInterruptThatDidNotRestTheSession: a confirmed interrupt
// plus a turn afterwards means the work continues elsewhere. That is exactly the
// state the operator must not be told is "stopped".
func TestStopAgentNamesAnInterruptThatDidNotRestTheSession(t *testing.T) {
	h, s := mustHandler(t)
	svc := &stopInterruptService{activeTurn: true}
	stubStopInterruptService(t, svc)

	stopInterruptRow(t, s, "agent-stop-busy", "opencode", "ses_busy", los38sDeadPID(t))

	result := stopInterruptResult(t, h, "agent-stop-busy")

	if result["session_interrupted"] != true {
		t.Errorf("session_interrupted = %v, want true: %v", result["session_interrupted"], result)
	}
	if result["session_active"] != "yes" {
		t.Fatalf("session_active = %v, want yes for a turn after the stop: %v", result["session_active"], result)
	}
	residual, _ := result["residual"].(string)
	if !strings.Contains(residual, "interrupt") || !strings.Contains(residual, "turn") {
		t.Errorf("residual = %q, want it to name the confirmed interrupt and the later turn", residual)
	}
}

// TestStopAllAgentsInterruptsEveryOpencodeSession: the bulk teardown has the
// same contract as the single stop — otherwise a project-wide stop leaves every
// opencode session working.
func TestStopAllAgentsInterruptsEveryOpencodeSession(t *testing.T) {
	h, s := mustHandler(t)
	svc := &stopInterruptService{}
	stubStopInterruptService(t, svc)

	dead := los38sDeadPID(t)
	stopInterruptRow(t, s, "agent-stopall-opencode", "opencode", "ses_stopall", dead)
	stopInterruptRow(t, s, "agent-stopall-claude", "claude", "", dead)

	resp := h.Handle(Request{Method: "stop_all_agents", Params: map[string]any{"project": "stop-interrupt-project"}})
	if resp.Error != "" {
		t.Fatalf("stop_all_agents: %s", resp.Error)
	}
	var result struct {
		Stopped int `json:"stopped"`
		Agents  []struct {
			AgentID            string `json:"agent_id"`
			SessionInterrupted any    `json:"session_interrupted"`
		} `json:"agents"`
	}
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("decode stop_all_agents result %s: %v", resp.Result, err)
	}

	if calls := svc.interruptCalls(); len(calls) != 1 || calls[0] != "ses_stopall" {
		t.Errorf("interrupt calls = %v, want only the opencode session", calls)
	}
	var found bool
	for _, a := range result.Agents {
		if a.AgentID == "agent-stopall-opencode" {
			found = true
			if a.SessionInterrupted != true {
				t.Errorf("session_interrupted = %v for the opencode agent, want true", a.SessionInterrupted)
			}
		}
	}
	if !found {
		t.Errorf("the opencode agent is missing from the report: %s", resp.Result)
	}
}

// TestStopAllAgentsInterruptsDormantRows: stop_all closes only live rows, but a
// crashed row's session can still be working — the case handleStopAgent's dormant
// branch exists for. A project-wide teardown must not leave it behind.
func TestStopAllAgentsInterruptsDormantRows(t *testing.T) {
	h, s := mustHandler(t)
	svc := &stopInterruptService{}
	stubStopInterruptService(t, svc)

	dead := los38sDeadPID(t)
	if err := s.AgentCreate(storage.Agent{
		ID:                "agent-stopall-crashed",
		Project:           "stop-interrupt-project",
		Section:           "yesloop-agent-stopall-crashed",
		SessionID:         "sess-agent-stopall-crashed",
		Status:            "crashed",
		Backend:           "opencode",
		OpencodeSessionID: "ses_crashed_row",
		PID:               dead,
		CreatedAt:         time.Now().Format(time.RFC3339),
	}); err != nil {
		t.Fatalf("AgentCreate(crashed): %v", err)
	}

	resp := h.Handle(Request{Method: "stop_all_agents", Params: map[string]any{"project": "stop-interrupt-project"}})
	if resp.Error != "" {
		t.Fatalf("stop_all_agents: %s", resp.Error)
	}

	if calls := svc.interruptCalls(); len(calls) != 1 || calls[0] != "ses_crashed_row" {
		t.Errorf("interrupt calls = %v, want the dormant row's session", calls)
	}
	if a, err := s.AgentGet("agent-stopall-crashed"); err != nil || a == nil || a.Status != "crashed" {
		t.Errorf("crashed row = %+v, want it left open by stop_all", a)
	}
}

// TestCascadeInterruptsChildAgentSessions: stopping an orchestrator closes its
// child rows (YM-66). The child's opencode session lives in the same server and
// has to be interrupted too, or the closed row is again the only artifact.
func TestCascadeInterruptsChildAgentSessions(t *testing.T) {
	h, s := mustHandler(t)
	svc := &stopInterruptService{}
	stubStopInterruptService(t, svc)
	now := time.Now().Format(time.RFC3339)

	if err := s.AgentCreate(storage.Agent{
		ID: "cascade-stop-parent", SessionID: "sess-cascade-stop-parent",
		Project: "stop-interrupt-project", Section: "parent", Status: "running",
		PID: los38sDeadPID(t), Backend: "claude", CreatedAt: now,
	}); err != nil {
		t.Fatalf("AgentCreate(parent): %v", err)
	}
	if err := s.AgentCreate(storage.Agent{
		ID: "cascade-stop-child", SessionID: "sess-cascade-stop-child",
		Project: "stop-interrupt-project", Section: "child", Status: "running",
		PID: los38sDeadPID(t), Backend: "opencode",
		OpencodeSessionID: "ses_cascade_child",
		CallerSession:     "sess-cascade-stop-parent", CreatedAt: now,
	}); err != nil {
		t.Fatalf("AgentCreate(child): %v", err)
	}

	stopInterruptResult(t, h, "cascade-stop-parent")

	if calls := svc.interruptCalls(); len(calls) != 1 || calls[0] != "ses_cascade_child" {
		t.Errorf("interrupt calls = %v, want the cascaded child's session", calls)
	}
	if a, err := s.AgentGet("cascade-stop-child"); err != nil || a == nil || a.Status != "stopped" {
		t.Errorf("child row = %+v, want it closed by the cascade", a)
	}
}

// TestStopAgentDoesNotReportItsOwnInterruptAsContinuingWork: interrupting a
// working session settles the running turn as failed with error.type "aborted"
// (step.ts:67,280 -> message-updater.ts:287-290). That settlement lands after the
// stop decision, so a naive "a turn completed after the stop" reads it as work
// that continued — on every single stop of a busy agent, which destroys the
// signal. The interrupt's own aftermath is not a residual.
func TestStopAgentDoesNotReportItsOwnInterruptAsContinuingWork(t *testing.T) {
	h, s := mustHandler(t)
	svc := &stopInterruptService{abortedTurn: true}
	stubStopInterruptService(t, svc)

	stopInterruptRow(t, s, "agent-stop-abort", "opencode", "ses_abort", los38sDeadPID(t))

	result := stopInterruptResult(t, h, "agent-stop-abort")

	if result["session_interrupted"] != true {
		t.Fatalf("session_interrupted = %v, want true: %v", result["session_interrupted"], result)
	}
	if got := result["session_active"]; got != "no" {
		t.Errorf("session_active = %v, want no: the only turn after the stop is the interrupt's own settlement", got)
	}
	if residual, ok := result["residual"]; ok {
		t.Errorf("residual = %v, want none for the stop's own aborted settlement", residual)
	}
}

// TestStopAgentRecordsAFailedInterruptInTheRow: the heartbeat stops agents with
// _verify:false and reads only resp.Error, so a failed interrupt that lives only
// in the response is invisible. The row has to carry it.
func TestStopAgentRecordsAFailedInterruptInTheRow(t *testing.T) {
	h, s := mustHandler(t)
	svc := &stopInterruptService{failInterrupt: true}
	stubStopInterruptService(t, svc)

	stopInterruptRow(t, s, "agent-stop-record", "opencode", "ses_record", los38sDeadPID(t))

	stopInterruptResult(t, h, "agent-stop-record")

	a, err := s.AgentGet("agent-stop-record")
	if err != nil || a == nil {
		t.Fatalf("AgentGet: %v", err)
	}
	if !strings.Contains(strings.ToLower(a.Progress), "interrupt") {
		t.Errorf("row progress = %q, want it to name the failed session interrupt", a.Progress)
	}
}

// TestStopInterruptSurvivesWithoutAService: a v1-only install has no v2 service
// registration at all. There is nothing to interrupt there, so the stop must not
// spend a request and must not record a failure — a permanent false alarm in
// every opencode row's progress would be worse than silence.
func TestStopInterruptSurvivesWithoutAService(t *testing.T) {
	h, s := mustHandler(t)
	isolateHome(t) // no ~/.local/state/opencode/service*.json
	prev := opencodeV2Service
	opencodeV2Service = func() *opencode.Client { return nil }
	t.Cleanup(func() { opencodeV2Service = prev })

	stopInterruptRow(t, s, "agent-stop-nosvc", "opencode", "ses_nosvc", los38sDeadPID(t))

	result := stopInterruptResult(t, h, "agent-stop-nosvc")

	if result["status"] != "stopped" {
		t.Fatalf("status = %v, want stopped without a service: %v", result["status"], result)
	}
	if _, ok := result["session_interrupted"]; ok {
		t.Errorf("session_interrupted present on a v1-only install: %v", result["session_interrupted"])
	}
	a, err := s.AgentGet("agent-stop-nosvc")
	if err != nil || a == nil {
		t.Fatalf("AgentGet: %v", err)
	}
	if strings.Contains(strings.ToLower(a.Progress), "interrupt") {
		t.Errorf("row progress = %q, want no interrupt note on a v1-only install", a.Progress)
	}
}

// TestStopInterruptReportsARegisteredButDeadService: registrations exist, so the
// install does have a v2 service configured — it just does not answer. That is a
// real gap and must be reported, unlike the v1-only case above.
func TestStopInterruptReportsARegisteredButDeadService(t *testing.T) {
	h, s := mustHandler(t)
	home := isolateHome(t)
	regDir := filepath.Join(home, ".local", "state", "opencode")
	if err := os.MkdirAll(regDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(regDir, "service.json"),
		[]byte(`{"id":"dead","version":"2.0.0","url":"http://127.0.0.1:1","pid":1,"password":"p"}`), 0o600); err != nil {
		t.Fatalf("write registration: %v", err)
	}
	prev := opencodeV2Service
	opencodeV2Service = func() *opencode.Client { return nil }
	t.Cleanup(func() { opencodeV2Service = prev })

	stopInterruptRow(t, s, "agent-stop-dead", "opencode", "ses_dead_svc", los38sDeadPID(t))

	result := stopInterruptResult(t, h, "agent-stop-dead")

	msg, ok := result["session_interrupted"].(string)
	if !ok || !strings.HasPrefix(msg, "error:") {
		t.Errorf("session_interrupted = %v, want an \"error: ...\" string for a registered service that does not answer", result["session_interrupted"])
	}
}

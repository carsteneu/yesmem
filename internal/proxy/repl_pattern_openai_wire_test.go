package proxy

import (
	"encoding/json"
	"io"
	"log"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/carsteneu/yesmem/internal/config"
)

// opencode's default provider speaks /v1/chat/completions, where a tool call is
// an entry in tool_calls with a JSON-string argument blob instead of a tool_use
// content block. Both wires are normalised into the same internal shape by
// translateOpenAIToAnthropic, so the recorder and its hint need a call site on
// the OpenAI-parity pipeline — not a second extractor. Until 10.12.2026 that
// pipeline called neither, which is why a deployed gateway session recorded
// nothing (#134494). These tests pin both call sites and the equality that
// proves the dialect layer did not fork.

const openaiWireShellCmd = `sqlite3 ~/.claude/yesmem/caps.db 'SELECT * FROM cap_reddit__posts'`

// openaiWireDaemon is the daemon behind the OpenAI-wire pipeline tests. It is a
// real Unix socket, because queryDaemon speaks the daemon protocol and the
// question here is which RPCs the pipeline actually makes, not whether a stub
// was called.
func openaiWireDaemon(t *testing.T, respond func(method string) json.RawMessage) (string, func() []mockDaemonCall) {
	t.Helper()
	dir := t.TempDir()
	ln, err := net.Listen("unix", filepath.Join(dir, "daemon.sock"))
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	var mu sync.Mutex
	var calls []mockDaemonCall
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				var req struct {
					Method string         `json:"method"`
					Params map[string]any `json:"params"`
				}
				if err := json.NewDecoder(c).Decode(&req); err != nil {
					return
				}
				mu.Lock()
				calls = append(calls, mockDaemonCall{req.Method, req.Params})
				mu.Unlock()
				out := respond(req.Method)
				if out == nil {
					out = json.RawMessage(`{}`)
				}
				_ = json.NewEncoder(c).Encode(map[string]json.RawMessage{"result": out})
			}(conn)
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		<-done
	})
	return dir, func() []mockDaemonCall {
		mu.Lock()
		defer mu.Unlock()
		return append([]mockDaemonCall(nil), calls...)
	}
}

func openaiWireServer(dataDir string) *Server {
	return &Server{
		cfg: Config{
			DataDir:               dataDir,
			TokenThreshold:        200000,
			TokenMinimumThreshold: 80000,
			SawtoothEnabled:       false,
			SkillEvalInject:       "false",
			FeatureDefaults:       &config.FeatureGates{LoopWarning: false, Timestamps: false},
		},
		logger:         log.New(io.Discard, "", 0),
		loopStates:     map[string]*LoopState{},
		timestampStore: NewTimestampStore(),
	}
}

func openaiToolTurn(id, toolName, arguments string) OpenAIMessage {
	return OpenAIMessage{
		Role: "assistant",
		ToolCalls: []OpenAIToolCall{
			{ID: id, Type: "function", Function: OpenAIFunctionCall{Name: toolName, Arguments: arguments}},
		},
	}
}

// openaiWireRequest is one full round on the Anthropic side of the OpenAI
// adapter: a working directory in the system prompt (that is the key the
// records are written under), two earlier shell turns and the newest one under
// test. The turn count stays above the briefing gate so no briefing stage runs.
func openaiWireTurn(tail OpenAIMessage, tailID string) OpenAIChatRequest {
	msgs := []OpenAIMessage{
		{Role: "system", Content: "Primary working directory: /home/tester/proj"},
		{Role: "user", Content: "start"},
		openaiToolTurn("call_old_1", "bash", `{"command":"sqlite3 old.db 'SELECT 1'"}`),
		{Role: "tool", ToolCallID: "call_old_1", Content: "1"},
		{Role: "user", Content: "next"},
		openaiToolTurn("call_old_2", "bash", `{"command":"sqlite3 older.db 'SELECT 2'"}`),
		{Role: "tool", ToolCallID: "call_old_2", Content: "2"},
		{Role: "user", Content: "and now"},
		tail,
	}
	if tailID != "" {
		msgs = append(msgs, OpenAIMessage{Role: "tool", ToolCallID: tailID, Content: "ok"})
	}
	return OpenAIChatRequest{Model: "glm-5.2", Messages: msgs}
}

func openaiWireRecordCalls(calls []mockDaemonCall) []mockDaemonCall {
	var out []mockDaemonCall
	for _, c := range calls {
		if c.method == "record_repl_pattern" {
			out = append(out, c)
		}
	}
	return out
}

func countMethod(calls []mockDaemonCall, method string) int {
	n := 0
	for _, c := range calls {
		if c.method == method {
			n++
		}
	}
	return n
}

// messageText joins every text a message carries, string content or text blocks.
func messageText(m any) string {
	msg, _ := m.(map[string]any)
	if msg == nil {
		return ""
	}
	switch c := msg["content"].(type) {
	case string:
		return c
	case []any:
		var parts []string
		for _, b := range c {
			bm, _ := b.(map[string]any)
			if bm == nil || bm["type"] != "text" {
				continue
			}
			if s, ok := bm["text"].(string); ok {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

// Acceptance point 1: the same command reaches the same shape hash on both
// wires. This is the test that says the dialect layer is a normalisation and not
// a second, divergent implementation — if the OpenAI path ever grows its own
// normalisation, the two hashes drift apart here first.
func TestOpenAIWireShellCallHashesLikeTheAnthropicWire(t *testing.T) {
	anth := &mockDaemon{}
	detectReplPatternSuggestion(
		[]any{makeAssistantTool("bash", map[string]any{"command": openaiWireShellCmd})},
		"/home/tester/proj", anth.query)

	oai := &mockDaemon{}
	translated, err := translateOpenAIToAnthropic(OpenAIChatRequest{Messages: []OpenAIMessage{
		openaiToolTurn("call_1", "bash", `{"command":"sqlite3 ~/.claude/yesmem/caps.db 'SELECT * FROM cap_reddit__posts'"}`),
	}})
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	msgs, _ := translated["messages"].([]any)
	detectReplPatternSuggestion(msgs, "/home/tester/proj", oai.query)

	if len(anth.calls) != 1 || len(oai.calls) != 1 {
		t.Fatalf("record calls: anthropic=%d openai=%d, want 1/1", len(anth.calls), len(oai.calls))
	}
	anthParams, oaiParams := anth.calls[0].params, oai.calls[0].params
	if anthParams["shape_hash"] != oaiParams["shape_hash"] {
		t.Errorf("shape hash differs across wires: anthropic=%v openai=%v",
			anthParams["shape_hash"], oaiParams["shape_hash"])
	}
	if want := ShellCommandHash(openaiWireShellCmd); oaiParams["shape_hash"] != want {
		t.Errorf("openai shape_hash = %v, want %v", oaiParams["shape_hash"], want)
	}
	if anthParams["example"] != oaiParams["example"] {
		t.Errorf("example differs across wires:\n anthropic=%v\n openai=%v", anthParams["example"], oaiParams["example"])
	}
	if oaiParams["matched_cap"] != "reddit" {
		t.Errorf("matched_cap = %v, want reddit", oaiParams["matched_cap"])
	}
}

// Acceptance point 3: Code Mode keeps being shaped by its tool-call sequence on
// this wire. The execute tool arrives as a function named "execute" whose
// arguments carry the script, and the sequence — not the JavaScript — is the
// shape.
func TestOpenAIWireCodeModeKeepsTheToolSequenceShape(t *testing.T) {
	code := `const hits = await tools.yesmem.hybrid_search({query: "q"});
await tools.yesmem.get_learnings({id: hits[0].id});`
	args, err := json.Marshal(map[string]string{"code": code})
	if err != nil {
		t.Fatalf("marshal arguments: %v", err)
	}
	translated, err := translateOpenAIToAnthropic(OpenAIChatRequest{Messages: []OpenAIMessage{
		openaiToolTurn("call_exec", "execute", string(args)),
	}})
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	m := &mockDaemon{}
	msgs, _ := translated["messages"].([]any)
	detectReplPatternSuggestion(msgs, "/home/tester/proj", m.query)

	if len(m.calls) != 1 {
		t.Fatalf("record calls = %d, want 1", len(m.calls))
	}
	want := "tools.yesmem.hybrid_search -> tools.yesmem.get_learnings"
	if got := m.calls[0].params["example"]; got != want {
		t.Errorf("example = %v, want the tool sequence %q", got, want)
	}
	if got, wantHash := m.calls[0].params["shape_hash"], ShellCommandHash(want); got != wantHash {
		t.Errorf("shape_hash = %v, want %v", got, wantHash)
	}
}

// Acceptance point 2: arguments is a JSON string that can arrive truncated or
// broken. The recorder must not panic and must not invent a shape from the raw
// blob — a string-matched arguments field would record garbage here.
func TestOpenAIWireMalformedArgumentsRecordNothing(t *testing.T) {
	for _, args := range []string{
		`{"command":"sqlite3 caps.db 'SELECT 1'"`,
		`not json at all`,
		`{"command": }`,
		``,
	} {
		translated, err := translateOpenAIToAnthropic(OpenAIChatRequest{Messages: []OpenAIMessage{
			openaiToolTurn("call_bad", "bash", args),
		}})
		if err != nil {
			t.Fatalf("translate(%q): %v", args, err)
		}
		m := &mockDaemon{}
		msgs, _ := translated["messages"].([]any)
		detectReplPatternSuggestion(msgs, "/home/tester/proj", m.query)
		if len(m.calls) != 0 {
			t.Errorf("arguments %q recorded %d shape(s), want none: %+v", args, len(m.calls), m.calls)
		}
	}
}

// Acceptance point 4, first half: the OpenAI pipeline records the newest turn —
// exactly once, with the shell command's shape, under the request's project —
// and does not re-record the historical turns it also carried.
func TestOpenAIWirePipelineRecordsTheNewestShellTurnOnce(t *testing.T) {
	dir, calls := openaiWireDaemon(t, func(method string) json.RawMessage {
		if method == "get_active_caps" {
			return json.RawMessage(capsBuildGlobalCaps)
		}
		return nil
	})
	s := openaiWireServer(dir)

	anthReq, err := translateOpenAIToAnthropic(openaiWireTurn(openaiToolTurn("call_new", "bash",
		`{"command":"sqlite3 ~/.claude/yesmem/caps.db 'SELECT * FROM cap_reddit__posts'"}`), "call_new"))
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	ctx := s.prepareOpenAIRequestContext(anthReq, 1, "", "ses_wire_recorder", "opencode/1.2.3", nil)
	s.runOpenAIParityPipeline(anthReq, &ctx)

	records := openaiWireRecordCalls(calls())
	if len(records) != 1 {
		t.Fatalf("record_repl_pattern calls = %d, want exactly 1 (one per newest turn): %+v", len(records), records)
	}
	p := records[0].params
	if want := ShellCommandHash(openaiWireShellCmd); p["shape_hash"] != want {
		t.Errorf("shape_hash = %v, want the shell command's shape %v", p["shape_hash"], want)
	}
	if p["project"] != "/home/tester/proj" {
		t.Errorf("project = %v, want the request's working directory", p["project"])
	}
}

// Acceptance point 4, second half: the activity gate stays authoritative. A turn
// that ran no shell and no Code Mode writes nothing, even on this wire.
func TestOpenAIWirePipelineSkipsRecordingWithoutShellWork(t *testing.T) {
	dir, calls := openaiWireDaemon(t, func(method string) json.RawMessage {
		if method == "get_active_caps" {
			return json.RawMessage(capsBuildGlobalCaps)
		}
		return nil
	})
	s := openaiWireServer(dir)

	anthReq, err := translateOpenAIToAnthropic(openaiWireTurn(OpenAIMessage{Role: "assistant", Content: "just prose"}, ""))
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	ctx := s.prepareOpenAIRequestContext(anthReq, 1, "", "ses_wire_no_work", "opencode/1.2.3", nil)
	s.runOpenAIParityPipeline(anthReq, &ctx)

	if records := openaiWireRecordCalls(calls()); len(records) != 0 {
		t.Fatalf("a turn without shell work recorded %d shape(s): %+v", len(records), records)
	}
}

// Acceptance point 5: the hint mutates only the last message on this wire too —
// the mirror of TestCapsBuildHint_MutatesOnlyTheLastMessage, driven through the
// real pipeline instead of the Anthropic stage.
func TestOpenAIWirePipelineHintTouchesOnlyTheLastMessage(t *testing.T) {
	dir, calls := openaiWireDaemon(t, func(method string) json.RawMessage {
		switch method {
		case "get_active_caps":
			return json.RawMessage(capsBuildGlobalCaps)
		case "get_repl_pattern_suggestion":
			return json.RawMessage(capsBuildUnmatchedPattern())
		}
		return nil
	})
	s := openaiWireServer(dir)

	anthReq, err := translateOpenAIToAnthropic(openaiWireTurn(openaiToolTurn("call_new", "bash",
		`{"command":"sqlite3 ~/.claude/yesmem/caps.db 'SELECT * FROM cap_reddit__posts'"}`), "call_new"))
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	ctx := s.prepareOpenAIRequestContext(anthReq, 1, "", "ses_wire_hint", "opencode/1.2.3", nil)
	s.runOpenAIParityPipeline(anthReq, &ctx)

	if n := countMethod(calls(), "get_repl_pattern_suggestion"); n != 1 {
		t.Fatalf("the hint asked the daemon %d time(s), want 1", n)
	}
	msgs, _ := anthReq["messages"].([]any)
	if len(msgs) == 0 {
		t.Fatal("no messages after the pipeline")
	}
	last := len(msgs) - 1
	// "wiederholt sich" opens the build-a-cap hint; the capability catalog in the
	// system block names save_cap on its own and would match a save_cap marker.
	const marker = "wiederholt sich"
	for i, m := range msgs {
		if strings.Contains(messageText(m), marker) && i != last {
			t.Errorf("the hint landed in message %d, not in the last one: %q", i, messageText(m))
		}
	}
	if !strings.Contains(messageText(msgs[last]), marker) {
		t.Fatalf("no hint in the last message: %q", messageText(msgs[last]))
	}
	// Everything before the last message is the cached prefix and must be itself.
	var earlier []string
	for _, m := range msgs[:last] {
		mm, _ := m.(map[string]any)
		if mm == nil || mm["role"] != "user" {
			continue
		}
		if s, ok := mm["content"].(string); ok && s != "" {
			earlier = append(earlier, s)
		}
	}
	if want := []string{"start", "next", "and now"}; strings.Join(earlier, "|") != strings.Join(want, "|") {
		t.Errorf("the user turns before the hint = %v, want %v — the cached prefix moved", earlier, want)
	}
}

// Retry detection works on this wire: ctx.Retry used to be read from a single
// global fingerprint slot that only handleMessages marked, so every OpenAI
// request looked fresh and a retried turn recorded its shape a second time.
// The slot is now per thread (ops.go's isRetryFor), and this test drives the
// real path twice with one body — the second run must not record.
func TestOpenAIWireRetryDetectionRecordsARetriedTurnOnce(t *testing.T) {
	dir, calls := openaiWireDaemon(t, func(method string) json.RawMessage {
		if method == "get_active_caps" {
			return json.RawMessage(capsBuildGlobalCaps)
		}
		return nil
	})
	s := openaiWireServer(dir)
	body := openaiWireTurn(openaiToolTurn("call_new", "bash",
		`{"command":"sqlite3 ~/.claude/yesmem/caps.db 'SELECT * FROM cap_reddit__posts'"}`), "call_new")

	for attempt := 0; attempt < 2; attempt++ {
		anthReq, err := translateOpenAIToAnthropic(body)
		if err != nil {
			t.Fatalf("translate: %v", err)
		}
		ctx := s.prepareOpenAIRequestContext(anthReq, attempt+1, "", "ses_wire_retry_e2e", "opencode/1.2.3", nil)
		s.runOpenAIParityPipeline(anthReq, &ctx)
		if attempt == 1 && !ctx.Retry {
			t.Fatal("the second identical request was not recognised as a retry")
		}
	}

	if records := openaiWireRecordCalls(calls()); len(records) != 1 {
		t.Fatalf("record_repl_pattern calls = %d, want 1: a retried turn inflated the shape count", len(records))
	}
}

// The slot is keyed by thread, not global: one proxy serves several sessions on
// this wire, and a global slot would let one session's request mark another's
// identical body as a retry — which would silently skip that session's recording.
func TestOpenAIWireRetryDetectionIsPerThread(t *testing.T) {
	dir, calls := openaiWireDaemon(t, func(method string) json.RawMessage {
		if method == "get_active_caps" {
			return json.RawMessage(capsBuildGlobalCaps)
		}
		return nil
	})
	s := openaiWireServer(dir)
	body := openaiWireTurn(openaiToolTurn("call_new", "bash",
		`{"command":"sqlite3 ~/.claude/yesmem/caps.db 'SELECT * FROM cap_reddit__posts'"}`), "call_new")

	for _, session := range []string{"ses_wire_a", "ses_wire_b"} {
		anthReq, err := translateOpenAIToAnthropic(body)
		if err != nil {
			t.Fatalf("translate: %v", err)
		}
		ctx := s.prepareOpenAIRequestContext(anthReq, 1, "", session, "opencode/1.2.3", nil)
		s.runOpenAIParityPipeline(anthReq, &ctx)
		if ctx.Retry {
			t.Errorf("session %s was told its first request is a retry of another session's", session)
		}
	}

	if records := openaiWireRecordCalls(calls()); len(records) != 2 {
		t.Fatalf("record_repl_pattern calls = %d, want 2 — one per session, neither skipped", len(records))
	}
}

// The Anthropic path returns for a subagent long before it reaches the hint
// stage (proxy.go:1676 vs :2183), and the suggestion query spends the row's
// suggested_at — so a subagent must not ask. Recording stays subagent-inclusive
// on both wires: proxy.go's recorder call sits before its subagent return.
func TestOpenAIWirePipelineSubagentGetsNoHintButRecordsTheShape(t *testing.T) {
	dir, calls := openaiWireDaemon(t, func(method string) json.RawMessage {
		switch method {
		case "get_active_caps":
			return json.RawMessage(capsBuildGlobalCaps)
		case "get_repl_pattern_suggestion":
			return json.RawMessage(capsBuildUnmatchedPattern())
		}
		return nil
	})
	s := openaiWireServer(dir)

	anthReq, err := translateOpenAIToAnthropic(openaiWireTurn(openaiToolTurn("call_new", "bash",
		`{"command":"sqlite3 ~/.claude/yesmem/caps.db 'SELECT * FROM cap_reddit__posts'"}`), "call_new"))
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	ctx := s.prepareOpenAIRequestContext(anthReq, 1, "", "ses_wire_subagent", "opencode/1.2.3", nil)
	ctx.Subagent = true
	s.runOpenAIParityPipeline(anthReq, &ctx)

	if n := countMethod(calls(), "get_repl_pattern_suggestion"); n != 0 {
		t.Errorf("a subagent asked for a suggestion %d time(s) and spent the main session's slot", n)
	}
	if records := openaiWireRecordCalls(calls()); len(records) != 1 {
		t.Errorf("record_repl_pattern calls = %d, want 1 — recording is subagent-inclusive on both wires", len(records))
	}
}

// Both wires record before they suggest (proxy.go:1562 for the Anthropic one), so
// a shape that crosses the threshold in this very turn can be proposed in this
// turn instead of the next.
func TestOpenAIWireRecordsBeforeItSuggests(t *testing.T) {
	dir, calls := openaiWireDaemon(t, func(method string) json.RawMessage {
		switch method {
		case "get_active_caps":
			return json.RawMessage(capsBuildGlobalCaps)
		case "get_repl_pattern_suggestion":
			return json.RawMessage(capsBuildUnmatchedPattern())
		}
		return nil
	})
	s := openaiWireServer(dir)

	anthReq, err := translateOpenAIToAnthropic(openaiWireTurn(openaiToolTurn("call_new", "bash",
		`{"command":"sqlite3 ~/.claude/yesmem/caps.db 'SELECT * FROM cap_reddit__posts'"}`), "call_new"))
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	ctx := s.prepareOpenAIRequestContext(anthReq, 1, "", "ses_wire_order", "opencode/1.2.3", nil)
	s.runOpenAIParityPipeline(anthReq, &ctx)

	recordAt, suggestAt := -1, -1
	for i, c := range calls() {
		switch c.method {
		case "record_repl_pattern":
			recordAt = i
		case "get_repl_pattern_suggestion":
			suggestAt = i
		}
	}
	if recordAt < 0 || suggestAt < 0 {
		t.Fatalf("record=%d suggest=%d, want both", recordAt, suggestAt)
	}
	if recordAt > suggestAt {
		t.Errorf("the record ran after the suggestion (record=%d, suggest=%d): the threshold crossed in this turn would be proposed one turn late", recordAt, suggestAt)
	}
}

// The hint is appended to the last *internal* user message. On a tool
// continuation that message is the tool_result container, and the reverse
// translation merges its text into the first role:"tool" message
// (openai_reverse.go's "merge user text into first tool message", which keeps
// tool_call→tool adjacency for DeepSeek). So on this wire the hint reaches the
// model as part of the tool output, not as a trailing user turn.
//
// This test pins that fact rather than blessing it: the merge is the shared
// channel every tail inject on this path already uses (timestamps, rules, docs
// hint, channel mail all arrive the same way), and the only fix in reach —
// skipping the hint on tool-continuation turns — would silence it on nearly
// every opencode turn, i.e. remove the feature this branch adds (security
// review, 10.12.2026). Nothing structural is forgeable: the recorded example is
// sanitized at render (shapeExampleText), so it cannot close the reminder or
// start a line.
func TestOpenAIWireHintSurvivesTheReverseTranslation(t *testing.T) {
	dir, _ := openaiWireDaemon(t, func(method string) json.RawMessage {
		switch method {
		case "get_active_caps":
			return json.RawMessage(capsBuildGlobalCaps)
		case "get_repl_pattern_suggestion":
			return json.RawMessage(capsBuildUnmatchedPattern())
		}
		return nil
	})
	s := openaiWireServer(dir)

	anthReq, err := translateOpenAIToAnthropic(openaiWireTurn(openaiToolTurn("call_new", "bash",
		`{"command":"sqlite3 ~/.claude/yesmem/caps.db 'SELECT * FROM cap_reddit__posts'"}`), "call_new"))
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	ctx := s.prepareOpenAIRequestContext(anthReq, 1, "", "ses_wire_reverse", "opencode/1.2.3", nil)
	s.runOpenAIParityPipeline(anthReq, &ctx)

	outReq, err := translateAnthropicToOpenAI(anthReq)
	if err != nil {
		t.Fatalf("reverse: %v", err)
	}
	msgs, _ := outReq["messages"].([]any)
	if len(msgs) == 0 {
		t.Fatal("no messages after the reverse translation")
	}

	const marker = "wiederholt sich"
	hits := 0
	for _, m := range msgs {
		if strings.Contains(messageText(m), marker) {
			hits++
		}
	}
	if hits != 1 {
		t.Fatalf("the hint reached %d messages on the outbound wire, want 1", hits)
	}
	last, _ := msgs[len(msgs)-1].(map[string]any)
	if last["role"] != "tool" {
		t.Errorf("last outbound message role = %v, want tool — the merge moved", last["role"])
	}
	if !strings.Contains(messageText(last), marker) {
		t.Errorf("the hint is not in the last outbound message: %q", messageText(last))
	}
}
// A workspace whose active set is empty is exactly where "build a cap" is the
// answer, so the hint must not wait for a non-empty catalog. The suggestion
// scope is unmatched_only, and that filter is `matched_cap = ''` over the
// recorded column (storage/repl_patterns.go:151), so it excludes every row a
// live cap covers whether or not the active set travels with the query.
func TestOpenAIWirePipelineHintsInAWorkspaceWithoutCaps(t *testing.T) {
	dir, calls := openaiWireDaemon(t, func(method string) json.RawMessage {
		switch method {
		case "get_active_caps":
			return json.RawMessage(`[]`)
		case "get_repl_pattern_suggestion":
			return json.RawMessage(capsBuildUnmatchedPattern())
		}
		return nil
	})
	s := openaiWireServer(dir)

	anthReq, err := translateOpenAIToAnthropic(openaiWireTurn(openaiToolTurn("call_new", "bash",
		`{"command":"sqlite3 ~/.claude/yesmem/caps.db 'SELECT * FROM cap_reddit__posts'"}`), "call_new"))
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	ctx := s.prepareOpenAIRequestContext(anthReq, 1, "", "ses_wire_no_caps", "opencode/1.2.3", nil)
	s.runOpenAIParityPipeline(anthReq, &ctx)

	if n := countMethod(calls(), "get_repl_pattern_suggestion"); n != 1 {
		t.Fatalf("the hint asked the daemon %d time(s) in a cap-less workspace, want 1", n)
	}
	msgs, _ := anthReq["messages"].([]any)
	if len(msgs) == 0 || !strings.Contains(messageText(msgs[len(msgs)-1]), "wiederholt sich") {
		t.Errorf("no build-a-cap hint in the last message: %q", messageText(msgs[len(msgs)-1]))
	}
}

// The hint travels with the caps the catalog stage fetched and asks for
// unmatched rows only, so a session never gets a cap-proposal for a shape an
// active cap already covers.
func TestOpenAIWirePipelineHintCarriesTheActiveCaps(t *testing.T) {
	dir, calls := openaiWireDaemon(t, func(method string) json.RawMessage {
		switch method {
		case "get_active_caps":
			return json.RawMessage(capsBuildGlobalCaps)
		case "get_repl_pattern_suggestion":
			return json.RawMessage(capsBuildUnmatchedPattern())
		}
		return nil
	})
	s := openaiWireServer(dir)

	anthReq, err := translateOpenAIToAnthropic(openaiWireTurn(openaiToolTurn("call_new", "bash",
		`{"command":"sqlite3 ~/.claude/yesmem/caps.db 'SELECT * FROM cap_reddit__posts'"}`), "call_new"))
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	ctx := s.prepareOpenAIRequestContext(anthReq, 1, "", "ses_wire_active_caps", "opencode/1.2.3", nil)
	s.runOpenAIParityPipeline(anthReq, &ctx)

	var params map[string]any
	for _, c := range calls() {
		if c.method == "get_repl_pattern_suggestion" {
			params = c.params
		}
	}
	if params == nil {
		t.Fatal("the hint was never asked for")
	}
	if got, _ := params["unmatched_only"].(bool); !got {
		t.Errorf("opencode did not ask for unmatched_only: %+v", params)
	}
	caps, _ := params["active_caps"].([]any)
	if len(caps) == 0 || caps[0] != "reddit_fetch" {
		t.Errorf("active_caps = %v, want the session's own cap list [reddit_fetch]", params["active_caps"])
	}
	if params["project"] != "/home/tester/proj" {
		t.Errorf("project = %v, want the request's working directory", params["project"])
	}
}

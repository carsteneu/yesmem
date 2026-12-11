package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	mcplib "github.com/mark3labs/mcp-go/mcp"
)

// fakeCapsDaemon answers the two methods the caps server speaks and records what
// it was asked, so a test can state the wire shape a tool call produces.
type fakeCapsDaemon struct {
	mu      sync.Mutex
	catalog json.RawMessage
	results map[string]json.RawMessage
	errs    map[string]error
	calls   []struct {
		Method string
		Params map[string]any
	}
}

func (f *fakeCapsDaemon) Call(method string, params map[string]any) (json.RawMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, struct {
		Method string
		Params map[string]any
	}{Method: method, Params: params})
	if err, ok := f.errs[method]; ok {
		return nil, err
	}
	if raw, ok := f.results[method]; ok {
		return raw, nil
	}
	if method == "get_cap_catalog" {
		return f.catalog, nil
	}
	return json.RawMessage(`{}`), nil
}

func (f *fakeCapsDaemon) lastCall(method string) (map[string]any, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.calls) - 1; i >= 0; i-- {
		if f.calls[i].Method == method {
			return f.calls[i].Params, true
		}
	}
	return nil, false
}

// catalogJSON builds the daemon's answer: the project the rows were chosen for,
// plus the caps.
func catalogJSON(t *testing.T, project string, entries ...capsCatalogWire) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(capsCatalogAnswerWire{Project: project, Caps: entries})
	if err != nil {
		t.Fatalf("marshal catalog: %v", err)
	}
	return raw
}

func newCapsServerForTest(call daemonCall) *CapsServer {
	s := newCapsServer(call)
	s.refreshEvery = time.Hour
	return s
}

// TestBuildCapsToolsNames pins the naming rule the 64-character budget forces:
// a cap with one tool script is offered under the cap's own name, a cap with
// several under <cap>_<fn>.
func TestBuildCapsToolsNames(t *testing.T) {
	tools := buildCapsTools([]capsCatalogWire{
		{Name: "single", Description: "one tool", Scripts: []capsCatalogScriptWire{{Name: "single", Schema: `{"type":"object"}`}}},
		{Name: "multi", Description: "two tools", Scripts: []capsCatalogScriptWire{
			{Name: "fetch", Schema: `{"type":"object"}`},
			{Name: "store", Schema: `{"type":"object"}`},
		}},
	})

	got := map[string]capsTool{}
	for _, tool := range tools {
		got[tool.Name] = tool
	}
	if len(tools) != 3 {
		t.Fatalf("built %d tools, want 3: %+v", len(tools), tools)
	}
	if tool, ok := got["single"]; !ok || tool.Cap != "single" || tool.Script != "single" {
		t.Errorf("single-script cap must be offered under its own name, got %+v", tools)
	}
	for _, name := range []string{"multi_fetch", "multi_store"} {
		if _, ok := got[name]; !ok {
			t.Errorf("missing tool %q in %+v", name, tools)
		}
	}
	if !strings.Contains(got["multi_fetch"].Description, "two tools") || !strings.Contains(got["multi_fetch"].Description, "fetch") {
		t.Errorf("description must name the cap and the script, got %q", got["multi_fetch"].Description)
	}
}

// TestBuildCapsToolsSkipsScriptsWithoutName covers the fallback in the daemon: an
// empty fn resolves to the first tool script, so a tool with no script behind it
// must never exist.
func TestBuildCapsToolsSkipsScriptsWithoutName(t *testing.T) {
	tools := buildCapsTools([]capsCatalogWire{
		{Name: "nameless", Scripts: []capsCatalogScriptWire{{Name: ""}}},
	})
	if len(tools) != 0 {
		t.Errorf("a script without a name became a tool: %+v", tools)
	}
}

// TestBuildCapsToolsTruncatesDeterministically covers the hard budget: the
// Claude tool name carries the prefix mcp__yesmem_caps__ (18 characters), so the
// bare tool name may be 46 at most. Two long names that share their first 46
// characters must still end up distinct, and the same input must always produce
// the same names.
func TestBuildCapsToolsTruncatesDeterministically(t *testing.T) {
	longA := strings.Repeat("a", 40) + "_first"
	longB := strings.Repeat("a", 40) + "_second"
	catalog := []capsCatalogWire{
		{Name: longB, Scripts: []capsCatalogScriptWire{{Name: longB}}},
		{Name: longA, Scripts: []capsCatalogScriptWire{{Name: longA}}},
	}

	first := buildCapsTools(catalog)
	second := buildCapsTools([]capsCatalogWire{catalog[1], catalog[0]})

	if len(first) != 2 || len(second) != 2 {
		t.Fatalf("expected two tools each, got %d and %d", len(first), len(second))
	}
	if first[0].Name == first[1].Name {
		t.Errorf("truncation produced a collision: %q twice", first[0].Name)
	}
	for i := range first {
		if len(first[i].Name) > capsToolNameMax {
			t.Errorf("tool name %q is %d characters, budget is %d", first[i].Name, len(first[i].Name), capsToolNameMax)
		}
		if first[i].Name != second[i].Name {
			t.Errorf("name depends on input order: %q vs %q", first[i].Name, second[i].Name)
		}
	}
}

// TestBuildCapsToolsSanitizes keeps a tool name inside the alphabet MCP clients
// accept, whatever a legacy cap row holds.
func TestBuildCapsToolsSanitizes(t *testing.T) {
	tools := buildCapsTools([]capsCatalogWire{
		{Name: "Legacy.Cap", Scripts: []capsCatalogScriptWire{{Name: "Legacy.Cap"}}},
	})
	if len(tools) != 1 {
		t.Fatalf("expected one tool, got %+v", tools)
	}
	if name := tools[0].Name; strings.ContainsAny(name, ". ") || name != "Legacy_Cap" {
		t.Errorf("tool name %q is not sanitized", name)
	}
}

// TestCapsServerRefreshRegistersTools is the registration contract: the daemon's
// catalogue becomes one MCP tool per tool script, with the script's schema and
// the cap's description.
func TestCapsServerRefreshRegistersTools(t *testing.T) {
	daemon := &fakeCapsDaemon{catalog: catalogJSON(t, "",
		capsCatalogWire{Name: "catalog_demo", Description: "Demo cap", Scripts: []capsCatalogScriptWire{
			{Name: "catalog_demo", Schema: `{"type":"object","properties":{"q":{"type":"string"}},"required":["q"]}`},
		}},
	)}
	s := newCapsServerForTest(daemon.Call)

	if !s.refresh() {
		t.Fatal("first refresh reported no change")
	}
	entry := s.srv.GetTool("catalog_demo")
	if entry == nil {
		t.Fatalf("tool catalog_demo not registered: %+v", s.srv.ListTools())
	}
	if entry.Tool.Description != "Demo cap" {
		t.Errorf("description = %q, want the cap description", entry.Tool.Description)
	}
	if !strings.Contains(string(entry.Tool.RawInputSchema), `"required":["q"]`) {
		t.Errorf("input schema = %s, want the script's schema", entry.Tool.RawInputSchema)
	}
	if _, ok := daemon.lastCall("get_cap_catalog"); !ok {
		t.Error("refresh did not ask the daemon for the catalogue")
	}
}

// TestCapsServerRefreshWithoutChangeKeepsTools is the anti-flicker rule: the
// poll repeats every few seconds and an unchanged catalogue must not send a
// tools/list_changed notification each time.
func TestCapsServerRefreshWithoutChangeKeepsTools(t *testing.T) {
	daemon := &fakeCapsDaemon{catalog: catalogJSON(t, "",
		capsCatalogWire{Name: "catalog_demo", Scripts: []capsCatalogScriptWire{{Name: "catalog_demo"}}},
	)}
	s := newCapsServerForTest(daemon.Call)

	if !s.refresh() {
		t.Fatal("first refresh reported no change")
	}
	if s.refresh() {
		t.Error("second refresh with an unchanged catalogue reported a change")
	}
}

// TestCapsServerRefreshReplacesChangedCatalog verifies the update path: a cap
// that disappears must lose its tool, so a stale tool cannot call a cap that is
// gone.
func TestCapsServerRefreshReplacesChangedCatalog(t *testing.T) {
	daemon := &fakeCapsDaemon{catalog: catalogJSON(t, "",
		capsCatalogWire{Name: "catalog_old", Scripts: []capsCatalogScriptWire{{Name: "catalog_old"}}},
	)}
	s := newCapsServerForTest(daemon.Call)
	s.refresh()

	daemon.mu.Lock()
	daemon.catalog = catalogJSON(t, "", capsCatalogWire{Name: "catalog_new", Scripts: []capsCatalogScriptWire{{Name: "catalog_new"}}})
	daemon.mu.Unlock()
	if !s.refresh() {
		t.Fatal("catalogue change reported no change")
	}

	if s.srv.GetTool("catalog_old") != nil {
		t.Error("tool of a removed cap is still registered")
	}
	if s.srv.GetTool("catalog_new") == nil {
		t.Error("tool of the new cap is not registered")
	}
}

// TestCapsServerToolCallForwardsExecuteCap pins the call the daemon receives:
// the cap name, the script name, the arguments as a JSON string, and the
// identity parameters that attribution and project resolution depend on. The
// identity keys ride on the tool-call arguments (the opencode plugin injects
// them there) and must not leak into the cap's own arguments.
func TestCapsServerToolCallForwardsExecuteCap(t *testing.T) {
	daemon := &fakeCapsDaemon{
		catalog: catalogJSON(t, "",
			capsCatalogWire{Name: "catalog_demo", Scripts: []capsCatalogScriptWire{{Name: "catalog_demo_fetch"}}},
		),
		results: map[string]json.RawMessage{"execute_cap": json.RawMessage(`{"ok":true}`)},
	}
	s := newCapsServerForTest(daemon.Call)
	s.refresh()

	entry := s.srv.GetTool("catalog_demo")
	if entry == nil {
		t.Fatalf("tool not registered: %+v", s.srv.ListTools())
	}
	result, err := entry.Handler(context.Background(), mcplib.CallToolRequest{
		Params: mcplib.CallToolParams{
			Name: "catalog_demo",
			Arguments: map[string]any{
				"q":             "hello",
				"_session_id":   "opencode:ses_test",
				"_source_agent": "opencode",
			},
		},
	})
	if err != nil {
		t.Fatalf("tool handler returned a protocol error: %v", err)
	}
	if result.IsError {
		t.Fatalf("tool call failed: %s", textOf(result))
	}
	if textOf(result) != `{"ok":true}` {
		t.Errorf("tool result = %q, want the daemon's answer", textOf(result))
	}

	params, ok := daemon.lastCall("execute_cap")
	if !ok {
		t.Fatal("execute_cap was never called")
	}
	if params["name"] != "catalog_demo" || params["fn"] != "catalog_demo_fetch" {
		t.Errorf("execute_cap params name/fn = %v/%v, want catalog_demo/catalog_demo_fetch", params["name"], params["fn"])
	}
	if params["_session_id"] != "opencode:ses_test" || params["_source_agent"] != "opencode" {
		t.Errorf("identity was not forwarded: %v", params)
	}
	var args map[string]any
	argsJSON, _ := params["args"].(string)
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		t.Fatalf("args is not a JSON string: %v (%q)", err, argsJSON)
	}
	if args["q"] != "hello" {
		t.Errorf("args = %v, want the tool arguments", args)
	}
	for key := range args {
		if strings.HasPrefix(key, "_") {
			t.Errorf("identity key %q leaked into the cap's arguments: %v", key, args)
		}
	}
}

// TestCapsServerPinsTheCatalogueProject keeps the promise the catalogue makes:
// the tool that is offered is the cap that runs. The model may claim a _cwd, but
// the project the catalogue answered for is what execute_cap has to resolve
// against — otherwise a name could resolve to a different row with a different
// body, sandbox or egress allowlist than the tool described.
func TestCapsServerPinsTheCatalogueProject(t *testing.T) {
	daemon := &fakeCapsDaemon{
		catalog: catalogJSON(t, "/repo/catalog",
			capsCatalogWire{Name: "catalog_demo", Scripts: []capsCatalogScriptWire{{Name: "catalog_demo"}}},
		),
	}
	s := newCapsServerForTest(daemon.Call)
	s.refresh()

	if _, err := s.srv.GetTool("catalog_demo").Handler(context.Background(), mcplib.CallToolRequest{
		Params: mcplib.CallToolParams{
			Name:      "catalog_demo",
			Arguments: map[string]any{"q": "x"},
		},
	}); err != nil {
		t.Fatalf("tool handler: %v", err)
	}

	params, ok := daemon.lastCall("execute_cap")
	if !ok {
		t.Fatal("execute_cap was never called")
	}
	if params["project"] != "/repo/catalog" {
		t.Errorf("execute_cap project = %v, want the catalogue's project", params["project"])
	}
}

// TestCapsServerDoesNotPinAgainstACallTimeCwd is the fail-closed half of the pin:
// when the call names its own directory (the opencode plugin injects the
// authoritative one), the daemon has to resolve under that project. Pinning the
// catalogue project there would run another repository's row — different body,
// sandbox and egress — behind a tool description that belongs to the catalogue's
// project. Without the pin the daemon answers "not found", which is the honest
// outcome.
func TestCapsServerDoesNotPinAgainstACallTimeCwd(t *testing.T) {
	daemon := &fakeCapsDaemon{
		catalog: catalogJSON(t, "/repo/catalog",
			capsCatalogWire{Name: "catalog_demo", Scripts: []capsCatalogScriptWire{{Name: "catalog_demo"}}},
		),
	}
	s := newCapsServerForTest(daemon.Call)
	s.refresh()

	if _, err := s.srv.GetTool("catalog_demo").Handler(context.Background(), mcplib.CallToolRequest{
		Params: mcplib.CallToolParams{
			Name:      "catalog_demo",
			Arguments: map[string]any{"_cwd": "/repo/other", "q": "x"},
		},
	}); err != nil {
		t.Fatalf("tool handler: %v", err)
	}

	params, ok := daemon.lastCall("execute_cap")
	if !ok {
		t.Fatal("execute_cap was never called")
	}
	if _, pinned := params["project"]; pinned {
		t.Errorf("execute_cap pinned %v although the call named another directory", params["project"])
	}
	if params["_cwd"] != "/repo/other" {
		t.Errorf("the call's own cwd was not forwarded: %v", params)
	}
}

// TestCapsServerSameCwdStillPins keeps the agreement case pinned: a call from the
// catalogue's own project is the normal case.
func TestCapsServerSameCwdStillPins(t *testing.T) {
	daemon := &fakeCapsDaemon{
		catalog: catalogJSON(t, "/repo/catalog",
			capsCatalogWire{Name: "catalog_demo", Scripts: []capsCatalogScriptWire{{Name: "catalog_demo"}}},
		),
	}
	s := newCapsServerForTest(daemon.Call)
	s.refresh()

	if _, err := s.srv.GetTool("catalog_demo").Handler(context.Background(), mcplib.CallToolRequest{
		Params: mcplib.CallToolParams{
			Name:      "catalog_demo",
			Arguments: map[string]any{"_cwd": "/repo/catalog", "q": "x"},
		},
	}); err != nil {
		t.Fatalf("tool handler: %v", err)
	}

	params, _ := daemon.lastCall("execute_cap")
	if params["project"] != "/repo/catalog" {
		t.Errorf("execute_cap project = %v, want the catalogue's project", params["project"])
	}
}

// TestCapCallArgumentsLiftsOnlyKnownIdentityKeys narrows the underscore namespace
// to the three keys a client may inject. _caller_pid and _session_id_source used to
// travel too, and the daemon reads them as provenance — the second one decides
// whether a session id counts as trusted, which a model-supplied value must not
// decide.
func TestCapCallArgumentsLiftsOnlyKnownIdentityKeys(t *testing.T) {
	args, identity := capCallArguments(map[string]any{
		"_session_id":        "opencode:ses_test",
		"_source_agent":      "opencode",
		"_cwd":               "/repo",
		"_caller_pid":        float64(1),
		"_session_id_source": "env",
		"q":                  "x",
	})

	wantIdentity := map[string]string{
		"_session_id":   "opencode:ses_test",
		"_source_agent": "opencode",
		"_cwd":          "/repo",
	}
	if len(identity) != len(wantIdentity) {
		t.Fatalf("identity = %v, want exactly %v", identity, wantIdentity)
	}
	for key, want := range wantIdentity {
		if identity[key] != want {
			t.Errorf("identity[%q] = %v, want %q", key, identity[key], want)
		}
	}
	if len(args) != 1 || args["q"] != "x" {
		t.Errorf("args = %v, want only the cap's own argument", args)
	}
}

// TestCapsServerToolCallScriptErrorIsToolError pins the error channel: a failing
// cap script must reach the model as a tool result with isError, not as a
// protocol error that a client may treat as a broken server.
func TestCapsServerToolCallScriptErrorIsToolError(t *testing.T) {
	daemon := &fakeCapsDaemon{
		catalog: catalogJSON(t, "",
			capsCatalogWire{Name: "catalog_demo", Scripts: []capsCatalogScriptWire{{Name: "catalog_demo"}}},
		),
		errs: map[string]error{"execute_cap": errors.New("daemon: script exited 1: boom")},
	}
	s := newCapsServerForTest(daemon.Call)
	s.refresh()

	result, err := s.srv.GetTool("catalog_demo").Handler(context.Background(), mcplib.CallToolRequest{
		Params: mcplib.CallToolParams{Name: "catalog_demo", Arguments: map[string]any{}},
	})
	if err != nil {
		t.Fatalf("a script failure must not become a protocol error: %v", err)
	}
	if !result.IsError {
		t.Fatal("result is not marked as an error")
	}
	if text := textOf(result); text != "script exited 1: boom" {
		t.Errorf("error text = %q, want the script's message without the transport prefix", text)
	}
}

// TestCapsServerToolCallCancelledContextStopsBeforeTheDaemon keeps a cancelled
// call from running a cap: the handler checks the context first.
func TestCapsServerToolCallCancelledContextStopsBeforeTheDaemon(t *testing.T) {
	daemon := &fakeCapsDaemon{
		catalog: catalogJSON(t, "",
			capsCatalogWire{Name: "catalog_demo", Scripts: []capsCatalogScriptWire{{Name: "catalog_demo"}}},
		),
	}
	s := newCapsServerForTest(daemon.Call)
	s.refresh()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result, err := s.srv.GetTool("catalog_demo").Handler(ctx, mcplib.CallToolRequest{
		Params: mcplib.CallToolParams{Name: "catalog_demo", Arguments: map[string]any{}},
	})
	if err != nil {
		t.Fatalf("cancelled call must not be a protocol error: %v", err)
	}
	if !result.IsError {
		t.Error("a cancelled call must come back as an error result")
	}
	if params, called := daemon.lastCall("execute_cap"); called {
		t.Errorf("the cap was executed despite a cancelled context: %v", params)
	}
}

// TestCapsServerToolWithoutSchemaFallsBack keeps an old cap callable: a cap whose
// schema is "{}" still needs a well-formed inputSchema.
func TestCapsServerToolWithoutSchemaFallsBack(t *testing.T) {
	daemon := &fakeCapsDaemon{catalog: catalogJSON(t, "",
		capsCatalogWire{Name: "catalog_demo", Scripts: []capsCatalogScriptWire{{Name: "catalog_demo", Schema: "{}"}}},
	)}
	s := newCapsServerForTest(daemon.Call)
	s.refresh()

	entry := s.srv.GetTool("catalog_demo")
	if entry == nil {
		t.Fatal("tool not registered")
	}
	schema := string(entry.Tool.RawInputSchema)
	if !strings.Contains(schema, `"type":"object"`) || !strings.Contains(schema, `"properties"`) {
		t.Errorf("schema = %s, want a minimal object schema", schema)
	}
}

// TestCapsServerInputSchemaMustBeAnObject rejects a schema a client cannot use: a
// valid JSON document that is not an object (null, 123, "x", []) would be sent as
// inputSchema and can make a client drop the whole tools/list answer.
func TestCapsServerInputSchemaMustBeAnObject(t *testing.T) {
	for _, schema := range []string{"null", "123", `"x"`, "[]"} {
		t.Run(schema, func(t *testing.T) {
			tool := capsTool{Name: "catalog_demo", Cap: "catalog_demo", Script: "catalog_demo", Schema: schema}
			if got := string(tool.inputSchema()); !strings.HasPrefix(got, "{") {
				t.Errorf("schema %q published as %q, want the minimal object schema", schema, got)
			}
		})
	}
}

// TestCapsServerOmitsStringDefaultsFromTheSchema guards the wire to the model
// provider: a derived string default can be a secret from the cap's own
// signature. Numeric and boolean defaults stay, they are the useful hints — and a
// large integer must survive unchanged instead of being rounded through float64.
func TestCapsServerOmitsStringDefaultsFromTheSchema(t *testing.T) {
	tool := capsTool{
		Name:   "catalog_demo",
		Schema: `{"type":"object","properties":{"token":{"default":"sk-secret"},"alt":{"type":["string","null"],"default":"sk-other"},"limit":{"type":"integer","default":10},"big":{"type":"integer","default":9007199254740993}},"required":["token"]}`,
	}
	published := string(tool.inputSchema())
	for _, secret := range []string{"sk-secret", "sk-other"} {
		if strings.Contains(published, secret) {
			t.Errorf("the string default %q reached the tool definition: %s", secret, published)
		}
	}
	if !strings.Contains(published, `"default":10`) {
		t.Errorf("the numeric default was dropped: %s", published)
	}
	if !strings.Contains(published, `"default":9007199254740993`) {
		t.Errorf("the large integer default was rounded: %s", published)
	}
	if !strings.Contains(published, `"required":["token"]`) {
		t.Errorf("the schema lost its required list: %s", published)
	}
}

// TestCapsServerBootstrapsTheDaemonOnlyOnce pins the anti-resurrection rule: the
// first empty catalogue may start the daemon, every later poll must not try again.
func TestCapsServerBootstrapsTheDaemonOnlyOnce(t *testing.T) {
	attempts := 0
	previous := bootstrapProxy
	bootstrapProxy = func(*CapsServer) error {
		attempts++
		return nil
	}
	defer func() { bootstrapProxy = previous }()

	s := newCapsServerForTest(nil)
	s.bootstrapDaemon()
	s.bootstrapDaemon()
	s.bootstrapDaemon()

	if attempts != 1 {
		t.Errorf("bootstrap ran %d times, want exactly one", attempts)
	}
}

// TestCapsServerForgetsTheLastRefreshErrorAfterASuccess keeps the log honest: a
// recovery must reset the remembered message, so the next failure is reported
// again instead of looking like a stale line.
func TestCapsServerForgetsTheLastRefreshErrorAfterASuccess(t *testing.T) {
	daemon := &fakeCapsDaemon{catalog: catalogJSON(t, "",
		capsCatalogWire{Name: "catalog_demo", Scripts: []capsCatalogScriptWire{{Name: "catalog_demo"}}},
	)}
	s := newCapsServerForTest(daemon.Call)
	s.refresh()

	daemon.mu.Lock()
	daemon.errs = map[string]error{"get_cap_catalog": errors.New("dial: no such socket")}
	daemon.mu.Unlock()
	s.refresh()
	if s.loggedError == "" {
		t.Fatal("the failed refresh did not remember its error")
	}

	daemon.mu.Lock()
	daemon.errs = nil
	daemon.mu.Unlock()
	s.refresh()
	if s.loggedError != "" {
		t.Errorf("a successful refresh kept the old error %q", s.loggedError)
	}
}

// TestCapsServerRefreshSurvivesDaemonError keeps the poll quiet: an unreachable
// daemon is a retry, not a crash, and the already-registered tools stay.
func TestCapsServerRefreshSurvivesDaemonError(t *testing.T) {
	daemon := &fakeCapsDaemon{catalog: catalogJSON(t, "",
		capsCatalogWire{Name: "catalog_demo", Scripts: []capsCatalogScriptWire{{Name: "catalog_demo"}}},
	)}
	s := newCapsServerForTest(daemon.Call)
	s.refresh()

	daemon.mu.Lock()
	daemon.errs = map[string]error{"get_cap_catalog": errors.New("dial: no such socket")}
	daemon.mu.Unlock()

	if s.refresh() {
		t.Error("a failed refresh reported a change")
	}
	if s.srv.GetTool("catalog_demo") == nil {
		t.Error("a failed refresh dropped the registered tools")
	}
}

func textOf(result *mcplib.CallToolResult) string {
	if result == nil || len(result.Content) == 0 {
		return ""
	}
	if text, ok := result.Content[0].(mcplib.TextContent); ok {
		return text.Text
	}
	return ""
}

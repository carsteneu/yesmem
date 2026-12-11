package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/carsteneu/yesmem/internal/buildinfo"
	"github.com/carsteneu/yesmem/internal/daemon"
	mcplib "github.com/mark3labs/mcp-go/mcp"
	mcpserver "github.com/mark3labs/mcp-go/server"
)

// capsServerName is the MCP server a client registers as. Claude Code prefixes a
// tool name with "mcp__<server>__", which costs 18 characters of the 64-character
// budget — that is where capsToolNameMax comes from.
const capsServerName = "yesmem_caps"

// capsToolNameMax is the bare tool name budget: 64 - len("mcp__yesmem_caps__").
const capsToolNameMax = 64 - len("mcp__yesmem_caps__")

// defaultCapsRefresh is how often the visible caps are asked for again. The poll
// is the only way a running server learns about a saved or deleted cap; a minute
// would leave a fresh cap invisible for long enough that the user saves it twice.
const defaultCapsRefresh = 15 * time.Second

// daemonErrorPrefix marks an application error from the daemon (see
// ProxyClient.Call). It is transport noise for the model, not part of the message.
const daemonErrorPrefix = "daemon: "

// capsCatalogScriptWire is one tool script as the daemon's catalogue names it.
type capsCatalogScriptWire struct {
	Name   string `json:"name"`
	Schema string `json:"schema"`
}

// capsCatalogWire is one visible cap from get_cap_catalog.
type capsCatalogWire struct {
	Name        string                  `json:"name"`
	Description string                  `json:"description"`
	Scripts     []capsCatalogScriptWire `json:"scripts"`
}

// capsCatalogAnswerWire is the daemon's catalogue answer: the project its rows
// were chosen for, and the caps themselves. The client pins that project on every
// call, so the cap it offered is the cap that runs.
type capsCatalogAnswerWire struct {
	Project string            `json:"project"`
	Caps    []capsCatalogWire `json:"caps"`
}

// capsTool is one MCP tool: the name a client sees and the cap call behind it.
type capsTool struct {
	Name        string
	Cap         string
	Script      string
	Description string
	Schema      string
}

// daemonCall is the one daemon call this server makes. A test supplies its own.
type daemonCall func(method string, params map[string]any) (json.RawMessage, error)

// CapsServer serves every visible cap tool script as its own MCP tool. The
// execution stays in the daemon: each tool resumes into one execute_cap call, so
// sandbox, project binding and attribution keep working exactly as they do for
// the execute_cap tool.
type CapsServer struct {
	srv     *mcpserver.MCPServer
	dataDir string
	call    daemonCall

	mu             sync.Mutex
	proxy          *ProxyClient
	fingerprint    string
	catalogProject string
	registered     map[string]bool
	loggedError    string
	bootstrapTried bool
	refreshEvery   time.Duration
}

// NewCapsServer creates the caps MCP server. The daemon connection is opened
// lazily, so a server whose daemon is not up yet still starts and answers
// initialize; the catalogue follows as a tools/list_changed update.
func NewCapsServer(dataDir string) (*CapsServer, error) {
	initErrorLog(dataDir)
	s := newCapsServer(nil)
	s.dataDir = dataDir
	return s, nil
}

func newCapsServer(call daemonCall) *CapsServer {
	return &CapsServer{
		call:         call,
		refreshEvery: defaultCapsRefresh,
		srv: mcpserver.NewMCPServer(
			capsServerName,
			buildinfo.Version,
			// listChanged is what turns SetTools into the tools/list_changed
			// notification: without it a client keeps the tool list it got at
			// initialize and never sees a cap that was saved later.
			mcpserver.WithToolCapabilities(true),
		),
	}
}

// ServeStdio runs the server on stdin/stdout. The parent watch is the same one
// the yesmem server uses: a client that keeps the pipe open after it died would
// otherwise leave this helper behind forever.
func (s *CapsServer) ServeStdio(originPpid int) error {
	defer s.closeProxy()
	startParentWatch(originPpid)

	// Not loaded before serving: a client waiting for initialize must not wait
	// for the daemon. The tools arrive with the first refresh and are announced
	// through tools/list_changed.
	go s.refreshLoop()

	return serveStdio(s.srv)
}

// refreshLoop polls the catalogue forever. The goroutine ends with the process,
// which ends on stdin EOF or when the parent watch fires — both happen below
// serveStdio, so there is nothing this loop could still deliver.
func (s *CapsServer) refreshLoop() {
	s.refresh()
	ticker := time.NewTicker(s.refreshEvery)
	defer ticker.Stop()
	for range ticker.C {
		s.refresh()
	}
}

// refresh rebuilds the tool set from the daemon's catalogue and reports whether
// the set changed. An unchanged catalogue must not re-register, because every
// SetTools call sends a tools/list_changed notification to the client.
func (s *CapsServer) refresh() bool {
	raw, err := s.catalogueCall()
	if err != nil {
		s.bootstrapDaemon()
		s.logRefreshFailure(err)
		return false
	}
	var answer capsCatalogAnswerWire
	if err := json.Unmarshal(raw, &answer); err != nil {
		s.logRefreshFailure(fmt.Errorf("parse catalogue: %w", err))
		return false
	}

	tools := buildCapsTools(answer.Caps)
	fingerprint := capsFingerprint(tools, answer.Project)

	s.mu.Lock()
	s.loggedError = ""
	if fingerprint == s.fingerprint {
		s.mu.Unlock()
		return false
	}
	s.fingerprint = fingerprint
	s.catalogProject = answer.Project
	previous := s.registered
	s.mu.Unlock()

	// Add first, drop afterwards: SetTools clears the map and refills it under two
	// lock acquisitions, so a tools/list landing in between sees an empty server.
	s.srv.AddTools(s.serverTools(tools)...)
	s.srv.DeleteTools(staleCapsToolNames(previous, tools)...)
	s.mu.Lock()
	s.registered = capsToolNames(tools)
	s.mu.Unlock()
	return true
}

// capsToolNames collects the bare names of a tool set.
func capsToolNames(tools []capsTool) map[string]bool {
	names := make(map[string]bool, len(tools))
	for _, tool := range tools {
		names[tool.Name] = true
	}
	return names
}

// staleCapsToolNames lists the registered names that the new set no longer holds.
func staleCapsToolNames(registered map[string]bool, tools []capsTool) []string {
	next := capsToolNames(tools)
	var stale []string
	for name := range registered {
		if !next[name] {
			stale = append(stale, name)
		}
	}
	sort.Strings(stale)
	return stale
}

// catalogueCall asks the daemon for the catalogue over a plain dial. The poll must
// not start a daemon every cycle — a listing server that resurrects one on a timer
// is the YM-297 shape, and holding the proxy lock across a dead-socket reconnect
// would stall every tool call behind it. Starting the daemon stays the bootstrapping
// and the tool call's job. The read deadline is what keeps a daemon that accepts the
// connection but never answers from wedging the poll for good.
func (s *CapsServer) catalogueCall() (json.RawMessage, error) {
	params := buildProxyParams(map[string]any{}, false)
	if s.call != nil {
		return s.call("get_cap_catalog", params)
	}
	client, err := daemon.DialTimeout(s.dataDir, 2*time.Second)
	if err != nil {
		return nil, fmt.Errorf("daemon unavailable: %w", err)
	}
	defer client.Close()
	_ = client.SetDeadline(time.Now().Add(5 * time.Second))
	return client.Call("get_cap_catalog", params)
}

// bootstrapDaemon starts the daemon once, when the first catalogue read found none
// and nothing is registered yet. Without it a client that configures only this
// server would never get a tool, and no tool call could start the daemon either.
// "Once" is the whole point: an attempt per poll would be the resurrection-on-a-timer
// shape, and a daemon that systemd manages must be left to systemd (measured
// 24.11.2026: the start is refused with "leaving the restart to systemd").
func (s *CapsServer) bootstrapDaemon() {
	s.mu.Lock()
	skip := s.call != nil || s.bootstrapTried || len(s.srv.ListTools()) > 0
	s.bootstrapTried = true
	s.mu.Unlock()
	if skip {
		return
	}
	_ = bootstrapProxy(s)
}

// bootstrapProxy is indirected so a test can count the attempts without starting a
// daemon on the test machine.
var bootstrapProxy = func(s *CapsServer) error {
	_, err := s.getProxy()
	return err
}

// logRefreshFailure keeps an unreachable daemon from filling the log with the
// same line every few seconds; only a changed message is worth a line.
func (s *CapsServer) logRefreshFailure(err error) {
	s.mu.Lock()
	changed := s.loggedError != err.Error()
	s.loggedError = err.Error()
	s.mu.Unlock()
	if changed {
		log.Printf("[caps-mcp] catalogue refresh failed: %v", err)
	}
}

func (s *CapsServer) getProxy() (*ProxyClient, error) {
	s.mu.Lock()
	proxy := s.proxy
	s.mu.Unlock()
	if proxy != nil {
		return proxy, nil
	}
	// Dial outside the lock: NewProxy starts the daemon and may wait up to 120 s
	// for it, and a concurrent tool call must not queue behind that.
	proxy, err := NewProxy(s.dataDir)
	if err != nil {
		return nil, fmt.Errorf("daemon unavailable: %w", err)
	}
	s.mu.Lock()
	if s.proxy == nil {
		s.proxy = proxy
	} else {
		proxy.Close()
		proxy = s.proxy
	}
	s.mu.Unlock()
	return proxy, nil
}

// closeProxy drops the daemon connection under the lock. The deferred read in
// ServeStdio used to race the poll's write; more importantly, a tool call may still
// be in flight, so the field is cleared while the client is closed.
func (s *CapsServer) closeProxy() {
	s.mu.Lock()
	proxy := s.proxy
	s.proxy = nil
	s.mu.Unlock()
	if proxy != nil {
		proxy.Close()
	}
}

func (s *CapsServer) callDaemon(method string, params map[string]any) (json.RawMessage, error) {
	if s.call != nil {
		return s.call(method, params)
	}
	proxy, err := s.getProxy()
	if err != nil {
		return nil, err
	}
	return proxy.Call(method, params)
}

// serverTools turns the built tools into the registered ones.
func (s *CapsServer) serverTools(tools []capsTool) []mcpserver.ServerTool {
	out := make([]mcpserver.ServerTool, 0, len(tools))
	for _, tool := range tools {
		out = append(out, mcpserver.ServerTool{
			Tool: mcplib.Tool{
				Name:           tool.Name,
				Description:    tool.Description,
				RawInputSchema: tool.inputSchema(),
			},
			Handler: s.toolHandler(tool),
		})
	}
	return out
}

// toolHandler resumes one tool call into an execute_cap call. The identity a
// client injects into the arguments travels top-level in the daemon request, the
// same way the yesmem server sends it; the cap receives its own arguments only.
func (s *CapsServer) toolHandler(tool capsTool) mcpserver.ToolHandlerFunc {
	return func(ctx context.Context, req mcplib.CallToolRequest) (*mcplib.CallToolResult, error) {
		if err := ctx.Err(); err != nil {
			return mcplib.NewToolResultError(fmt.Sprintf("call cancelled: %v", err)), nil
		}
		args, identity := capCallArguments(req.GetArguments())
		encoded, err := json.Marshal(args)
		if err != nil {
			return mcplib.NewToolResultError(fmt.Sprintf("encode arguments: %v", err)), nil
		}

		params := buildProxyParams(identity, false)
		params["name"] = tool.Cap
		params["fn"] = tool.Script
		params["args"] = string(encoded)
		// Pin the project the catalogue answered for, so the cap that runs is the one
		// the tool described. Not when the call names its own directory, though: that
		// is the authoritative per-call project the opencode plugin injects, and
		// pinning against it would run another repository's row (body, sandbox,
		// egress) behind a description from the catalogue's project. Without the pin
		// the daemon resolves under the call's project, where the cap either exists or
		// fails with "not found".
		s.mu.Lock()
		project := s.catalogProject
		s.mu.Unlock()
		if project != "" && !callNamesOtherProject(identity, project) {
			params["project"] = project
		}

		raw, err := s.callDaemon("execute_cap", params)
		if err != nil {
			// A failing script is a tool error, not a broken server: the model
			// has to see it to correct itself.
			return mcplib.NewToolResultError(strings.TrimPrefix(err.Error(), daemonErrorPrefix)), nil
		}
		if len(raw) == 0 {
			return mcplib.NewToolResultText("ok"), nil
		}
		return mcplib.NewToolResultText(string(raw)), nil
	}
}

// capIdentityKeys are the only argument keys that travel as call context. The
// opencode plugin injects them on every yesmem tool call and the daemon reads them
// as provenance. Every other underscore key is dropped: _caller_pid and
// _session_id_source used to slip through as daemon parameters, where the second
// one decides whether a session id counts as trusted — a model-supplied pair must
// not decide that. A cap never declares such an argument either.
var capIdentityKeys = map[string]bool{
	"_session_id":   true,
	"_source_agent": true,
	"_cwd":          true,
}

// capCallArguments separates the injected identity from the cap's own arguments.
func capCallArguments(arguments map[string]any) (args map[string]any, identity map[string]any) {
	args = make(map[string]any, len(arguments))
	identity = make(map[string]any, len(capIdentityKeys))
	for key, value := range arguments {
		if strings.HasPrefix(key, "_") {
			if capIdentityKeys[key] {
				identity[key] = value
			}
			continue
		}
		args[key] = value
	}
	return args, identity
}

// callNamesOtherProject reports whether the call names a directory other than the
// catalogue's project. A subdirectory of the project counts as the same one here
// only in the exact form the daemon folds it — which this layer cannot do — so the
// check stays conservative: it withholds the pin, not the call.
func callNamesOtherProject(identity map[string]any, project string) bool {
	cwd, ok := identity["_cwd"].(string)
	if !ok || cwd == "" {
		return false
	}
	return cwd != project
}

// buildCapsTools derives the tool list from the catalogue. The order is fixed by
// sorting, because the names share a truncation and collision suffix — an
// unstable input order would rename tools between polls.
func buildCapsTools(entries []capsCatalogWire) []capsTool {
	sortedEntries := append([]capsCatalogWire(nil), entries...)
	sort.Slice(sortedEntries, func(i, j int) bool { return sortedEntries[i].Name < sortedEntries[j].Name })

	used := make(map[string]bool, len(entries))
	var tools []capsTool
	for _, entry := range sortedEntries {
		scripts := append([]capsCatalogScriptWire(nil), entry.Scripts...)
		sort.Slice(scripts, func(i, j int) bool { return scripts[i].Name < scripts[j].Name })
		if len(scripts) == 0 {
			continue
		}
		single := len(scripts) == 1
		for _, script := range scripts {
			if script.Name == "" {
				// The daemon's findCapScript falls through to the first tool script on
				// an empty fn, so a tool with no script behind it must not exist.
				continue
			}
			base := entry.Name
			if !single {
				base = entry.Name + "_" + script.Name
			}
			name := uniqueCapsToolName(sanitizeCapsToolName(base), used)
			used[name] = true
			tools = append(tools, capsTool{
				Name:        name,
				Cap:         entry.Name,
				Script:      script.Name,
				Description: capsToolDescription(entry, script, single),
				Schema:      script.Schema,
			})
		}
	}
	return tools
}

// sanitizeCapsToolName maps a name onto the alphabet MCP clients accept. Cap and
// script names are validated lower-case on the write path, so this is the guard
// for a legacy row, not the normal case.
func sanitizeCapsToolName(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteRune('_')
		}
	}
	if b.Len() == 0 {
		return "cap"
	}
	return b.String()
}

// uniqueCapsToolName keeps a name inside the character budget and makes it
// distinct: the suffix is what separates two long names that share their first
// capsToolNameMax characters.
func uniqueCapsToolName(base string, used map[string]bool) string {
	name := truncateCapsToolName(base, capsToolNameMax)
	if !used[name] {
		return name
	}
	for i := 2; ; i++ {
		suffix := "_" + strconv.Itoa(i)
		candidate := truncateCapsToolName(base, capsToolNameMax-len(suffix)) + suffix
		if !used[candidate] {
			return candidate
		}
	}
}

// truncateCapsToolName cuts to max bytes. Safe only after sanitizeCapsToolName,
// which reduces the name to ASCII.
func truncateCapsToolName(name string, max int) string {
	if len(name) <= max {
		return name
	}
	return name[:max]
}

// capsToolDescription names the cap and, for a multi-script cap, the script: a
// model picking a tool reads the description before the schema.
func capsToolDescription(entry capsCatalogWire, script capsCatalogScriptWire, single bool) string {
	description := strings.TrimSpace(entry.Description)
	if description == "" {
		description = "Cap " + entry.Name
	}
	if single {
		return description
	}
	return fmt.Sprintf("%s (script %q of cap %q)", description, script.Name, entry.Name)
}

// inputSchema hands the script's schema to the client unchanged, or a minimal
// object schema when the cap carries none. A tool whose inputSchema is not a JSON
// object is rejected by the client — or worse, one such tool can make a client
// discard the whole tools/list answer — so a schema that is not an object, or one
// too large to be a tool definition, is replaced rather than passed on.
//
// String-valued defaults are stripped: a tool definition travels to the model
// provider on every session, and a default copied from a cap's signature
// (`token = "sk-…"`) would carry a secret there. Numeric and boolean defaults are
// the hints a caller actually uses and stay.
func (t capsTool) inputSchema() json.RawMessage {
	schema := strings.TrimSpace(t.Schema)
	if !isJSONObject(schema) || schema == "{}" || len(schema) > maxCapsSchemaBytes {
		return json.RawMessage(minimalCapsSchema)
	}
	if stripped, ok := withoutStringDefaults(schema); ok {
		return json.RawMessage(stripped)
	}
	return json.RawMessage(schema)
}

const (
	minimalCapsSchema  = `{"type":"object","properties":{}}`
	maxCapsSchemaBytes = 64 << 10
)

// isJSONObject answers whether s is a complete JSON object. json.Valid alone is too
// permissive: null, a number, a string and an array are all valid documents and none
// of them is a usable inputSchema.
func isJSONObject(s string) bool {
	return strings.HasPrefix(s, "{") && json.Valid([]byte(s))
}

// withoutStringDefaults removes every string-valued default from a schema's
// properties and reports whether anything changed. The rule is deliberately broad —
// a default can carry a secret regardless of how the property is typed (`"type":
// ["string","null"]`, a default under anyOf, or no type at all) — so it is a
// heuristic, not a proof. Numbers keep their exact text through json.Number instead
// of being rounded through float64.
func withoutStringDefaults(schema string) (string, bool) {
	decoder := json.NewDecoder(strings.NewReader(schema))
	decoder.UseNumber()
	var document map[string]any
	if err := decoder.Decode(&document); err != nil {
		return "", false
	}
	properties, ok := document["properties"].(map[string]any)
	if !ok {
		return "", false
	}
	changed := false
	for _, raw := range properties {
		property, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if _, has := property["default"].(string); has {
			delete(property, "default")
			changed = true
		}
	}
	if !changed {
		return "", false
	}
	out, err := json.Marshal(document)
	if err != nil {
		return "", false
	}
	return string(out), true
}

// capsFingerprint is the change detector for the poll: the project answer and the
// tools it produced (names, descriptions, schemas), in the order buildCapsTools
// produces. The project is part of it because a changed project changes which row
// every tool would run, even when the tool list looks identical.
func capsFingerprint(tools []capsTool, project string) string {
	encoded, err := json.Marshal(struct {
		Project string     `json:"project"`
		Tools   []capsTool `json:"tools"`
	}{Project: project, Tools: tools})
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

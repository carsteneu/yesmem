package proxy

import (
	"strings"
	"testing"
)

// The recorder used to read one dialect only: a tool_use block named "REPL"
// whose code carried sh('…') literals. Everything else was invisible, so a
// session driven through the native shell tool or through Code Mode recorded
// nothing at all — the observation table's last row is from 02.10.2026 while the
// proxy has been serving opencode requests ever since.
//
// These tests pin the three dialects and the shape they feed into. The shape of a
// Code-Mode script is its tool-call sequence, not its JavaScript: two scripts that
// do the same thing with a different variable name or a double-quoted literal must
// reach the same hash, which hashing the raw body would not do
// (NormalizeShellCommand neutralises single quotes, paths and numbers only).

func makeAssistantTool(name string, input map[string]any) map[string]any {
	return map[string]any{
		"role": "assistant",
		"content": []any{
			map[string]any{"type": "tool_use", "name": name, "input": input},
		},
	}
}

// The shell tool carries the command itself; no sh() extraction applies to it.
func TestExtractShellCommandsFromMessages_ReadsTheNativeShellTool(t *testing.T) {
	messages := []any{makeAssistantTool("bash", map[string]any{"command": "sqlite3 caps.db q"})}
	cmds := extractShellCommandsFromMessages(messages)
	if len(cmds) != 1 || cmds[0] != "sqlite3 caps.db q" {
		t.Fatalf("shell tool command = %v, want [sqlite3 caps.db q]", cmds)
	}
}

// The dialects differ in case: Claude Code sends "Bash", opencode lowercase
// names. A recorder that matches one spelling goes blind as soon as a client
// renames its tool, which is exactly what happened.
func TestExtractShellCommandsFromMessages_ShellToolNameIsCaseInsensitive(t *testing.T) {
	for _, name := range []string{"Bash", "bash", "BASH", "shell", "Shell"} {
		messages := []any{makeAssistantTool(name, map[string]any{"command": "ps aux"})}
		cmds := extractShellCommandsFromMessages(messages)
		if len(cmds) != 1 || cmds[0] != "ps aux" {
			t.Errorf("tool %q: commands = %v, want [ps aux]", name, cmds)
		}
	}
}

// A Code-Mode script is shaped by the tool calls it makes, in order.
func TestCodeModeToolSequence_NamesTheCallsInOrder(t *testing.T) {
	code := `const hits = await tools.yesmem.hybrid_search({query: "x"});
const detail = await tools.yesmem.get_learnings({id: hits[0].id});
const back = tools.opencode.worktree.list();
return detail;`
	got := codeModeToolSequence(code)
	want := "tools.yesmem.hybrid_search -> tools.yesmem.get_learnings -> tools.opencode.worktree.list"
	if got != want {
		t.Errorf("sequence = %q\nwant %q", got, want)
	}
}

// Literals and identifiers must not reach the shape: the same workflow written
// with another variable name and another literal has to hash identically.
func TestCodeModeToolSequence_IsStableAcrossLiteralsAndNames(t *testing.T) {
	a := `const a = await tools.yesmem.hybrid_search({query: "one"}); await tools.yesmem.get_learnings({id: 1});`
	b := `let hits = await tools.yesmem.hybrid_search({query: 'two words', limit: 9}); await tools.yesmem.get_learnings({id: 42});`
	sa, sb := codeModeToolSequence(a), codeModeToolSequence(b)
	if sa == "" || sa != sb {
		t.Fatalf("shapes differ:\n%q\n%q", sa, sb)
	}
	if ShellCommandHash(sa) != ShellCommandHash(sb) {
		t.Error("the two spellings of one workflow hash differently: the shape still carries literals or names")
	}
}

// A single tool call is not a workflow; isTrivialShape rejects it like a bare
// shell command, so no RPC fires for it.
func TestCodeModeToolSequence_SingleCallIsTrivial(t *testing.T) {
	got := codeModeToolSequence(`await tools.yesmem.hybrid_search({query: "x"})`)
	if !isTrivialShape(NormalizeShellCommand(got)) {
		t.Errorf("a one-call Code-Mode script is treated as a pattern: %q", got)
	}
}

// Build and test runners repeat every working day. Since the hint also fires for
// shapes no cap covers, letting them through produced "build a cap" proposals for
// `go build ./...` (cold review, 09.12.2026).
func TestIsTrivialShape_RejectsBuildAndTestRunners(t *testing.T) {
	for _, cmd := range []string{
		"go build ./...",
		"go test ./internal/proxy/ -count=1",
		"make deploy",
		"npm test",
		"cargo build --release",
		"pytest -q",
	} {
		if !isTrivialShape(NormalizeShellCommand(cmd)) {
			t.Errorf("%q is treated as a cap-worthy workflow", cmd)
		}
	}
	// A real workflow must still pass.
	if isTrivialShape(NormalizeShellCommand("sqlite3 caps.db 'SELECT * FROM cap_reddit__posts'")) {
		t.Error("a data workflow was rejected as trivial")
	}
}

// Code Mode also runs shell commands through sh(); they stay patterns of their
// own, next to the sequence.
func TestExtractShellCommandsFromMessages_CodeModeYieldsSequenceAndShCalls(t *testing.T) {
	code := `await sh('sqlite3 caps.db "SELECT 1"');
const r = await tools.yesmem.hybrid_search({query: "x"});
await tools.yesmem.get_learnings({id: 2});`
	messages := []any{makeAssistantTool("execute", map[string]any{"code": code})}
	cmds := extractShellCommandsFromMessages(messages)

	var seq, sh bool
	for _, c := range cmds {
		switch {
		case strings.HasPrefix(c, "tools."):
			seq = true
			if c != "tools.yesmem.hybrid_search -> tools.yesmem.get_learnings" {
				t.Errorf("sequence shape = %q", c)
			}
		case strings.HasPrefix(c, "sqlite3"):
			sh = true
		}
	}
	if !seq || !sh {
		t.Errorf("commands = %v, want the tool sequence and the sh() literal", cmds)
	}
}

// The activity gate is what keeps a pure-text session free of daemon calls.
func TestHasRecentREPLActivity_AcceptsEveryRecorderDialect(t *testing.T) {
	cases := map[string]map[string]any{
		"bash":    {"command": "go test ./..."},
		"shell":   {"command": "go test ./..."},
		"Bash":    {"command": "go test ./..."},
		"execute": {"code": "await tools.yesmem.hybrid_search({query: 'x'})"},
	}
	for name, input := range cases {
		if !hasRecentREPLActivity([]any{makeAssistantTool(name, input)}, 20) {
			t.Errorf("tool %q does not open the activity gate", name)
		}
	}
}

// Nothing ran: no daemon call at all (YM-147's bound, now also for non-REPL
// dialects).
func TestDetectReplPatternSuggestion_NoShellWorkIsNoRPC(t *testing.T) {
	m := &mockDaemon{}
	messages := []any{makeAssistantTool("Edit", map[string]any{"file_path": "/x", "old": "a", "new": "b"})}
	if sug := detectReplPatternSuggestion(messages, "proj", m.query); sug != nil {
		t.Fatalf("expected nil, got %+v", sug)
	}
	if len(m.calls) != 0 {
		t.Fatalf("a turn without shell work fired %d daemon call(s): %+v", len(m.calls), m.calls)
	}
}

// The native shell tool reaches record_repl_pattern with its command as the
// example and the command's shape as the hash.
func TestDetectReplPatternSuggestion_RecordsTheNativeShellTool(t *testing.T) {
	m := &mockDaemon{}
	messages := []any{makeAssistantTool("bash", map[string]any{"command": "sqlite3 ~/.claude/yesmem/caps.db 'SELECT * FROM cap_reddit__posts'"})}
	detectReplPatternSuggestion(messages, "proj", m.query)

	if len(m.calls) != 1 || m.calls[0].method != "record_repl_pattern" {
		t.Fatalf("calls = %+v, want one record_repl_pattern", m.calls)
	}
	p := m.calls[0].params
	if p["shape_hash"] != ShellCommandHash("sqlite3 ~/.claude/yesmem/caps.db 'SELECT * FROM cap_reddit__posts'") {
		t.Errorf("shape_hash = %v, want the shell command's shape", p["shape_hash"])
	}
	if p["matched_cap"] != "reddit" {
		t.Errorf("matched_cap = %v, want reddit", p["matched_cap"])
	}
}

// A repeated Code-Mode workflow reaches the same pipeline: one record per shape,
// keyed by the tool-call sequence.
func TestDetectReplPatternSuggestion_RecordsTheCodeModeSequence(t *testing.T) {
	m := &mockDaemon{}
	code := `const hits = await tools.yesmem.hybrid_search({query: "q"});
await tools.yesmem.get_learnings({id: hits[0].id});`
	messages := []any{makeAssistantTool("execute", map[string]any{"code": code})}
	detectReplPatternSuggestion(messages, "proj", m.query)

	if len(m.calls) != 1 || m.calls[0].method != "record_repl_pattern" {
		t.Fatalf("calls = %+v, want one record_repl_pattern", m.calls)
	}
	seq := "tools.yesmem.hybrid_search -> tools.yesmem.get_learnings"
	if m.calls[0].params["example"] != seq {
		t.Errorf("example = %v, want the sequence", m.calls[0].params["example"])
	}
	if m.calls[0].params["shape_hash"] != ShellCommandHash(seq) {
		t.Errorf("shape_hash = %v, want the sequence's shape", m.calls[0].params["shape_hash"])
	}
}

// The newest-turn rule holds for the new dialects too: a historical shell tool
// call is not re-recorded on the next request.
func TestExtractCodeModeShapes_OnlyTheNewestTurn(t *testing.T) {
	messages := []any{
		userMsg("start"),
		makeAssistantTool("bash", map[string]any{"command": "sqlite3 old q"}),
		userMsg("next"),
		makeAssistantTool("bash", map[string]any{"command": "sqlite3 newest q"}),
	}
	cmds := extractShellCommandsFromMessages(messages)
	if len(cmds) != 1 || cmds[0] != "sqlite3 newest q" {
		t.Fatalf("commands = %v, want only the newest turn's command", cmds)
	}
}

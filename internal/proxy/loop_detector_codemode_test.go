package proxy

import (
	"strings"
	"testing"
)

// Code Mode identity: an execute call's step is the ordered tools.<ns>.<tool>
// sequence inside its code — the same shape the REPL pattern recorder reduces
// a script to (codeModeToolSequence in repl_pattern_detect.go). Literals (file
// paths, query strings, numbers) vary on every iteration of a work loop and
// must not change the identity; the whole-code default hash did, so an
// execute-only loop never matched an identical cycle.
func TestHashToolCall_CodeModeHashesTheToolSequenceShape(t *testing.T) {
	first := hashToolCall("execute", map[string]any{
		"code": `const hits = await tools.yesmem.search_code({pattern: "classifyLoopTool", project: "/w/a"}); return hits;`,
	})
	second := hashToolCall("execute", map[string]any{
		"code": `const hits = await tools.yesmem.search_code({pattern: "DetectLoop", project: "/w/b", limit: 9}); return hits;`,
	})
	if first != second {
		t.Error("execute calls with the same tool-call sequence must hash equal, even when the literals differ")
	}

	other := hashToolCall("execute", map[string]any{
		"code": `return await tools.yesmem.get_agent({to: "agent-1"});`,
	})
	if first == other {
		t.Error("execute calls with a different tool-call sequence must not hash equal")
	}

	// Case-insensitive name: the hash branch must see the same dialect-insensitive
	// class the classifier sees.
	upper := hashToolCall("Execute", map[string]any{
		"code": `const hits = await tools.yesmem.search_code({pattern: "x"}); return hits;`,
	})
	if upper != first {
		t.Error("Execute (capitalised) must hash like execute: same Code Mode shape")
	}
}

// A script that calls no tools.* API has no shape. Its identity falls back to
// the trimmed code body, bounded like the shell command hash, so two identical
// scripts still match and differing whitespace stays stable.
func TestHashToolCall_CodeModeWithoutToolSequenceFallsBackToBoundedCode(t *testing.T) {
	code := `const p = await fetch("https://example.invalid"); return await p.text();`
	a := hashToolCall("execute", map[string]any{"code": code})
	b := hashToolCall("execute", map[string]any{"code": "  " + code + "\n"})
	if a != b {
		t.Error("shape-less execute scripts must hash on their trimmed code")
	}
	c := hashToolCall("execute", map[string]any{"code": code + " // v2"})
	if a == c {
		t.Error("differing shape-less scripts must not hash equal")
	}
}

// Extraction must surface the Code Mode script in Command (bounded to 120 like
// the shell branch), and the call must still not count as a build tool: a
// `go test` substring inside a JS script is not a shell build invocation —
// pinned by TestIsBuildTool_OpencodeShellDialect.
func TestExtractRecentToolCalls_CodeModeCarriesCodeAsCommand(t *testing.T) {
	code := `return await tools.yesmem.search_code({pattern: "go test"});`
	msgs := buildMessages(
		userMsg("look it up"),
		los36ToolUse("execute", map[string]any{"code": code}),
		toolResult(false, "found"),
	)
	calls := extractRecentToolCalls(msgs, 12)
	if len(calls) != 1 {
		t.Fatalf("expected 1 call, got %d", len(calls))
	}
	if calls[0].Tool != "execute" {
		t.Errorf("expected Tool=execute, got %q", calls[0].Tool)
	}
	if calls[0].Command != code {
		t.Errorf("execute must carry its code in Command, got %q", calls[0].Command)
	}
	if isBuildTool(calls[0]) {
		t.Error("an execute call whose code contains 'go test' must not count as a build tool")
	}
}

// The bound mirrors the shell branch: Command never exceeds 120 bytes.
func TestExtractRecentToolCalls_CodeModeCommandBounded(t *testing.T) {
	code := "await tools.yesmem.search_code({}); // " + strings.Repeat("x", 300)
	msgs := buildMessages(
		los36ToolUse("execute", map[string]any{"code": code}),
		toolResult(false, "found"),
	)
	calls := extractRecentToolCalls(msgs, 12)
	if len(calls) != 1 {
		t.Fatalf("expected 1 call, got %d", len(calls))
	}
	if len(calls[0].Command) > 120 {
		t.Errorf("execute Command must be bounded to 120 chars, got %d", len(calls[0].Command))
	}
}

// Acceptance at the detector level: a Code-Mode-only turn (execute calls, no
// native shell) is real work — two repetitions of the same 2-step execute
// cycle with varying literals must be detected as an identical cycle. Before
// loopToolCodeMode the varying code hashed differently and no signal fired.
func TestDetectLoop_CodeModeOnlyIdenticalCycle(t *testing.T) {
	msgs := buildMessages(
		userMsg("investigate the loop detector"),
		los36ToolUse("execute", map[string]any{"code": `const a = await tools.yesmem.search_code({pattern: "classifyLoopTool", project: "/w/a"}); return a;`}),
		toolResult(false, "found"),
		los36ToolUse("execute", map[string]any{"code": `const b = await tools.yesmem.get_code_snippet({qualified_name: "internal/proxy.classifyLoopTool", project: "/w/a"}); return b;`}),
		toolResult(false, "source"),
		los36ToolUse("execute", map[string]any{"code": `const a = await tools.yesmem.search_code({pattern: "hashToolCall", project: "/w/b", limit: 3}); return a;`}),
		toolResult(false, "found"),
		los36ToolUse("execute", map[string]any{"code": `const b = await tools.yesmem.get_code_snippet({qualified_name: "internal/proxy.hashToolCall", project: "/w/b"}); return b;`}),
		toolResult(false, "source"),
	)

	sig := DetectLoop(msgs)
	if sig == nil {
		t.Fatal("expected an identical-cycle signal for the repeated Code-Mode-only cycle")
	}
	if sig.Type != LoopIdenticalCycle {
		t.Errorf("expected LoopIdenticalCycle, got %v", sig.Type)
	}
	if sig.CycleLen != 2 {
		t.Errorf("expected CycleLen=2, got %d", sig.CycleLen)
	}
	if sig.Repetitions < 2 {
		t.Errorf("expected Repetitions>=2, got %d", sig.Repetitions)
	}
}

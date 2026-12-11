package daemon

import (
	"context"
	"testing"
)

// An opencode v2 TUI session is not an agent row, so the agent-by-cwd path
// cannot resolve it. Without a session-level answer the caller falls through to
// the last-writer-wins guess — which on 2026-11-15 attributed two spawned
// yesloops to a foreign session, routing their DONE messages and their window
// placement to the wrong desktop. The session store does answer the question:
// exactly one root session lived in the caller's directory.
func TestProvenSessionID_ResolvesTheOnlyRootSessionInTheCallersDirectory(t *testing.T) {
	h, _ := mustHandler(t)
	prev := opencodeRootSessionIDsInDirFn
	opencodeRootSessionIDsInDirFn = func(context.Context, string) []string {
		return []string{"ses_orchestrator"}
	}
	t.Cleanup(func() { opencodeRootSessionIDsInDirFn = prev })

	got := h.provenSessionID(map[string]any{
		"_source_agent": "opencode",
		"_cwd":          "/var/www/html/ccm19/ccm19_webpage",
	}, "caller_session")
	if got != "ses_orchestrator" {
		t.Fatalf("provenSessionID = %q, want the directory's root session", got)
	}
}

// Two root sessions in one directory cannot be told apart. Picking one would
// attribute the call to a foreign loop, so the answer stays empty and the caller
// is treated as unidentified.
func TestProvenSessionID_RefusesTwoRootSessionsInOneDirectory(t *testing.T) {
	h, _ := mustHandler(t)
	prev := opencodeRootSessionIDsInDirFn
	opencodeRootSessionIDsInDirFn = func(context.Context, string) []string {
		return []string{"ses_a", "ses_b"}
	}
	t.Cleanup(func() { opencodeRootSessionIDsInDirFn = prev })

	if got := h.provenSessionID(map[string]any{
		"_source_agent": "opencode",
		"_cwd":          "/repo/wt",
	}, "caller_session"); got != "" {
		t.Fatalf("provenSessionID = %q, want empty for an ambiguous directory", got)
	}
}

// A caller that names its session keeps it: the directory lookup is a fallback,
// never an override.
func TestProvenSessionID_ExplicitSessionWinsOverTheDirectory(t *testing.T) {
	h, _ := mustHandler(t)
	prev := opencodeRootSessionIDsInDirFn
	opencodeRootSessionIDsInDirFn = func(context.Context, string) []string {
		return []string{"ses_from_dir"}
	}
	t.Cleanup(func() { opencodeRootSessionIDsInDirFn = prev })

	got := h.provenSessionID(map[string]any{
		"caller_session": "opencode:ses_named",
		"_source_agent":  "opencode",
		"_cwd":           "/repo/wt",
	}, "caller_session")
	if got != "opencode:ses_named" {
		t.Fatalf("provenSessionID = %q, want the explicitly named session", got)
	}
}

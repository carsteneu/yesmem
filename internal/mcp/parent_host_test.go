package mcp

import (
	"os"
	"testing"
)

// withParentHost states which host spawned the MCP child for the duration of a
// test, and restores the real process read afterwards.
func withParentHost(t *testing.T, host string) {
	t.Helper()
	previous := parentHostNameFn
	parentHostNameFn = func() string { return host }
	t.Cleanup(func() { parentHostNameFn = previous })
}

func TestHostFromNames(t *testing.T) {
	cases := []struct {
		name  string
		names []string
		want  string
	}{
		{"plain binary", []string{"claude"}, "claude"},
		{"node wrapper names the host in argv[1]", []string{"node", "claude"}, "claude"},
		{"absolute argv[1]", []string{"node", "/usr/local/bin/claude"}, "claude"},
		{"opencode service", []string{"opencode"}, "opencode"},
		{"codex", []string{"codex"}, "codex"},
		{"a shell is no host", []string{"bash", "-c"}, ""},
		{"similar name is no match", []string{"claudette", "claude-code"}, ""},
		{"nothing to read", nil, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := hostFromNames(c.names); got != c.want {
				t.Errorf("hostFromNames(%v) = %q, want %q", c.names, got, c.want)
			}
		})
	}
}

// The test binary is no agent host, so the real process read must not claim one.
func TestParentProcessNames_TestBinaryIsNoHost(t *testing.T) {
	names := parentProcessNames(os.Getpid())
	if len(names) == 0 {
		t.Skip("parent process names unreadable on this platform")
	}
	if host := hostFromNames(names); host != "" {
		t.Errorf("hostFromNames(%v) = %q, want no host for the test binary", names, host)
	}
}

// A Claude session started from an opencode shell inherits
// YESMEM_SOURCE_AGENT=opencode and YESMEM_SESSION_ID from that shell. Those name
// a grandparent, not the caller. The direct host owns the identity: when the
// parent process is claude, its own session variable is the answer.
func TestResolveClientSessionID_InheritedOpencodeEnvDoesNotBeatClaudeVar(t *testing.T) {
	for _, k := range []string{"CODEX_THREAD_ID", "OPENCODE", "CLAUDE_SESSION_ID"} {
		t.Setenv(k, "")
	}
	t.Setenv("YESMEM_SOURCE_AGENT", "opencode")
	t.Setenv("YESMEM_SESSION_ID", "ses_inherited_from_shell")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "cc-real-session")
	withParentHost(t, "claude")

	sid, sa := resolveClientSessionID()
	if sid != "cc-real-session" {
		t.Errorf("sid = %q, want the direct host's own id cc-real-session (the inherited opencode id names the shell)", sid)
	}
	if sa != "claude" {
		t.Errorf("sa = %q, want claude", sa)
	}
}

// A claude parent without its own id is no opencode session either: the answer
// is "no identity", not the grandparent's.
func TestResolveClientSessionID_ClaudeParentWithoutIdIsNoIdentity(t *testing.T) {
	for _, k := range []string{"CLAUDE_SESSION_ID", "CLAUDE_CODE_SESSION_ID", "CODEX_THREAD_ID"} {
		t.Setenv(k, "")
	}
	t.Setenv("YESMEM_SOURCE_AGENT", "opencode")
	t.Setenv("YESMEM_SESSION_ID", "ses_inherited_from_shell")
	t.Setenv("OPENCODE", "1")
	withParentHost(t, "claude")

	sid, sa := resolveClientSessionID()
	if sid != "" {
		t.Errorf("sid = %q, want none for a claude parent with no claude id", sid)
	}
	if sa != "claude" {
		t.Errorf("sa = %q, want claude", sa)
	}
}

func TestResolveClientSessionID_OpencodeParentUsesItsOwnVar(t *testing.T) {
	for _, k := range []string{"CLAUDE_SESSION_ID", "CLAUDE_CODE_SESSION_ID", "CODEX_THREAD_ID"} {
		t.Setenv(k, "")
	}
	t.Setenv("YESMEM_SESSION_ID", "ses_opencode_own")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "should-be-ignored")
	withParentHost(t, "opencode")

	sid, sa := resolveClientSessionID()
	if sid != "opencode:ses_opencode_own" {
		t.Errorf("sid = %q, want opencode:ses_opencode_own", sid)
	}
	if sa != "opencode" {
		t.Errorf("sa = %q, want opencode", sa)
	}
}

func TestResolveClientSessionID_CodexParentUsesThreadID(t *testing.T) {
	t.Setenv("CODEX_THREAD_ID", "cx-own-thread")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "should-be-ignored")
	t.Setenv("YESMEM_SESSION_ID", "should-be-ignored")
	withParentHost(t, "codex")

	sid, sa := resolveClientSessionID()
	if sid != "codex:cx-own-thread" {
		t.Errorf("sid = %q, want codex:cx-own-thread", sid)
	}
	if sa != "codex" {
		t.Errorf("sa = %q, want codex", sa)
	}
}

// Unreadable parent (non-Linux, or a wrapper): the environment chain stays, so
// nothing that works today is lost where the host cannot be read.
func TestResolveClientSessionID_UnknownParentKeepsEnvironmentChain(t *testing.T) {
	t.Setenv("YESMEM_SOURCE_AGENT", "opencode")
	t.Setenv("YESMEM_SESSION_ID", "ses_env_chain")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "should-be-ignored")
	withParentHost(t, "")

	sid, sa := resolveClientSessionID()
	if sid != "opencode:ses_env_chain" {
		t.Errorf("sid = %q, want opencode:ses_env_chain from the environment chain", sid)
	}
	if sa != "opencode" {
		t.Errorf("sa = %q, want opencode", sa)
	}
}

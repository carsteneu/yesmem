package mcp

import (
	"os"
	"path/filepath"
	"strings"
)

// The agent hosts whose own session variable identifies a call.
const (
	hostClaude   = "claude"
	hostOpencode = "opencode"
	hostCodex    = "codex"
)

// knownHostNames is the match order; a name that fits several hosts is decided
// by this list rather than by the order /proc happened to return.
var knownHostNames = []string{hostClaude, hostOpencode, hostCodex}

// parentHostNameFn is indirected so a test can state which host spawned the MCP
// child without building a process tree.
var parentHostNameFn = parentHostName

// parentHostName names the agent host that spawned this MCP server, judged by the
// direct parent process — "" when the parent is no known host or cannot be read.
//
// The direct parent decides because environment is inherited: a claude started
// from an opencode shell carries YESMEM_SOURCE_AGENT=opencode and
// YESMEM_SESSION_ID, and those name the shell. Letting them win turned the
// claude session into an opencode one (measured 24.11.2026, Learning #129775).
//
// Two limits are deliberate. The answer is a label, not an authentication — the
// parent is the client itself, so it only decides which variable is read. And the
// read is Linux-only (parent_host_other.go returns nothing): on other platforms
// the environment chain applies and the inheritance bug described above remains
// there.
func parentHostName() string {
	return hostFromNames(parentProcessNames(os.Getppid()))
}

// hostFromNames matches process names against the known hosts. A name matches
// when it is the host itself or ends with the host behind a path separator: a
// node-hosted CLI reports `node` as its executable and the host name in its
// first argument (`/usr/local/bin/claude`).
func hostFromNames(names []string) string {
	for _, host := range knownHostNames {
		for _, name := range names {
			if name == host || strings.HasSuffix(name, string(filepath.Separator)+host) {
				return host
			}
		}
	}
	return ""
}

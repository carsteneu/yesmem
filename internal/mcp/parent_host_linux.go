//go:build linux

package mcp

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// scriptInterpreters are the runtimes that host a CLI written as a script. Only
// for them is the second argv token read: a compiled binary names the host in its
// executable, a script names it in argv[1] (`node /usr/local/bin/claude`).
var scriptInterpreters = []string{"node", "bun", "deno"}

// parentProcessNames lists the names a process goes by: its executable basename,
// its comm, and argv[0] (plus argv[1] when argv[0] is a script interpreter).
//
// Each of these is a LABEL, not a proof: comm and argv are set by the process
// itself. That is bounded here because the process being read is the client that
// spawned this MCP server — it already controls its own environment and request
// parameters, so the label only decides which environment variable is read. The
// executable is the one kernel-provided name in the list.
func parentProcessNames(pid int) []string {
	var names []string
	if exe, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid)); err == nil {
		names = append(names, filepath.Base(strings.TrimSuffix(exe, " (deleted)")))
	}
	if comm, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid)); err == nil {
		names = append(names, strings.TrimSpace(string(comm)))
	}
	if raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid)); err == nil {
		args := strings.Split(string(raw), "\x00")
		if len(args) > 0 && args[0] != "" {
			argv0 := filepath.Base(args[0])
			names = append(names, argv0)
			if len(args) > 1 && args[1] != "" && isScriptInterpreter(argv0) {
				names = append(names, filepath.Base(args[1]))
			}
		}
	}
	return names
}

// isScriptInterpreter reports whether the program is a runtime that executes a
// script whose path sits in the next argument.
func isScriptInterpreter(name string) bool {
	for _, interpreter := range scriptInterpreters {
		if name == interpreter {
			return true
		}
	}
	return false
}

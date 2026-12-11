package mcp

import (
	"sort"

	mcplib "github.com/mark3labs/mcp-go/mcp"
	mcpserver "github.com/mark3labs/mcp-go/server"
)

// RegisteredTools returns every tool the MCP server publishes, in name order. It is the one source the
// generated tools documentation and the guard's parameter check read: both must see what registerTools
// declares, not a second list that can drift from it.
//
// The server is built without New: that path dials the daemon, and this caller needs the tool list, not a
// connection.
func RegisteredTools() []mcplib.Tool {
	server := &Server{
		srv: mcpserver.NewMCPServer("yesmem", "catalog", mcpserver.WithToolCapabilities(false)),
	}
	server.registerTools()
	registered := server.srv.ListTools()
	tools := make([]mcplib.Tool, 0, len(registered))
	for _, registered := range registered {
		tools = append(tools, registered.Tool)
	}
	sort.Slice(tools, func(i, j int) bool { return tools[i].Name < tools[j].Name })
	return tools
}

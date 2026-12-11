// Command gentoolsdoc renders internal/guard/tools_doc_gen.go from the MCP registry.
//
// The generator reads the same registry the MCP server publishes (internal/mcp.RegisteredTools) and writes
// two things: the catalogue the tools guard reads, one line per tool with its signature, and the parameter
// contract every suggested call is validated against. The drift test in internal/mcp fails when the
// checked-in file and this render disagree, so a tool change without a regeneration cannot land.
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/carsteneu/yesmem/internal/mcp"
	"github.com/carsteneu/yesmem/internal/mcp/toolsdoc"
)

func main() {
	out := flag.String("out", "", "file to write (required), e.g. tools_doc_gen.go or internal/guard/tools_doc_gen.go")
	flag.Parse()

	if *out == "" {
		fmt.Fprintln(os.Stderr, "gentoolsdoc: -out is required")
		os.Exit(2)
	}

	rendered, err := toolsdoc.Render(mcp.RegisteredTools())
	if err != nil {
		fmt.Fprintf(os.Stderr, "gentoolsdoc: %v\n", err)
		os.Exit(1)
	}

	if err := os.WriteFile(*out, []byte(rendered), 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "gentoolsdoc: %v\n", err)
		os.Exit(1)
	}
}

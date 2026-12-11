package mcp

import (
	"os"
	"strings"
	"testing"

	"github.com/carsteneu/yesmem/internal/mcp/toolsdoc"
)

// The catalogue the tools guard reads is generated, and this test is what makes the generation binding: the
// checked-in file must be exactly what the registry renders, byte for byte. A tool added, a parameter
// renamed, a description rewritten — each fails here until the file is regenerated, so the model can never
// be advised from a stale signature.
func TestGeneratedToolsDocMatchesTheRegistry(t *testing.T) {
	rendered, err := toolsdoc.Render(RegisteredTools())
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	checkedIn, err := os.ReadFile("../../internal/guard/tools_doc_gen.go")
	if err != nil {
		t.Fatalf("read the generated file: %v", err)
	}
	if string(checkedIn) == rendered {
		return
	}
	// The diff is long; the first differing line is the one a reader can act on.
	checkedLines := strings.Split(string(checkedIn), "\n")
	renderedLines := strings.Split(rendered, "\n")
	for i := 0; i < len(checkedLines) && i < len(renderedLines); i++ {
		if checkedLines[i] != renderedLines[i] {
			t.Fatalf("internal/guard/tools_doc_gen.go is stale at line %d:\n  checked in: %s\n  registry:   %s\n"+
				"regenerate with: go generate ./internal/guard/", i+1, checkedLines[i], renderedLines[i])
		}
	}
	t.Fatalf("internal/guard/tools_doc_gen.go is stale (length %d, registry %d) — regenerate with: go generate ./internal/guard/",
		len(checkedLines), len(renderedLines))
}

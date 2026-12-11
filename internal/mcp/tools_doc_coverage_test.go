package mcp

import (
	"sort"
	"strings"
	"testing"

	"github.com/carsteneu/yesmem/internal/guard"
)

// The tools guard advises by name, so a tool missing from its catalogue is a tool the agent never hears
// about, and a tool named there that no longer exists is a call that cannot run. Both sides are read from
// their own source: the registry builds the tools, the catalogue lists them from its generated table.
func TestToolsDocCoversEveryRegisteredTool(t *testing.T) {
	registered := map[string]bool{}
	for _, tool := range RegisteredTools() {
		registered[tool.Name] = true
	}
	if len(registered) < 70 {
		t.Fatalf("registered tools = %d, want the full registry", len(registered))
	}

	documented := map[string]bool{}
	for _, name := range guard.CatalogueToolNames() {
		documented[name] = true
	}

	var missing []string
	for name := range registered {
		if !documented[name] {
			missing = append(missing, name)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Errorf("tools registered but not in the tools catalogue: %s", strings.Join(missing, ", "))
	}

	var stale []string
	for name := range documented {
		if !registered[name] {
			stale = append(stale, name)
		}
	}
	sort.Strings(stale)
	if len(stale) > 0 {
		t.Errorf("tools in the catalogue but not registered: %s", strings.Join(stale, ", "))
	}
}

// The capability half is dynamic, so the doc cannot list caps. It must still tell the model where they come
// from, or the advisory part of the answer has no source.
func TestToolsDocNamesTheCapabilityInput(t *testing.T) {
	for _, want := range []string{"CAPABILITIES", "execute_cap"} {
		if !strings.Contains(guard.ToolsDoc, want) {
			t.Errorf("guard.ToolsDoc does not mention %q", want)
		}
	}
}

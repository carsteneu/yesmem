package mcp

import (
	"sort"
	"testing"
)

// The registry is the one source the generated tools documentation and the guard's parameter check read.
// It must be reachable without dialing the daemon, and it must carry what registerTools declares, not a
// second list that can drift from it.
func TestRegisteredToolsCarriesTheRegistrySchema(t *testing.T) {
	tools := RegisteredTools()
	if len(tools) < 70 {
		t.Fatalf("registered tools = %d, want the full registry", len(tools))
	}
	names := make([]string, 0, len(tools))
	for _, tool := range tools {
		names = append(names, tool.Name)
	}
	if !sort.StringsAreSorted(names) {
		t.Errorf("tool order = %v, want name order for a stable generator", names)
	}

	byName := map[string]int{}
	for i, tool := range tools {
		byName[tool.Name] = i
	}
	// The defect that started this: the guard recommended get_agent({agent_id}) while the tool requires "to".
	at, ok := byName["get_agent"]
	if !ok {
		t.Fatal("get_agent is not in the registry")
	}
	getAgent := tools[at]
	if len(getAgent.InputSchema.Required) != 1 || getAgent.InputSchema.Required[0] != "to" {
		t.Errorf("get_agent required = %v, want [to]", getAgent.InputSchema.Required)
	}
	for _, want := range []string{"to", "project"} {
		if _, ok := getAgent.InputSchema.Properties[want]; !ok {
			t.Errorf("get_agent properties lack %q", want)
		}
	}
	if getAgent.Description == "" {
		t.Error("get_agent has no description")
	}
}

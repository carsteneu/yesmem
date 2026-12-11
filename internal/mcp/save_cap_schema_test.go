package mcp

import "testing"

// A save of an existing cap has to be able to edit only its metadata: the
// daemon resolves the name to the row it edits and keeps the scripts. The MCP
// schema required the parameter, so every such call was refused by the protocol
// layer with "scripts: Missing key" before the daemon was reached.
func TestSaveCapDoesNotRequireScripts(t *testing.T) {
	var found bool
	for _, tool := range RegisteredTools() {
		if tool.Name != "save_cap" {
			continue
		}
		found = true
		for _, required := range tool.InputSchema.Required {
			if required == "scripts" {
				t.Fatal("save_cap still requires scripts: a metadata-only edit of an existing cap cannot be expressed")
			}
		}
		var nameRequired bool
		for _, required := range tool.InputSchema.Required {
			if required == "name" {
				nameRequired = true
			}
		}
		if !nameRequired {
			t.Error("save_cap no longer requires name — a save without a name has nothing to resolve")
		}
	}
	if !found {
		t.Fatal("save_cap is not registered")
	}
}

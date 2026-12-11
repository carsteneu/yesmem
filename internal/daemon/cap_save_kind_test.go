package daemon

import (
	"encoding/json"
	"testing"
)

// A save may turn a tool script into a handler. The stored schema belongs to the
// tool form, and a handler may not carry one, so it must not be inherited into the
// new kind — otherwise the save fails with "handlers cannot have a schema" for an
// edit that names exactly what it changes.
func TestSaveCapConvertsAToolIntoAHandlerWithoutInheritingTheSchema(t *testing.T) {
	h, s := mustHandler(t)
	raw, err := json.Marshal([]ScriptMeta{{
		Name: "run", Kind: "tool", Runtime: "bash", Lang: "bash", Body: "echo one\n",
		Schema: `{"type":"object"}`, Sandbox: "standard",
	}})
	if err != nil {
		t.Fatalf("render scripts: %v", err)
	}
	resp := h.handleSaveCap(map[string]any{
		"name": "kind_switch", "description": "d", "scope": "user", "scripts": string(raw),
	})
	if resp.Error != "" {
		t.Fatalf("seed save_cap: %s", resp.Error)
	}

	resp = h.handleSaveCap(map[string]any{
		"name":    "kind_switch",
		"scripts": `[{"name":"run","kind":"handler","body":"echo two\n"}]`,
	})
	if resp.Error != "" {
		t.Fatalf("save_cap refused the kind switch: %s", resp.Error)
	}

	meta := storedCapMeta(t, s, "kind_switch")
	sc := meta.FindScript("run")
	if sc == nil {
		t.Fatalf("script run is gone: %+v", meta.Scripts)
	}
	if sc.Kind != "handler" {
		t.Errorf("Kind = %q, want handler", sc.Kind)
	}
	if sc.Schema != "" {
		t.Errorf("Schema = %q, want it dropped with the tool form", sc.Schema)
	}
	if sc.Sandbox != "standard" {
		t.Errorf("Sandbox = %q, want the stored profile to survive the kind switch", sc.Sandbox)
	}
}

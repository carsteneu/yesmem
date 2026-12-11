package daemon

import (
	"encoding/json"
	"strings"
	"testing"
)

// The rule every field of a cap follows: a parameter that is left out keeps the
// stored value, an explicitly empty value clears it. save_cap did the opposite —
// it wrote zero values for the fields it was not given, so one save without a
// description emptied it, untagged the cap, dropped tested/auto_active/test_date
// and deleted its actions.
func TestSaveCapKeepsTheFieldsItIsNotGiven(t *testing.T) {
	h, s := mustHandler(t)
	scripts, err := json.Marshal([]ScriptMeta{{
		Name: "run", Kind: "tool", Runtime: "repl", Body: "async () => file('x')",
	}})
	if err != nil {
		t.Fatalf("render scripts: %v", err)
	}
	resp := h.handleSaveCap(map[string]any{
		"name":        "field_cap",
		"description": "keeps what it was given",
		"scope":       "user",
		"tags":        "alpha,beta",
		"requires":    "file,web",
		"tested":      true,
		"test_date":   "2026-11-01",
		"auto_active": false,
		"actions":     `{"setup":"ask for the token"}`,
		"scripts":     string(scripts),
	})
	if resp.Error != "" {
		t.Fatalf("seed save_cap: %s", resp.Error)
	}

	// The save only names the cap: every other parameter is left out.
	resp = h.handleSaveCap(map[string]any{"name": "field_cap"})
	if resp.Error != "" {
		t.Fatalf("metadata-only save_cap: %s", resp.Error)
	}

	meta := storedCapMeta(t, s, "field_cap")
	if meta == nil {
		t.Fatal("cap was not stored")
	}
	if meta.Description != "keeps what it was given" {
		t.Errorf("Description = %q, want the stored text to survive a save that omits it", meta.Description)
	}
	if got := strings.Join(meta.Tags, ","); got != "alpha,beta" {
		t.Errorf("Tags = %q, want alpha,beta", got)
	}
	if got := strings.Join(meta.Requires, ","); got != "file,web" {
		t.Errorf("Requires = %q, want the declared file,web: an omitted list is not a re-derivation", got)
	}
	if !meta.Tested {
		t.Error("Tested = false, want the stored true to survive")
	}
	if meta.TestDate != "2026-11-01" {
		t.Errorf("TestDate = %q, want the stored date to survive", meta.TestDate)
	}
	if meta.AutoActive {
		t.Error("AutoActive = true, want the stored false to survive: omitting the parameter must not turn it back on")
	}
	if got := meta.Actions["setup"]; got != "ask for the token" {
		t.Errorf("Actions[setup] = %q, want the stored action to survive", got)
	}
	if meta.Scope != "user" {
		t.Errorf("Scope = %q, want user", meta.Scope)
	}
	if len(meta.ToolScripts()) != 1 || meta.ToolScripts()[0].Body != "async () => file('x')" {
		t.Errorf("scripts = %+v, want the stored body untouched", meta.Scripts)
	}
}

// An explicitly empty value is the other half of the rule: it deletes.
func TestSaveCapClearsAFieldItIsGivenEmpty(t *testing.T) {
	h, s := mustHandler(t)
	scripts, err := json.Marshal([]ScriptMeta{{
		Name: "run", Kind: "tool", Runtime: "repl", Body: "async () => 1",
	}})
	if err != nil {
		t.Fatalf("render scripts: %v", err)
	}
	resp := h.handleSaveCap(map[string]any{
		"name": "emptied", "description": "text", "scope": "user",
		"tags": "alpha", "actions": `{"setup":"ask"}`, "scripts": string(scripts),
	})
	if resp.Error != "" {
		t.Fatalf("seed save_cap: %s", resp.Error)
	}

	resp = h.handleSaveCap(map[string]any{
		"name": "emptied", "description": "", "tags": "", "actions": "",
	})
	if resp.Error != "" {
		t.Fatalf("save_cap: %s", resp.Error)
	}

	meta := storedCapMeta(t, s, "emptied")
	if meta == nil {
		t.Fatal("cap was not stored")
	}
	if meta.Description != "" {
		t.Errorf("Description = %q, want it cleared by the explicit empty value", meta.Description)
	}
	if len(meta.Tags) != 0 {
		t.Errorf("Tags = %v, want them cleared", meta.Tags)
	}
	if len(meta.Actions) != 0 {
		t.Errorf("Actions = %v, want them cleared", meta.Actions)
	}
}

// A script of the same name keeps the fields the save does not name. A save that
// carries a new body for one script must not silently drop its sandbox profile,
// its timeout, its egress allowlist or its schema: the merge replaced the whole
// script, and normalizeScripts had already filled the missing fields with
// defaults (kind=tool, runtime=repl, derived schema).
func TestSaveCapKeepsScriptFieldsForAScriptOfTheSameName(t *testing.T) {
	h, s := mustHandler(t)
	seed := []ScriptMeta{{
		Name: "run", Kind: "tool", Runtime: "bash", Lang: "bash",
		Body: "echo one\n", Schema: `{"type":"object","properties":{"x":{"type":"string"}}}`,
		Sandbox: "standard", AllowedHosts: []string{"example.com"}, Timeout: 30,
	}}
	raw, err := json.Marshal(seed)
	if err != nil {
		t.Fatalf("render scripts: %v", err)
	}
	resp := h.handleSaveCap(map[string]any{
		"name": "script_fields", "description": "d", "scope": "user", "scripts": string(raw),
	})
	if resp.Error != "" {
		t.Fatalf("seed save_cap: %s", resp.Error)
	}

	resp = h.handleSaveCap(map[string]any{
		"name":    "script_fields",
		"scripts": `[{"name":"run","body":"echo two\n"}]`,
	})
	if resp.Error != "" {
		t.Fatalf("save_cap: %s", resp.Error)
	}

	meta := storedCapMeta(t, s, "script_fields")
	if meta == nil {
		t.Fatal("cap was not stored")
	}
	sc := meta.FindScript("run")
	if sc == nil {
		t.Fatalf("script run is gone: %+v", meta.Scripts)
	}
	if sc.Body != "echo two\n" {
		t.Errorf("Body = %q, want the new body", sc.Body)
	}
	if sc.Kind != "tool" || sc.Runtime != "bash" || sc.Lang != "bash" {
		t.Errorf("kind/runtime/lang = %q/%q/%q, want tool/bash/bash inherited", sc.Kind, sc.Runtime, sc.Lang)
	}
	if sc.Sandbox != "standard" {
		t.Errorf("Sandbox = %q, want standard to survive a save that names no profile", sc.Sandbox)
	}
	if len(sc.AllowedHosts) != 1 || sc.AllowedHosts[0] != "example.com" {
		t.Errorf("AllowedHosts = %v, want the stored allowlist to survive", sc.AllowedHosts)
	}
	if sc.Timeout != 30 {
		t.Errorf("Timeout = %d, want 30", sc.Timeout)
	}
	if sc.Schema != seed[0].Schema {
		t.Errorf("Schema = %q, want the stored schema to survive", sc.Schema)
	}
}

// The same rule on the script level: an explicitly empty value clears.
func TestSaveCapClearsScriptFieldsItIsGivenEmpty(t *testing.T) {
	h, s := mustHandler(t)
	raw, err := json.Marshal([]ScriptMeta{{
		Name: "run", Kind: "tool", Runtime: "bash", Lang: "bash", Body: "echo one\n",
		Schema: `{"type":"object"}`, Sandbox: "standard", AllowedHosts: []string{"example.com"}, Timeout: 30,
	}})
	if err != nil {
		t.Fatalf("render scripts: %v", err)
	}
	resp := h.handleSaveCap(map[string]any{
		"name": "script_emptied", "description": "d", "scope": "user", "scripts": string(raw),
	})
	if resp.Error != "" {
		t.Fatalf("seed save_cap: %s", resp.Error)
	}

	resp = h.handleSaveCap(map[string]any{
		"name":    "script_emptied",
		"scripts": `[{"name":"run","body":"echo one\n","sandbox":"","allowed_hosts":[],"timeout":0}]`,
	})
	if resp.Error != "" {
		t.Fatalf("save_cap: %s", resp.Error)
	}

	meta := storedCapMeta(t, s, "script_emptied")
	sc := meta.FindScript("run")
	if sc == nil {
		t.Fatalf("script run is gone: %+v", meta.Scripts)
	}
	if sc.Sandbox != "" {
		t.Errorf("Sandbox = %q, want it cleared by the explicit empty value", sc.Sandbox)
	}
	if len(sc.AllowedHosts) != 0 {
		t.Errorf("AllowedHosts = %v, want them cleared", sc.AllowedHosts)
	}
	if sc.Timeout != 0 {
		t.Errorf("Timeout = %d, want it cleared", sc.Timeout)
	}
}

// The daemon is where "a new cap needs a body" is decided. The MCP schema no
// longer requires the parameter, so this refusal is the only guard left.
func TestSaveCapRefusesAMetadataOnlySaveForANewName(t *testing.T) {
	h, _ := mustHandler(t)
	resp := h.handleSaveCap(map[string]any{
		"name": "brand_new_cap", "description": "no body", "scope": "user",
	})
	if resp.Error == "" {
		t.Fatal("a save without scripts created a cap that has no body")
	}
	if !strings.Contains(resp.Error, "scripts") {
		t.Errorf("error %q does not say that scripts are required for a new cap", resp.Error)
	}
}

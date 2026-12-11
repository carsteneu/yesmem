package daemon

import (
	"encoding/json"
	"strings"
	"testing"
)

// A save with an explicit project on an existing project-independent cap writes
// that project's own variant. The variant is the same cap: a field the call does not
// name keeps the value the source carries, and the publication comes with it.
// Without this the copy is empty and unpublished — and because a project row hides
// the global one of its name in the catalogue, the published tool would disappear in
// exactly the project that asked for a variant.
func TestSaveCapCopyOfAGlobalCapKeepsItsFields(t *testing.T) {
	h, s := mustHandler(t)
	target := t.TempDir()

	raw, err := json.Marshal([]ScriptMeta{{
		Name: "run", Kind: "tool", Runtime: "bash", Lang: "bash", Body: "echo one\n",
		Schema: `{"type":"object"}`, Sandbox: "standard",
	}})
	if err != nil {
		t.Fatalf("render scripts: %v", err)
	}
	resp := h.handleSaveCap(map[string]any{
		"name": "variant", "description": "the shared cap", "scope": "user",
		"tags": "alpha", "requires": "store", "tested": true, "auto_active": true,
		"expose": "tool", "actions": `{"setup":"ask"}`, "scripts": string(raw),
	})
	if resp.Error != "" {
		t.Fatalf("seed global: %s", resp.Error)
	}
	globalMeta := storedCapMeta(t, s, "variant")
	if globalMeta == nil {
		t.Fatal("the global cap was not stored")
	}

	// The copy names only its scripts: everything else is the cap's own answer.
	resp = h.handleSaveCap(map[string]any{
		"name": "variant", "project": target, "scripts": string(raw),
	})
	if resp.Error != "" {
		t.Fatalf("copy save_cap: %s", resp.Error)
	}

	rows := activeCapRows(t, s, "variant")
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want the global cap and its project variant", len(rows))
	}
	var copyMeta *CapMeta
	for _, row := range rows {
		if row.Project == target {
			meta, err := ParseCapMeta(row.Context)
			if err != nil {
				t.Fatalf("parse copy: %v", err)
			}
			copyMeta = &meta
		}
	}
	if copyMeta == nil {
		t.Fatal("the project variant was not stored")
	}
	if copyMeta.Description != "the shared cap" {
		t.Errorf("copy description = %q, want the source's", copyMeta.Description)
	}
	if got := strings.Join(copyMeta.Tags, ","); got != "alpha" {
		t.Errorf("copy tags = %q, want alpha", got)
	}
	if got := strings.Join(copyMeta.Requires, ","); got != "store" {
		t.Errorf("copy requires = %q, want store", got)
	}
	if !copyMeta.Tested || !copyMeta.AutoActive {
		t.Errorf("copy tested/auto_active = %v/%v, want true/true", copyMeta.Tested, copyMeta.AutoActive)
	}
	if copyMeta.Expose != "tool" {
		t.Errorf("copy expose = %q, want tool: an unpublished variant hides the published cap in that project", copyMeta.Expose)
	}
	if got := copyMeta.Actions["setup"]; got != "ask" {
		t.Errorf("copy actions[setup] = %q, want the source's", got)
	}

	if !catalogNames(unmarshalCatalog(t, h.handleGetCapCatalog(map[string]any{"project": target})), "variant") {
		t.Error("the catalogue of the target project does not offer the variant")
	}
}

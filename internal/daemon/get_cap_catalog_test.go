package daemon

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/carsteneu/yesmem/internal/models"
)

type capCatalogTestEntry struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Scripts     []struct {
		Name   string `json:"name"`
		Schema string `json:"schema"`
	} `json:"scripts"`
}

type capCatalogTestAnswer struct {
	Project string                `json:"project"`
	Caps    []capCatalogTestEntry `json:"caps"`
}

func seedCapScripts(t *testing.T, h *Handler, project string, meta CapMeta) {
	t.Helper()
	ctx, err := meta.ToJSON()
	if err != nil {
		t.Fatalf("marshal meta: %v", err)
	}
	if _, err := h.store.InsertLearning(&models.Learning{
		Content: meta.Name + " — " + meta.Description, Category: "cap", Source: "user_stated",
		Project: project, Context: ctx, TriggerRule: "cap:" + meta.Name,
	}); err != nil {
		t.Fatalf("insert cap: %v", err)
	}
}

func toolScript(name, schema string) ScriptMeta {
	return ScriptMeta{Name: name, Kind: "tool", Runtime: "repl", Lang: "javascript", Body: "async ({q}) => ({q});", Schema: schema}
}

func unmarshalCatalog(t *testing.T, resp Response) capCatalogTestAnswer {
	t.Helper()
	if resp.Error != "" {
		t.Fatalf("unexpected error: %s", resp.Error)
	}
	var answer capCatalogTestAnswer
	if err := json.Unmarshal(resp.Result, &answer); err != nil {
		t.Fatalf("unmarshal catalog: %v", err)
	}
	return answer
}

// TestHandleGetCapCatalogCarriesOnlyToolScripts pins the shape the caps MCP
// server builds its tools from: one entry per visible cap, only kind=tool
// scripts, and the schema that the client needs to call the cap. A handler is
// not callable on its own, so it must not surface as a tool.
func TestHandleGetCapCatalogCarriesOnlyToolScripts(t *testing.T) {
	h, _ := mustHandler(t)
	schema := `{"type":"object","properties":{"q":{"type":"string"}}}`
	seedCapScripts(t, h, "", CapMeta{Expose: "tool",
		Name:        "catalog_demo",
		Description: "Demo cap",
		Scripts: []ScriptMeta{
			toolScript("catalog_demo_fetch", schema),
			{Name: "catalog_demo_followup", Kind: "handler", Runtime: "repl", Lang: "javascript", Body: "({}) => ({})"},
		},
	})

	entries := unmarshalCatalog(t, h.handleGetCapCatalog(map[string]any{}))
	if len(entries.Caps) != 1 {
		t.Fatalf("expected 1 entry, got %d: %+v", len(entries.Caps), entries.Caps)
	}
	e := entries.Caps[0]
	if e.Name != "catalog_demo" || e.Description != "Demo cap" {
		t.Errorf("entry = %+v, want name catalog_demo with its description", e)
	}
	if len(e.Scripts) != 1 || e.Scripts[0].Name != "catalog_demo_fetch" {
		t.Fatalf("scripts = %+v, want only the tool script", e.Scripts)
	}
	if e.Scripts[0].Schema != schema {
		t.Errorf("schema = %q, want %q", e.Scripts[0].Schema, schema)
	}
}

// TestHandleGetCapCatalogOmitsCapsWithoutToolScripts keeps a handler-only cap out
// of the catalogue: there is nothing to call.
func TestHandleGetCapCatalogOmitsCapsWithoutToolScripts(t *testing.T) {
	h, _ := mustHandler(t)
	seedCapScripts(t, h, "", CapMeta{Expose: "tool",
		Name: "catalog_handler_only",
		Scripts: []ScriptMeta{
			{Name: "catalog_handler_only", Kind: "handler", Runtime: "repl", Lang: "javascript", Body: "({}) => ({})"},
		},
	})

	if entries := unmarshalCatalog(t, h.handleGetCapCatalog(map[string]any{})); len(entries.Caps) != 0 {
		t.Errorf("a handler-only cap reached the catalogue: %+v", entries.Caps)
	}
}

// TestHandleGetCapCatalogHidesRetiredCaps mirrors get_caps: a retired name stays
// out even while its row is still active.
func TestHandleGetCapCatalogHidesRetiredCaps(t *testing.T) {
	h, _ := mustHandler(t)
	seedCapScripts(t, h, "", CapMeta{Expose: "tool", Name: "rule_guard", Scripts: []ScriptMeta{toolScript("rule_guard", "{}")}})

	if entries := unmarshalCatalog(t, h.handleGetCapCatalog(map[string]any{})); len(entries.Caps) != 0 {
		t.Errorf("a retired cap reached the catalogue: %+v", entries.Caps)
	}
}

// TestHandleGetCapCatalogPrefersTheCallersOwnRow pins the same answer get_caps
// and execute_cap give: inside a project, the project's row of a name wins over
// the global one, so the tool that is offered is the tool that would run.
func TestHandleGetCapCatalogPrefersTheCallersOwnRow(t *testing.T) {
	h, _ := mustHandler(t)
	project := t.TempDir()
	seedCapScripts(t, h, "", CapMeta{Expose: "tool", Name: "catalog_shadow", Description: "global", Scripts: []ScriptMeta{toolScript("catalog_shadow", "{}")}})
	seedCapScripts(t, h, project, CapMeta{Expose: "tool", Name: "catalog_shadow", Description: "own", Scripts: []ScriptMeta{toolScript("catalog_shadow", "{}")}})

	entries := unmarshalCatalog(t, h.handleGetCapCatalog(map[string]any{"project": project}))
	if entries.Project != project {
		t.Errorf("answer names project %q, want the caller's %q — the client has to pin it", entries.Project, project)
	}
	if len(entries.Caps) != 1 || entries.Caps[0].Description != "own" {
		t.Fatalf("catalogue inside the project = %+v, want exactly the project's own row", entries.Caps)
	}
}

// TestHandleGetCapCatalogHidesAnotherProjectsCap is the fail-closed half: a row
// bound to a different repository must not become a tool for this caller.
func TestHandleGetCapCatalogHidesAnotherProjectsCap(t *testing.T) {
	h, _ := mustHandler(t)
	own, foreign := t.TempDir(), t.TempDir()
	seedCapScripts(t, h, own, CapMeta{Expose: "tool", Name: "catalog_own", Scripts: []ScriptMeta{toolScript("catalog_own", "{}")}})
	seedCapScripts(t, h, foreign, CapMeta{Expose: "tool", Name: "catalog_foreign", Scripts: []ScriptMeta{toolScript("catalog_foreign", "{}")}})

	entries := unmarshalCatalog(t, h.handleGetCapCatalog(map[string]any{"project": own}))
	if len(entries.Caps) != 1 || entries.Caps[0].Name != "catalog_own" {
		t.Errorf("catalogue = %+v, want only the caller's own cap", entries.Caps)
	}
}

// TestHandleGetCapCatalogWithoutProjectKeepsGlobalCaps is the fail-closed case:
// with no project to pin, a project-bound row can never be executed, so it must
// not be published — its names, description and schema belong to another
// repository.
func TestHandleGetCapCatalogWithoutProjectKeepsGlobalCaps(t *testing.T) {
	h, _ := mustHandler(t)
	seedCapScripts(t, h, "", CapMeta{Expose: "tool", Name: "catalog_global", Scripts: []ScriptMeta{toolScript("catalog_global", "{}")}})
	seedCapScripts(t, h, t.TempDir(), CapMeta{Expose: "tool", Name: "catalog_bound", Scripts: []ScriptMeta{toolScript("catalog_bound", "{}")}})

	entries := unmarshalCatalog(t, h.handleGetCapCatalog(map[string]any{}))
	if entries.Project != "" {
		t.Errorf("answer names project %q without a caller project", entries.Project)
	}
	if len(entries.Caps) != 1 || entries.Caps[0].Name != "catalog_global" {
		t.Errorf("catalogue = %+v, want only the global cap", entries.Caps)
	}
}

// TestHandleGetCapCatalogOmitsScriptBodies guards the payload: the catalogue is
// polled repeatedly, so it carries names and schemas, never the code.
func TestHandleGetCapCatalogOmitsScriptBodies(t *testing.T) {
	h, _ := mustHandler(t)
	body := "async ({q}) => ({q, marker: 'body-must-not-travel'});"
	seedCapScripts(t, h, "", CapMeta{Expose: "tool",
		Name:    "catalog_body",
		Scripts: []ScriptMeta{{Name: "catalog_body", Kind: "tool", Runtime: "repl", Lang: "javascript", Body: body, Schema: "{}"}},
	})

	resp := h.handleGetCapCatalog(map[string]any{})
	if resp.Error != "" {
		t.Fatalf("unexpected error: %s", resp.Error)
	}
	if strings.Contains(string(resp.Result), "body-must-not-travel") {
		t.Errorf("catalogue carries the script body: %s", resp.Result)
	}
}

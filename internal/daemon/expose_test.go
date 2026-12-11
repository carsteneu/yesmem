package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carsteneu/yesmem/internal/capfile"
)

// exposeTestCapSrc is a CAP.md whose frontmatter carries an expose line.
func exposeTestCapSrc(expose string) string {
	front := "---\nname: sample_tool\ndescription: \"Sample tool\"\n"
	if expose != "" {
		front += "expose: " + expose + "\n"
	}
	front += "---\n"
	return front + `
## Purpose
A cap that exists to be parsed.

## Scripts

### run
kind: tool

` + "```javascript\nasync () => ({ ok: true })\n```" + `
`
}

// TestCapFileToParamsCarriesExpose: the disk format is the source of the field.
// Without this the exposure set in a CAP.md would never reach the DB row and the
// next export would drop it again.
func TestCapFileToParamsCarriesExpose(t *testing.T) {
	cf, err := capfile.Parse([]byte(exposeTestCapSrc("tool")))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	params := CapFileToParams(*cf)
	if got := stringOr(params, "expose", ""); got != "tool" {
		t.Errorf("params expose = %q, want tool", got)
	}

	plain, err := capfile.Parse([]byte(exposeTestCapSrc("")))
	if err != nil {
		t.Fatalf("parse plain: %v", err)
	}
	if got := stringOr(CapFileToParams(*plain), "expose", ""); got != "" {
		t.Errorf("params expose for an unexposed file = %q, want empty", got)
	}
}

// TestCapMetaToCapFileCarriesExpose is the conversion step of the export
// direction: the metadata the row holds reaches the disk format. Whether the file
// is then written is WriteCapToDisk's question, tested below.
func TestCapMetaToCapFileCarriesExpose(t *testing.T) {
	meta := CapMeta{
		Name:        "sample_tool",
		Description: "Sample tool",
		Expose:      "tool",
		Scripts:     []ScriptMeta{toolScript("run", `{"type":"object","properties":{}}`)},
	}
	cf := CapMetaToCapFile(meta, "global", ProfileStandard, false)
	if cf.Expose != "tool" {
		t.Errorf("CapFile.Expose = %q, want tool", cf.Expose)
	}
	if !strings.Contains(string(capfile.Render(&cf)), "\nexpose: tool\n") {
		t.Errorf("rendered CAP.md lost the expose line:\n%s", capfile.Render(&cf))
	}
}

// TestWriteCapToDiskWritesExpose is the export leg that reaches the disk: a row
// that is published hands the file the line, and the next import reads it back.
// Without it, exposure would last only until the next start.
func TestWriteCapToDiskWritesExpose(t *testing.T) {
	dir := t.TempDir()
	meta := CapMeta{
		Name:        "export_cap",
		Description: "published",
		Expose:      "tool",
		Scripts: []ScriptMeta{{
			Name: "run", Kind: "tool", Runtime: "repl", Lang: "javascript",
			Body: "async () => ({})", Schema: `{"type":"object","properties":{}}`,
		}},
	}
	if err := WriteCapToDisk(meta, "", dir, nil, ProfileStandard, false); err != nil {
		t.Fatalf("WriteCapToDisk: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "export_cap", "CAP.md"))
	if err != nil {
		t.Fatalf("read CAP.md: %v", err)
	}
	if !strings.Contains(string(data), "\nexpose: tool\n") {
		t.Errorf("CAP.md carries no expose line:\n%s", data)
	}
	back, err := capfile.Parse(data)
	if err != nil {
		t.Fatalf("parse written CAP.md: %v", err)
	}
	if back.Expose != "tool" {
		t.Errorf("re-parsed expose = %q, want tool", back.Expose)
	}
}

// TestParseCapMetaRefusesUnknownExpose: the stored metadata is the second reader
// of the value (the catalogue asks it on every poll). A row that carries something
// other than tool must not read as published, and it must not read as unpublished
// either — it is refused, like an unknown scope.
func TestParseCapMetaRefusesUnknownExpose(t *testing.T) {
	raw := `{"cap_name":"sample_tool","cap_scripts":[{"name":"run","kind":"tool","runtime":"repl","body":"x()"}],"cap_expose":"yes"}`
	if _, err := ParseCapMeta(raw); err == nil || !strings.Contains(err.Error(), "expose") {
		t.Fatalf("ParseCapMeta accepted cap_expose=yes: %v", err)
	}
}

// TestHandleSaveCapStoresExpose is the write path of the field: a save that names
// expose: tool lands it on the row the catalogue reads.
func TestHandleSaveCapStoresExpose(t *testing.T) {
	h, _ := mustHandler(t)
	resp := h.handleSaveCap(map[string]any{
		"name":        "sample_tool",
		"description": "Sample tool",
		"scripts":     `[{"name":"run","kind":"tool","runtime":"repl","body":"async () => ({})"}]`,
		"project":     "global",
		"expose":      "tool",
	})
	if resp.Error != "" {
		t.Fatalf("save: %s", resp.Error)
	}
	meta := savedCapMeta(t, h, "sample_tool", "global")
	if meta.Expose != "tool" {
		t.Errorf("stored expose = %q, want tool", meta.Expose)
	}
}

// TestHandleSaveCapInheritsExposeWhenTheSaveOmitsIt: an edit that does not speak
// about publishing (the auto-correct pass, a repair via execute-adjacent paths)
// must not silently withdraw a published tool. Only an explicit value changes it.
func TestHandleSaveCapInheritsExposeWhenTheSaveOmitsIt(t *testing.T) {
	h, _ := mustHandler(t)
	first := h.handleSaveCap(map[string]any{
		"name":        "sample_tool",
		"description": "Sample tool",
		"scripts":     `[{"name":"run","kind":"tool","runtime":"repl","body":"async () => ({})"}]`,
		"project":     "global",
		"expose":      "tool",
	})
	if first.Error != "" {
		t.Fatalf("first save: %s", first.Error)
	}
	second := h.handleSaveCap(map[string]any{
		"name":        "sample_tool",
		"description": "Sample tool",
		"scripts":     `[{"name":"run","kind":"tool","runtime":"repl","body":"async () => ({ ok: 1 })"}]`,
		"project":     "global",
	})
	if second.Error != "" {
		t.Fatalf("second save: %s", second.Error)
	}
	if meta := savedCapMeta(t, h, "sample_tool", "global"); meta.Expose != "tool" {
		t.Errorf("stored expose after an edit without the param = %q, want tool (inherited)", meta.Expose)
	}
}

// TestHandleSaveCapWithdrawsExposeOnExplicitEmpty is the other direction: the
// caller that says expose: "" means it, so the cap leaves the tool catalogue.
func TestHandleSaveCapWithdrawsExposeOnExplicitEmpty(t *testing.T) {
	h, _ := mustHandler(t)
	if resp := h.handleSaveCap(map[string]any{
		"name":        "sample_tool",
		"description": "Sample tool",
		"scripts":     `[{"name":"run","kind":"tool","runtime":"repl","body":"async () => ({})"}]`,
		"project":     "global",
		"expose":      "tool",
	}); resp.Error != "" {
		t.Fatalf("first save: %s", resp.Error)
	}
	if resp := h.handleSaveCap(map[string]any{
		"name":        "sample_tool",
		"description": "Sample tool",
		"scripts":     `[{"name":"run","kind":"tool","runtime":"repl","body":"async () => ({})"}]`,
		"project":     "global",
		"expose":      "",
	}); resp.Error != "" {
		t.Fatalf("second save: %s", resp.Error)
	}
	if meta := savedCapMeta(t, h, "sample_tool", "global"); meta.Expose != "" {
		t.Errorf("stored expose after explicit empty = %q, want empty", meta.Expose)
	}
}

// TestHandleSaveCapRefusesUnknownExpose keeps the write path as strict as the
// parser: one value publishes, everything else is an error and not a silent
// "not published".
func TestHandleSaveCapRefusesUnknownExpose(t *testing.T) {
	h, _ := mustHandler(t)
	resp := h.handleSaveCap(map[string]any{
		"name":        "sample_tool",
		"description": "Sample tool",
		"scripts":     `[{"name":"run","kind":"tool","runtime":"repl","body":"async () => ({})"}]`,
		"project":     "global",
		"expose":      "yes",
	})
	if resp.Error == "" || !strings.Contains(resp.Error, "expose") {
		t.Fatalf("save_cap accepted expose=yes: error=%q", resp.Error)
	}
}

// savedCapMeta reads the active row of name bound to exactly project ("" for the
// project-independent row) and returns its metadata. The rows are scanned rather
// than filtered: GetActiveLearnings compares canonical projects, which is a
// different question than "which row is bound to this path".
func savedCapMeta(t *testing.T, h *Handler, name, project string) CapMeta {
	t.Helper()
	rows, err := h.store.GetActiveLearnings("cap", "", "", "", 0)
	if err != nil {
		t.Fatalf("get caps: %v", err)
	}
	for _, l := range rows {
		meta, err := ParseCapMeta(l.Context)
		if err != nil {
			continue
		}
		if meta.Name == name && l.Project == project {
			return meta
		}
	}
	t.Fatalf("cap %q not found in project %q", name, project)
	return CapMeta{}
}

// TestCapsExposureSummaryCountsWhatTheCatalogueWouldOffer is the startup answer:
// how many caps carry something callable, and how many of those are published. A
// handler-only cap is not callable, a retired one is nothing, and an unexposed one
// counts as callable-but-unpublished — that is the state the startup line reports.
func TestCapsExposureSummaryCountsWhatTheCatalogueWouldOffer(t *testing.T) {
	h, _ := mustHandler(t)
	seedCapScripts(t, h, "", CapMeta{
		Name: "published_one", Expose: "tool",
		Scripts: []ScriptMeta{toolScript("run", "{}")},
	})
	seedCapScripts(t, h, "", CapMeta{
		Name:    "unpublished_one",
		Scripts: []ScriptMeta{toolScript("run", "{}")},
	})
	seedCapScripts(t, h, "", CapMeta{
		Name:    "handler_only",
		Scripts: []ScriptMeta{{Name: "h", Kind: "handler", Runtime: "repl", Lang: "javascript", Body: "({}) => ({})"}},
	})
	seedCapScripts(t, h, "", CapMeta{
		Name: "rule_guard", Expose: "tool",
		Scripts: []ScriptMeta{toolScript("run", "{}")},
	})

	callable, published, err := h.capsExposureSummary()
	if err != nil {
		t.Fatalf("summary: %v", err)
	}
	if callable != 2 || published != 1 {
		t.Errorf("callable=%d published=%d, want 2 and 1 (retired and handler-only do not count)", callable, published)
	}
}

// TestGetCapCatalogPublishesOnlyExposedCaps is the gate itself: the caps MCP
// server builds one tool per catalogue entry, so an unexposed cap must not appear
// — it stays reachable through execute_cap, which is a different surface.
func TestGetCapCatalogPublishesOnlyExposedCaps(t *testing.T) {
	h, _ := mustHandler(t)
	seedCapScripts(t, h, "", CapMeta{
		Name: "published_tool", Description: "published",
		Expose:  "tool",
		Scripts: []ScriptMeta{toolScript("run", `{"type":"object","properties":{}}`)},
	})
	seedCapScripts(t, h, "", CapMeta{
		Name: "internal_tool", Description: "not published",
		Scripts: []ScriptMeta{toolScript("run", `{"type":"object","properties":{}}`)},
	})

	answer := unmarshalCatalog(t, h.handleGetCapCatalog(map[string]any{}))
	var names []string
	for _, entry := range answer.Caps {
		names = append(names, entry.Name)
	}
	if len(names) != 1 || names[0] != "published_tool" {
		t.Fatalf("catalogue = %v, want [published_tool]: only an exposed cap becomes a tool", names)
	}
}

// TestGetCapCatalogHidesTheGlobalCapBehindAnUnexposedOwnRow: a project row
// shadows the global row of its name for execute_cap. The catalogue must answer
// with the same resolution — if it offered the exposed global cap while the
// caller's own unexposed row is what would run, the tool's description and schema
// would belong to a body nobody executes (the YM-359 rule this function states
// for the script filter).
func TestGetCapCatalogHidesTheGlobalCapBehindAnUnexposedOwnRow(t *testing.T) {
	h, _ := mustHandler(t)
	project := t.TempDir()
	seedCapScripts(t, h, "", CapMeta{
		Name: "shadowed_tool", Description: "global, published",
		Expose:  "tool",
		Scripts: []ScriptMeta{toolScript("run", `{"type":"object","properties":{}}`)},
	})
	seedCapScripts(t, h, project, CapMeta{
		Name: "shadowed_tool", Description: "own, not published",
		Scripts: []ScriptMeta{toolScript("run", `{"type":"object","properties":{}}`)},
	})

	answer := unmarshalCatalog(t, h.handleGetCapCatalog(map[string]any{"project": project}))
	if len(answer.Caps) != 0 {
		t.Fatalf("catalogue = %+v, want nothing: the caller's own row shadows the global one and is not published", answer.Caps)
	}
}

// TestGetCapCatalogAnswerIsStableForAClient keeps the wire shape: the client pins
// the answered project on every call, so the filtered catalogue still has to name
// it.
func TestGetCapCatalogAnswerIsStableForAClient(t *testing.T) {
	h, _ := mustHandler(t)
	seedCapScripts(t, h, "", CapMeta{
		Name: "published_tool", Description: "published",
		Expose:  "tool",
		Scripts: []ScriptMeta{toolScript("run", `{"type":"object","properties":{}}`)},
	})
	resp := h.handleGetCapCatalog(map[string]any{})
	if resp.Error != "" {
		t.Fatalf("catalog: %s", resp.Error)
	}
	var raw struct {
		Caps []struct {
			Scripts []struct {
				Schema string `json:"schema"`
			} `json:"scripts"`
		} `json:"caps"`
	}
	if err := json.Unmarshal(resp.Result, &raw); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(raw.Caps) != 1 || len(raw.Caps[0].Scripts) != 1 {
		t.Fatalf("catalogue shape changed: %s", string(resp.Result))
	}
}

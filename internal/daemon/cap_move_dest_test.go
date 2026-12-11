package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carsteneu/yesmem/internal/capfile"
)

// Moving onto a name that already lives in the destination would retire that row
// with the source's body — a silent overwrite of another project's cap. The move
// refuses instead of deciding which body wins.
func TestMoveCapRefusesToOverwriteTheDestinationsCap(t *testing.T) {
	h, s := mustHandler(t)
	target := t.TempDir()

	globalScripts, err := json.Marshal([]ScriptMeta{{
		Name: "run", Kind: "tool", Runtime: "bash", Lang: "bash", Body: "echo source\n",
		Schema: `{"type":"object"}`, Sandbox: "standard",
	}})
	if err != nil {
		t.Fatalf("render scripts: %v", err)
	}
	resp := h.handleSaveCap(map[string]any{
		"name": "clash", "description": "the source", "scope": "user", "scripts": string(globalScripts),
	})
	if resp.Error != "" {
		t.Fatalf("seed global: %s", resp.Error)
	}
	localScripts, err := json.Marshal([]ScriptMeta{{
		Name: "run", Kind: "tool", Runtime: "bash", Lang: "bash", Body: "echo local\n",
		Schema: `{"type":"object"}`, Sandbox: "standard",
	}})
	if err != nil {
		t.Fatalf("render scripts: %v", err)
	}
	resp = h.handleSaveCap(map[string]any{
		"name": "clash", "description": "the destination's own cap", "project": target, "scripts": string(localScripts),
	})
	if resp.Error != "" {
		t.Fatalf("seed project cap: %s", resp.Error)
	}

	resp = h.handleMoveCap(map[string]any{"name": "clash", "to_project": target})
	if resp.Error == "" {
		t.Fatal("move_cap overwrote the cap that already lived in the destination")
	}

	rows := activeCapRows(t, s, "clash")
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want both rows untouched", len(rows))
	}
	for _, row := range rows {
		meta, err := ParseCapMeta(row.Context)
		if err != nil {
			t.Fatalf("parse row: %v", err)
		}
		body := ""
		if sc := meta.FindScript("run"); sc != nil {
			body = sc.Body
		}
		switch {
		case row.Project == "" && body != "echo source\n":
			t.Errorf("the global row's body changed: %q", body)
		case row.Project == target && body != "echo local\n":
			t.Errorf("the destination's body changed: %q", body)
		}
	}
}

// The rule that refuses a generic name guards NEW caps. A shipped cap called
// "sync" already exists, so moving it into the project it belongs to must not be
// answered with "pick another name": that name is not the caller's invention, and
// renaming it would break every job and script that calls it.
func TestMoveCapMovesAShippedCapWithAGenericName(t *testing.T) {
	h, _ := mustHandler(t)
	h.capsDir = t.TempDir()
	proj := t.TempDir()

	body := []byte("---\nname: sync\ndescription: \"pushes a mirror\"\nversion: 5\nscope: user\n---\n\n## Purpose\n\nd\n\n## Scripts\n\n### sync\nkind: tool\nschema: {\"type\":\"object\"}\nsandbox: standard\n\n```javascript\nasync () => 1;\n```\n")
	dir := filepath.Join(h.capsDir, "sync")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("create cap dir: %v", err)
	}
	capPath := filepath.Join(dir, "CAP.md")
	if err := os.WriteFile(capPath, body, 0o600); err != nil {
		t.Fatalf("write cap: %v", err)
	}
	cf, err := capfile.Parse(body)
	if err != nil {
		t.Fatalf("parse fixture: %v", err)
	}
	if resp := h.handleSaveCapFrom(CapFileToParams(*cf), capPath); resp.Error != "" {
		t.Fatalf("import: %s", resp.Error)
	}

	resp := h.handleMoveCap(map[string]any{"name": "sync", "to_project": proj})
	if resp.Error != "" {
		t.Fatalf("move_cap refused a shipped name as if the caller had invented it: %s", resp.Error)
	}
	if strings.Contains(resp.Error, "too generic") {
		t.Fatalf("move_cap answered with the creation rule")
	}
}

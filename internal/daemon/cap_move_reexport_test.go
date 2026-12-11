package daemon

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/carsteneu/yesmem/internal/capfile"
	"github.com/carsteneu/yesmem/internal/textutil"
)

// The move has to end with a file that follows the new binding. The save inside the
// move cannot do it: while it runs, the source row is still active, so the name has
// two bindings and the export keeps its hands off the file (correctly — see
// TestExportLeavesTheFileAloneWhileANameLivesInBothBindings). After the source row
// is retired the move re-exports, and this is the state that needs it most: a row
// whose version trails the delivered body (a legacy row at 0 against a body at 604)
// would otherwise be skipped by the version gate and the next start would import the
// user-scope file back as a global cap.
func TestMoveCapRewritesTheFileWhenTheRowTrailedTheBody(t *testing.T) {
	h, s := mustHandler(t)
	h.capsDir = t.TempDir()
	proj := t.TempDir()

	body := []byte("---\nname: legacy_shipped\ndescription: \"delivered\"\nversion: 604\nscope: user\nauto_active: true\n---\n\n## Purpose\n\nd\n\n## Scripts\n\n### run\nkind: tool\nschema: {\"type\":\"object\"}\nsandbox: standard\n\n```javascript\nasync () => 1;\n```\n")
	dir := filepath.Join(h.capsDir, "legacy_shipped")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("create cap dir: %v", err)
	}
	capPath := filepath.Join(dir, "CAP.md")
	if err := os.WriteFile(capPath, body, 0o600); err != nil {
		t.Fatalf("write cap: %v", err)
	}
	manifest := "caps:\n  - name: legacy_shipped\n    derived_from_hash: " + textutil.BodyDigest(body) + "\n    revision: 1\n"
	if err := os.WriteFile(filepath.Join(h.capsDir, capfile.ManifestFileName), []byte(manifest), 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}

	// A legacy row: version 0, no import watermark, so its counter trails the body.
	seedCapMeta(t, s, CapMeta{
		Name: "legacy_shipped", Description: "delivered", Version: 0,
		Scripts: []ScriptMeta{{
			Name: "run", Kind: "tool", Runtime: "repl", Lang: "javascript",
			Body: "async () => 1;", Schema: `{"type":"object"}`, Sandbox: "standard",
		}},
	}, "")

	resp := h.handleMoveCap(map[string]any{"name": "legacy_shipped", "to_project": proj})
	if resp.Error != "" {
		t.Fatalf("move_cap: %s", resp.Error)
	}

	got, err := os.ReadFile(capPath)
	if err != nil {
		t.Fatalf("read exported cap: %v", err)
	}
	diskCF, err := capfile.Parse(got)
	if err != nil {
		t.Fatalf("exported cap does not parse: %v\n%s", err, got)
	}
	if diskCF.Scope != "project" {
		t.Fatalf("exported scope = %q, want project: the version gate skipped the rewrite and the next start imports the file as a global cap", diskCF.Scope)
	}

	SyncCapsFromDisk(h, h.capsDir, "")
	rows := activeCapRows(t, s, "legacy_shipped")
	if len(rows) != 1 || rows[0].Project != proj {
		t.Errorf("rows after the sync = %d (project %q), want only the project-bound row", len(rows), rows[0].Project)
	}
}

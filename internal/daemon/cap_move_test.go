package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carsteneu/yesmem/internal/capfile"
	"github.com/carsteneu/yesmem/internal/models"
	"github.com/carsteneu/yesmem/internal/repo"
	"github.com/carsteneu/yesmem/internal/storage"
	"github.com/carsteneu/yesmem/internal/textutil"
)

// Moving a cap is its own operation: a global cap becomes the project's cap, the
// old row is retired instead of being shadowed by a copy, and every field travels
// with it. save_cap with an explicit project writes a copy and leaves the global
// cap live, which is the right answer for a copy and the wrong one for a move.
func TestMoveCapMovesAGlobalCapIntoAProject(t *testing.T) {
	h, s := mustHandler(t)
	proj := repo.RootOrSelf(t.TempDir())

	raw, err := json.Marshal([]ScriptMeta{{
		Name: "run", Kind: "tool", Runtime: "bash", Lang: "bash",
		Body: "echo hi\n", Schema: `{"type":"object"}`, Sandbox: "standard",
	}})
	if err != nil {
		t.Fatalf("render scripts: %v", err)
	}
	resp := h.handleSaveCap(map[string]any{
		"name": "movable", "description": "travels", "scope": "user",
		"tags": "alpha,beta", "expose": "tool", "actions": `{"setup":"ask"}`,
		"scripts": string(raw),
	})
	if resp.Error != "" {
		t.Fatalf("seed save_cap: %s", resp.Error)
	}

	resp = h.handleMoveCap(map[string]any{"name": "movable", "to_project": proj})
	if resp.Error != "" {
		t.Fatalf("move_cap: %s", resp.Error)
	}

	rows := activeCapRows(t, s, "movable")
	if len(rows) != 1 {
		t.Fatalf("active rows = %d, want one: the global row must be retired, not shadowed", len(rows))
	}
	if rows[0].Project != proj {
		t.Errorf("row project = %q, want %q", rows[0].Project, proj)
	}
	meta := storedCapMeta(t, s, "movable")
	if meta == nil {
		t.Fatal("the cap vanished")
	}
	if meta.Expose != "tool" {
		t.Errorf("Expose = %q, want tool to survive the move", meta.Expose)
	}
	if meta.Description != "travels" {
		t.Errorf("Description = %q, want it to survive", meta.Description)
	}
	if got := strings.Join(meta.Tags, ","); got != "alpha,beta" {
		t.Errorf("Tags = %q, want alpha,beta", got)
	}
	if got := meta.Actions["setup"]; got != "ask" {
		t.Errorf("Actions[setup] = %q, want it to survive", got)
	}
	if sc := meta.FindScript("run"); sc == nil || sc.Sandbox != "standard" || sc.Body != "echo hi\n" {
		t.Errorf("scripts = %+v, want the body and its sandbox profile", meta.Scripts)
	}

	// The publication follows the binding: the tool is offered in the project and
	// nowhere else.
	if !catalogNames(unmarshalCatalog(t, h.handleGetCapCatalog(map[string]any{"project": proj})), "movable") {
		t.Error("the catalog of the target project does not offer the moved cap")
	}
	if catalogNames(unmarshalCatalog(t, h.handleGetCapCatalog(map[string]any{})), "movable") {
		t.Error("the catalog without a project still offers a project-bound cap")
	}
}

// catalogNames reports whether the catalogue answer offers a cap of that name.
func catalogNames(answer capCatalogTestAnswer, name string) bool {
	for _, entry := range answer.Caps {
		if entry.Name == name {
			return true
		}
	}
	return false
}

func activeCapRows(t *testing.T, s *storage.Store, name string) []models.Learning {
	t.Helper()
	learnings, err := s.GetActiveLearnings("cap", "", "", "", 0)
	if err != nil {
		t.Fatalf("GetActiveLearnings: %v", err)
	}
	var out []models.Learning
	for _, l := range learnings {
		meta, err := ParseCapMeta(l.Context)
		if err != nil || meta.Name != name {
			continue
		}
		out = append(out, l)
	}
	return out
}

// An unsandboxed script may not live on a project-bound cap (the parser and
// save_cap both refuse it), so a move that would create that state has to fail
// and say why rather than persist a row the run paths will not execute.
func TestMoveCapRefusesAnUnsandboxedScript(t *testing.T) {
	h, s := mustLockedHandler(t)
	proj := repo.RootOrSelf(t.TempDir())

	raw, err := json.Marshal([]ScriptMeta{{
		Name: "run", Kind: "tool", Runtime: "repl", Body: "async () => 1", Sandbox: "none",
	}})
	if err != nil {
		t.Fatalf("render scripts: %v", err)
	}
	resp := h.handleSaveCap(map[string]any{
		"name": "unsandboxed", "description": "d", "scope": "user", "scripts": string(raw),
	})
	if resp.Error != "" {
		t.Fatalf("seed save_cap: %s", resp.Error)
	}

	resp = h.handleMoveCap(map[string]any{"name": "unsandboxed", "to_project": proj})
	if resp.Error == "" {
		t.Fatal("move_cap stored an unsandboxed script on a project-bound cap")
	}
	if !strings.Contains(resp.Error, "sandbox") || !strings.Contains(resp.Error, "scope") {
		t.Errorf("error %q must name the sandbox lock and the way out (scope=user)", resp.Error)
	}

	rows := activeCapRows(t, s, "unsandboxed")
	if len(rows) != 1 || rows[0].Project != "" {
		t.Errorf("rows = %d (project %q), want the unchanged global row", len(rows), rows[0].Project)
	}
}

// A cap bound to a project the caller does not name is out of reach: the resolution
// is the one execute_cap uses, so only the caller's own rows and the global ones
// answer. The destination is a different question and may be another project.
func TestMoveCapRefusesAForeignCap(t *testing.T) {
	h, _ := mustHandler(t)
	owner, other := t.TempDir(), t.TempDir()

	raw, err := json.Marshal([]ScriptMeta{{
		Name: "run", Kind: "tool", Runtime: "bash", Lang: "bash", Body: "echo hi\n",
		Schema: `{"type":"object"}`, Sandbox: "standard",
	}})
	if err != nil {
		t.Fatalf("render scripts: %v", err)
	}
	resp := h.handleSaveCap(map[string]any{
		"name": "owned_elsewhere", "description": "d", "project": owner, "scripts": string(raw),
	})
	if resp.Error != "" {
		t.Fatalf("seed save_cap: %s", resp.Error)
	}

	resp = h.handleMoveCap(map[string]any{"name": "owned_elsewhere", "to_project": other, "project": other})
	if resp.Error == "" {
		t.Fatal("move_cap moved a cap that belongs to another project")
	}
}

// A destination that does not exist is a typo, and a move retires the source row:
// the cap would be bound to a path no checkout ever matches and would be
// unreachable everywhere. Refused before anything is written.
func TestMoveCapRefusesANonexistentTarget(t *testing.T) {
	h, s := mustHandler(t)
	raw, err := json.Marshal([]ScriptMeta{{
		Name: "run", Kind: "tool", Runtime: "bash", Lang: "bash", Body: "echo hi\n",
		Schema: `{"type":"object"}`, Sandbox: "standard",
	}})
	if err != nil {
		t.Fatalf("render scripts: %v", err)
	}
	resp := h.handleSaveCap(map[string]any{
		"name": "typo_target", "description": "d", "scope": "user", "scripts": string(raw),
	})
	if resp.Error != "" {
		t.Fatalf("seed save_cap: %s", resp.Error)
	}

	missing := filepath.Join(t.TempDir(), "does-not-exist")
	resp = h.handleMoveCap(map[string]any{"name": "typo_target", "to_project": missing})
	if resp.Error == "" {
		t.Fatal("move_cap bound the cap to a path that does not exist")
	}
	if !strings.Contains(resp.Error, "directory") {
		t.Errorf("error %q does not say that the target is not a directory", resp.Error)
	}
	rows := activeCapRows(t, s, "typo_target")
	if len(rows) != 1 || rows[0].Project != "" {
		t.Errorf("rows = %d (project %q), want the unchanged global row", len(rows), rows[0].Project)
	}
}

// The exported CAP.md is what a restart reads back, and its scope line decides
// which row the import may supersede. A file the installer delivered is kept by
// WriteCapToDisk (it is the body this installation was given), so moving such a
// cap would leave a scope: user file behind that undoes the move at the next
// start. The binding is not part of the body, so the file is rewritten.
func TestMoveCapRewritesTheExportedBodySoTheNextSyncCannotUndoIt(t *testing.T) {
	h, s := mustHandler(t)
	h.capsDir = t.TempDir()
	proj := repo.RootOrSelf(t.TempDir())

	body := []byte("---\nname: bundled_like\ndescription: \"shipped body\"\nversion: 7\nscope: user\nexpose: tool\nauto_active: true\n---\n\n## Purpose\n\nd\n\n## Scripts\n\n### run\nkind: tool\nschema: {\"type\":\"object\"}\nsandbox: standard\n\n```javascript\nasync () => 1;\n```\n")
	dir := filepath.Join(h.capsDir, "bundled_like")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("create cap dir: %v", err)
	}
	capPath := filepath.Join(dir, "CAP.md")
	if err := os.WriteFile(capPath, body, 0o600); err != nil {
		t.Fatalf("write cap: %v", err)
	}
	// The installation's manifest vouches for exactly this body: this is the state
	// of every cap the installer delivered.
	manifest := "caps:\n  - name: bundled_like\n    derived_from_hash: " + textutil.BodyDigest(body) + "\n    revision: 1\n"
	if err := os.WriteFile(filepath.Join(h.capsDir, capfile.ManifestFileName), []byte(manifest), 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}

	cf, err := capfile.Parse(body)
	if err != nil {
		t.Fatalf("parse fixture: %v", err)
	}
	resp := h.handleSaveCapFrom(CapFileToParams(*cf), capPath)
	if resp.Error != "" {
		t.Fatalf("import: %s", resp.Error)
	}

	resp = h.handleMoveCap(map[string]any{"name": "bundled_like", "to_project": proj})
	if resp.Error != "" {
		t.Fatalf("move_cap: %s", resp.Error)
	}

	got, err := os.ReadFile(capPath)
	if err != nil {
		t.Fatalf("read exported cap: %v", err)
	}
	diskCF, err := capfile.Parse(got)
	if err != nil {
		t.Fatalf("the exported cap does not parse: %v\n%s", err, got)
	}
	if diskCF.Scope != "project" {
		t.Errorf("exported scope = %q, want project: a user-scope file supersedes the moved row at the next sync", diskCF.Scope)
	}
	if diskCF.Expose != "tool" {
		t.Errorf("exported expose = %q, want tool to survive the move", diskCF.Expose)
	}

	// The restart: the user caps directory is scanned with no project to bind to.
	SyncCapsFromDisk(h, h.capsDir, "")
	rows := activeCapRows(t, s, "bundled_like")
	if len(rows) != 1 {
		t.Fatalf("active rows after the sync = %d, want one: the moved row must not be revived as a global cap", len(rows))
	}
	if rows[0].Project != proj {
		t.Errorf("row project after the sync = %q, want %q — the file revived the global row", rows[0].Project, proj)
	}
}

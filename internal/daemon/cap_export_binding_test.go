package daemon

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/carsteneu/yesmem/internal/capfile"
	"github.com/carsteneu/yesmem/internal/textutil"
)

// The exported CAP.md is read back at the next start, and its scope line decides
// which row the import may supersede: a user-scope file converts a project-bound
// row back into a global one. The delivered-body gate keeps such a file when the
// row looks older (a legacy row without a version counter trails a body at 604),
// so the binding itself has to be part of the decision — a file whose scope
// contradicts the row's binding is stale evidence, not a body to preserve.
func TestWriteCapToDiskRewritesAFileWhoseScopeContradictsTheBinding(t *testing.T) {
	h, s := mustHandler(t)
	h.capsDir = t.TempDir()
	proj := t.TempDir()

	body := []byte("---\nname: stale_binding\ndescription: \"old user body\"\nversion: 604\nscope: user\nauto_active: true\n---\n\n## Purpose\n\nd\n\n## Scripts\n\n### run\nkind: tool\nschema: {\"type\":\"object\"}\nsandbox: standard\n\n```javascript\nasync () => 1;\n```\n")
	dir := filepath.Join(h.capsDir, "stale_binding")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("create cap dir: %v", err)
	}
	capPath := filepath.Join(dir, "CAP.md")
	if err := os.WriteFile(capPath, body, 0o600); err != nil {
		t.Fatalf("write cap: %v", err)
	}
	manifest := "caps:\n  - name: stale_binding\n    derived_from_hash: " + textutil.BodyDigest(body) + "\n    revision: 3\n"
	if err := os.WriteFile(filepath.Join(h.capsDir, capfile.ManifestFileName), []byte(manifest), 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}

	// A legacy row: no version counter, no import watermark, bound to the project.
	// Its counter trails the body on disk, which is what the delivered-body gate
	// reads as "the file is the newer state".
	meta := CapMeta{
		Name:        "stale_binding",
		Description: "old user body",
		Version:     0,
		Scope:       "project",
		Scripts: []ScriptMeta{{
			Name: "run", Kind: "tool", Runtime: "repl", Lang: "javascript",
			Body: "async () => 1;", Schema: `{"type":"object"}`, Sandbox: "standard",
		}},
	}
	seedCapMeta(t, s, meta, proj)

	if err := WriteCapToDisk(meta, proj, h.capsDir, s, h.configuredDefaultSandbox(), h.projectSandboxLockEnforced()); err != nil {
		t.Fatalf("WriteCapToDisk: %v", err)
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
		t.Errorf("exported scope = %q, want project: the next import would convert the bound row back into a global cap", diskCF.Scope)
	}
}

// A name can be live in both bindings at once: a global cap plus a project copy of
// it (the state YM-402 keeps alive). One file per name cannot describe both, so the
// export must not rewrite it — two rows would flip the scope line back and forth on
// every start, and rewriting the copy would destroy the delivered body of a bundled
// cap for good. The binding rule therefore applies only while the name has ONE
// binding.
func TestExportLeavesTheFileAloneWhileANameLivesInBothBindings(t *testing.T) {
	h, s := mustHandler(t)
	h.capsDir = t.TempDir()
	proj := t.TempDir()

	body := []byte("---\nname: two_bindings\ndescription: \"delivered body\"\nversion: 9\nscope: user\nauto_active: true\n---\n\n## Purpose\n\nd\n\n## Scripts\n\n### run\nkind: tool\nschema: {\"type\":\"object\"}\nsandbox: standard\n\n```javascript\nasync () => 1;\n```\n")
	dir := filepath.Join(h.capsDir, "two_bindings")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("create cap dir: %v", err)
	}
	capPath := filepath.Join(dir, "CAP.md")
	if err := os.WriteFile(capPath, body, 0o600); err != nil {
		t.Fatalf("write cap: %v", err)
	}
	manifest := "caps:\n  - name: two_bindings\n    derived_from_hash: " + textutil.BodyDigest(body) + "\n    revision: 1\n"
	if err := os.WriteFile(filepath.Join(h.capsDir, capfile.ManifestFileName), []byte(manifest), 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}

	scripts := []ScriptMeta{{
		Name: "run", Kind: "tool", Runtime: "repl", Lang: "javascript",
		Body: "async () => 1;", Schema: `{"type":"object"}`, Sandbox: "standard",
	}}
	// The global cap and its project copy, both behind the delivered body.
	seedCapMeta(t, s, CapMeta{Name: "two_bindings", Description: "delivered body", Version: 2, Scripts: scripts}, "")
	seedCapMeta(t, s, CapMeta{Name: "two_bindings", Description: "delivered body", Version: 2, Scope: "project", Scripts: scripts}, proj)

	for run := 1; run <= 2; run++ {
		ExportAllCaps(h, h.capsDir)
		got, err := os.ReadFile(capPath)
		if err != nil {
			t.Fatalf("run %d: read cap: %v", run, err)
		}
		if !bytes.Equal(got, body) {
			t.Fatalf("run %d rewrote the file of a name that lives in both bindings:\n%s", run, got)
		}
	}
}

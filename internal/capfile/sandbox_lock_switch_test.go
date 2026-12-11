package capfile

import (
	"path/filepath"
	"testing"
)

const projectScopeNoneSrc = `---
name: x
description: "x"
scope: project
---

## Purpose
x

## Scripts

### x
kind: handler
sandbox: none

` + "```bash\necho hi\n```" + `
`

// The scope=project/sandbox=none lock is a switch, and off is the default. The
// lock-on half is pinned by TestParse_ProjectScopeRejectsSandboxNone; this test
// owns the off half only, so the two halves cannot rot into each other.
func TestParseWithOptionsLockOffAcceptsProjectScopeSandboxNone(t *testing.T) {
	cf, err := ParseWithOptions([]byte(projectScopeNoneSrc), Options{DefaultScope: "user"})
	if err != nil {
		t.Fatalf("lock off must accept scope=project + sandbox=none, got %v", err)
	}
	if got := cf.Scripts[0].Sandbox; got != "none" {
		t.Errorf("script sandbox = %q, want none (the value is not rewritten)", got)
	}
}

// The scope-less file in the project directory is the case the scanner's default
// exists for: with the lock off it loads as project-bound and unsandboxed. The
// lock-on half is TestScanAll_ProjectDirScopeLessSandboxNoneIsRefused.
func TestScanAllWithOptionsLockOffLoadsProjectDirSandboxNone(t *testing.T) {
	userDir := t.TempDir()
	projDir := t.TempDir()

	cf := makeBashHandlerCap("unsandboxed", "Runs unsandboxed")
	cf.Scope = ""
	cf.Scripts[0].Sandbox = "none"
	if err := WriteFile(cf, filepath.Join(projDir, "unsandboxed")); err != nil {
		t.Fatal(err)
	}

	caps, errs := ScanAllWithOptions(userDir, projDir, false)
	if len(errs) > 0 {
		t.Fatalf("lock off must load the file, got errors: %v", errs)
	}
	if len(caps) != 1 || caps[0].Scope != "project" || caps[0].Scripts[0].Sandbox != "none" {
		t.Fatalf("lock off loaded %d caps (%+v), want the project-bound unsandboxed one", len(caps), caps)
	}
}

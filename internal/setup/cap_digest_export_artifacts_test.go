package setup

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/carsteneu/yesmem/internal/capfile"
	"github.com/carsteneu/yesmem/internal/textutil"
)

var frontmatterVersionRE = regexp.MustCompile(`(?m)^version:.*$`)

// daemonExportForm turns a bundled body into the form a daemon save leaves
// on disk: the version counter bumped and a regenerated ## Database section
// appended. The scripts are untouched.
func daemonExportForm(t *testing.T, bundled []byte) []byte {
	t.Helper()
	out := frontmatterVersionRE.ReplaceAll(bundled, []byte("version: 9999"))
	if !bytes.Contains(out, []byte("version: 9999")) {
		t.Fatal("fixture: the bundled body has no frontmatter version line to bump")
	}
	out = append(out, []byte("\n## Database\n\n```sql\nCREATE TABLE cap_telegram__probe (id INTEGER);\n```\n")...)
	if _, err := capfile.Parse(out); err != nil {
		t.Fatalf("fixture does not parse: %v", err)
	}
	return out
}

// The fourth provenance state (docs/features/operations.md): a save_cap
// through the daemon bumps version: and regenerates ## Database, so the
// body on disk descends from the bundle without a single script byte
// changing. That is the same body for the installer — it must neither be
// rewritten nor reported as a conflict on every migrate.
func TestInstallBundledCapsTreatsDaemonExportFormAsTheSameBody(t *testing.T) {
	capsDir := t.TempDir()
	bundledBody := los64aBundledBody(t, "telegram")
	onDisk := daemonExportForm(t, bundledBody)
	if textutil.BodyDigest(onDisk) == textutil.BodyDigest(bundledBody) {
		t.Fatal("fixture: the export form must differ under the provenance digest")
	}

	los64aInstallBody(t, capsDir, "telegram", onDisk)
	bundled := capManifest{Caps: []capManifestEntry{{
		Name:            "telegram",
		DerivedFromHash: textutil.BodyDigest(bundledBody),
	}}}

	_, conflicts, err := installBundledCaps(capsDir, bundled)
	if err != nil {
		t.Fatalf("installBundledCaps: %v", err)
	}
	if len(conflicts) != 0 {
		t.Fatalf("an artifact-only difference is the same body, not a conflict: %v", conflicts)
	}

	got, err := os.ReadFile(filepath.Join(capsDir, "telegram", "CAP.md"))
	if err != nil {
		t.Fatalf("read installed telegram: %v", err)
	}
	if !bytes.Equal(got, onDisk) {
		t.Error("the daemon-exported body was rewritten: its version and Database section are the live state")
	}

	entry := los64aReadState(t, capsDir).Find("telegram")
	if entry == nil {
		t.Fatal("a cap that matches the bundle modulo export artifacts must be tracked")
	}
	if entry.DerivedFromHash != textutil.BodyDigest(bundledBody) {
		t.Errorf("recorded hash = %s, want the bundled body's provenance digest", entry.DerivedFromHash)
	}
}

// The tolerance must not swallow a real change: an export-form body whose
// scripts actually moved is still a divergent body and stays a conflict.
func TestInstallBundledCapsStillConflictsOnChangedScriptsInExportForm(t *testing.T) {
	capsDir := t.TempDir()
	bundledBody := los64aBundledBody(t, "telegram")
	onDisk := daemonExportForm(t, bundledBody)
	onDisk = bytes.Replace(onDisk, []byte("Bidirectional Telegram messaging"), []byte("Bidirectional TelegraX messaging"), 1)
	if _, err := capfile.Parse(onDisk); err != nil {
		t.Fatalf("fixture does not parse: %v", err)
	}

	los64aInstallBody(t, capsDir, "telegram", onDisk)
	bundled := capManifest{Caps: []capManifestEntry{{
		Name:            "telegram",
		DerivedFromHash: textutil.BodyDigest(bundledBody),
	}}}

	_, conflicts, err := installBundledCaps(capsDir, bundled)
	if err != nil {
		t.Fatalf("installBundledCaps: %v", err)
	}
	if len(conflicts) != 1 || conflicts[0].Name != "telegram" {
		t.Fatalf("a changed script in export form must stay a conflict, got %v", conflicts)
	}

	got, err := os.ReadFile(filepath.Join(capsDir, "telegram", "CAP.md"))
	if err != nil {
		t.Fatalf("read installed telegram: %v", err)
	}
	if !bytes.Equal(got, onDisk) {
		t.Error("a conflicting body was rewritten")
	}
}

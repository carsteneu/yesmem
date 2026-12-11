package setup

import (
	"bytes"
	"testing"

	"github.com/carsteneu/yesmem/internal/capfile"
	"github.com/carsteneu/yesmem/internal/textutil"
)

// losCapsPreviousBody renders the body an installation holds before the expose
// decision: the shipped cap without its expose line. That IS the previous release
// for these nine caps — the only change to their bytes is that one line.
func losCapsPreviousBody(t *testing.T, name string) []byte {
	t.Helper()
	body := los64aBundledBody(t, name)
	previous := bytes.Replace(body, []byte("expose: tool\n"), nil, 1)
	if bytes.Equal(previous, body) {
		t.Fatalf("bundled %s carries no expose line, so this fixture has nothing to strip", name)
	}
	if _, err := capfile.Parse(previous); err != nil {
		t.Fatalf("the previous body of %s does not parse: %v", name, err)
	}
	return previous
}

// The shipped manifest is what tells the installer that a bundle descends from the
// body an installation holds. For the nine caps that gain expose: tool, that body
// is the previous release's — so the entry has to name it, or an up-to-date
// installation reads the new bundle as a divergent body and keeps the old file:
// the publication would never arrive.
func TestBundledManifestNamesTheBodyTheExposeChangeWasCutFrom(t *testing.T) {
	manifest, err := loadBundledCapManifest()
	if err != nil {
		t.Fatalf("load bundled manifest: %v", err)
	}
	for _, name := range []string{
		"cap_collect", "cap_search", "cap_save_analysis", "changelog_check",
		"chrome_headless", "proxy_health", "reddit", "telegram", "rocketchat",
	} {
		previous := losCapsPreviousBody(t, name)
		entry := manifest.Find(name)
		if entry == nil {
			t.Fatalf("%s has no provenance entry", name)
		}
		if want := textutil.BodyDigest(previous); entry.DerivedFromHash != want {
			t.Errorf("%s: derived_from_hash = %s, want %s — the digest of the body the previous release delivered; anything else makes the update a conflict",
				name, entry.DerivedFromHash, want)
		}
	}
}

// The install itself: an installation holding the previous body is updated, not
// reported. This is the delivery the whole change depends on.
func TestBundledExposeLineIsInstalledOverThePreviousBody(t *testing.T) {
	capsDir := t.TempDir()
	previous := losCapsPreviousBody(t, "telegram")
	path := los64aInstallBody(t, capsDir, "telegram", previous)
	los64aWriteState(t, capsDir, capManifestEntry{
		Name: "telegram", DerivedFromHash: textutil.BodyDigest(previous), Revision: 4,
	})

	manifest, err := loadBundledCapManifest()
	if err != nil {
		t.Fatalf("load bundled manifest: %v", err)
	}
	_, conflicts, err := installBundledCaps(capsDir, manifest)
	if err != nil {
		t.Fatalf("installBundledCaps: %v", err)
	}
	for _, conflict := range conflicts {
		if conflict.Name == "telegram" {
			t.Fatalf("the bundle descends from the installed body, that is no conflict: %s", conflict)
		}
	}

	cf, err := capfile.Parse(mustRead(t, path))
	if err != nil {
		t.Fatalf("parse installed telegram: %v", err)
	}
	if cf.Expose != "tool" {
		t.Errorf("installed expose = %q, want tool — the update did not deliver the publication", cf.Expose)
	}
	entry := los64aReadState(t, capsDir).Find("telegram")
	if entry == nil {
		t.Fatal("telegram lost its provenance entry")
	}
	if want := textutil.BodyDigest(los64aBundledBody(t, "telegram")); entry.DerivedFromHash != want {
		t.Errorf("recorded hash = %s, want the newly installed body %s", entry.DerivedFromHash, want)
	}
}

// The other half: a body the owner changed after the previous release is not
// overwritten. A locally tuned telegram bot keeps its file and gets the conflict
// line that names both hashes.
func TestBundledExposeLineDoesNotOverwriteALocalChange(t *testing.T) {
	capsDir := t.TempDir()
	previous := losCapsPreviousBody(t, "telegram")
	local := bytes.Replace(previous, []byte("Bidirectional Telegram messaging via Bot API"),
		[]byte("my locally tuned bot via Bot API"), 1)
	if bytes.Equal(local, previous) {
		t.Fatal("fixture: the local change did not apply")
	}
	path := los64aInstallBody(t, capsDir, "telegram", local)
	los64aWriteState(t, capsDir, capManifestEntry{
		Name: "telegram", DerivedFromHash: textutil.BodyDigest(previous), Revision: 4,
	})

	manifest, err := loadBundledCapManifest()
	if err != nil {
		t.Fatalf("load bundled manifest: %v", err)
	}
	_, conflicts, err := installBundledCaps(capsDir, manifest)
	if err != nil {
		t.Fatalf("installBundledCaps: %v", err)
	}
	conflict := los64aConflict(t, conflicts, "telegram")
	if conflict.InstalledHash != textutil.BodyDigest(local) {
		t.Errorf("installed hash = %s, want the local body %s", conflict.InstalledHash, textutil.BodyDigest(local))
	}
	if got := mustRead(t, path); !bytes.Equal(got, local) {
		t.Error("the local body was overwritten by the bundle")
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	data, err := capfile.ReadNoFollow(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return data
}

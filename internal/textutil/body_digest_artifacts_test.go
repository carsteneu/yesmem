package textutil

import "testing"

// A daemon save rewrites a delivered CAP.md: it bumps the frontmatter
// version counter and regenerates the ## Database section from the live
// schema. The scripts — the authored content — do not change. For the
// installer's "same body" question those two are export artifacts, not
// content, so a body and its daemon-rewritten form must digest alike here
// even though BodyDigest (the stored provenance) still sees them differ.

const artifactBase = "---\n" +
	"name: probe\n" +
	"version: 3\n" +
	"---\n\n" +
	"## Purpose\n\nProbe.\n\n" +
	"## Scripts\n\n```bash\n" +
	"version: 9\n" + // inside a script body: content, never an artifact
	"echo one\n" +
	"## Database\n" + // inside the fence: content, not the section heading
	"```\n"

func TestBodyDigestIgnoringExportArtifactsIgnoresVersionAndDatabase(t *testing.T) {
	daemonWritten := "---\n" +
		"name: probe\n" +
		"version: 554\n" +
		"---\n\n" +
		"## Purpose\n\nProbe.\n\n" +
		"## Scripts\n\n```bash\n" +
		"version: 9\n" +
		"echo one\n" +
		"## Database\n" +
		"```\n\n" +
		"## Database\n\n```sql\nCREATE TABLE cap_probe__t (id INTEGER);\n```\n"

	if BodyDigest([]byte(daemonWritten)) == BodyDigest([]byte(artifactBase)) {
		t.Fatal("fixture: the daemon-written form must differ under BodyDigest, or it proves nothing")
	}
	if got, want := BodyDigestIgnoringExportArtifacts([]byte(daemonWritten)), BodyDigestIgnoringExportArtifacts([]byte(artifactBase)); got != want {
		t.Errorf("artifact digest = %s, want %s: version bump and regenerated Database section are not content", got, want)
	}
}

func TestBodyDigestIgnoringExportArtifactsKeepsScriptChanges(t *testing.T) {
	changed := "---\nname: probe\nversion: 554\n---\n\n## Purpose\n\nProbe.\n\n## Scripts\n\n```bash\necho two\n```\n"
	base := "---\nname: probe\nversion: 3\n---\n\n## Purpose\n\nProbe.\n\n## Scripts\n\n```bash\necho one\n```\n"
	if BodyDigestIgnoringExportArtifacts([]byte(changed)) == BodyDigestIgnoringExportArtifacts([]byte(base)) {
		t.Error("a changed script line digests like the original: the tolerance swallowed content")
	}

	// A version: line inside a script body is content.
	scriptVersion := "---\nname: probe\nversion: 3\n---\n\n```bash\nversion: 10\n```\n"
	if BodyDigestIgnoringExportArtifacts([]byte(scriptVersion)) == BodyDigestIgnoringExportArtifacts([]byte(artifactBase)) {
		t.Error("fixture overlap: script version line was treated as the frontmatter counter")
	}
}

func TestBodyDigestIgnoringExportArtifactsOnlyStripsFrontmatterVersion(t *testing.T) {
	// No frontmatter delimiters: a leading version: line is body text.
	a := "version: 1\nbody\n"
	b := "version: 2\nbody\n"
	if BodyDigestIgnoringExportArtifacts([]byte(a)) == BodyDigestIgnoringExportArtifacts([]byte(b)) {
		t.Error("without --- frontmatter, version: is content and must keep differing")
	}
}

func TestBodyDigestIgnoringExportArtifactsIgnoresScriptMetaOrder(t *testing.T) {
	// The daemon's writer renders a script's metadata fields in its own
	// fixed order; the hand-authored bundle may list them differently. The
	// fields and values are the same program description either way.
	authored := "---\nname: probe\nversion: 3\n---\n\n## Scripts\n\n### probe_bash\nkind: handler\ntimeout: 120\nsandbox: none\n\n```bash\necho one\n```\n"
	exported := "---\nname: probe\nversion: 554\n---\n\n## Scripts\n\n### probe_bash\nkind: handler\nsandbox: none\ntimeout: 120\n\n```bash\necho one\n```\n"
	if BodyDigest([]byte(exported)) == BodyDigest([]byte(authored)) {
		t.Fatal("fixture: field order must differ under BodyDigest, or it proves nothing")
	}
	if BodyDigestIgnoringExportArtifacts([]byte(exported)) != BodyDigestIgnoringExportArtifacts([]byte(authored)) {
		t.Error("script metadata field order is an export artifact and must not digest as content")
	}

	valueChanged := "---\nname: probe\nversion: 3\n---\n\n## Scripts\n\n### probe_bash\nkind: handler\nsandbox: none\ntimeout: 121\n\n```bash\necho one\n```\n"
	if BodyDigestIgnoringExportArtifacts([]byte(valueChanged)) == BodyDigestIgnoringExportArtifacts([]byte(authored)) {
		t.Error("a changed metadata value was sorted away: the tolerance swallowed content")
	}
}

func TestBodyDigestIgnoringExportArtifactsStopsAtTheNextSection(t *testing.T) {
	withDB := artifactBase + "\n## Database\n\n```sql\nCREATE TABLE t (id INTEGER);\n```\n\n## Notes\n\nkeep me\n"
	withoutDB := artifactBase + "\n## Notes\n\nkeep me\n"
	if BodyDigestIgnoringExportArtifacts([]byte(withDB)) != BodyDigestIgnoringExportArtifacts([]byte(withoutDB)) {
		t.Error("dropping ## Database must stop at the next section heading")
	}
	notesChanged := artifactBase + "\n## Notes\n\nchanged\n"
	if BodyDigestIgnoringExportArtifacts([]byte(notesChanged)) == BodyDigestIgnoringExportArtifacts([]byte(withoutDB)) {
		t.Error("content after the Database section was dropped along with it")
	}
}

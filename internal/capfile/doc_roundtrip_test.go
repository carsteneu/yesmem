package capfile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The live case behind this file: an agent wrote its documentation straight into
// ~/.claude/caps/<name>/CAP.md, the daemon imported the file and then rendered its
// own row back over it. Purpose text and every section the parser does not model
// were gone, and the sync kept answering "content matches".
//
// This fixture is in the shape Render itself produces, so a lossless round trip
// has to reproduce it byte for byte.
const docFixture = `---
name: roundtrip_doc
description: "a cap with its own documentation"
version: 3
tags: [doc]
scope: user
auto_active: true
---

## Purpose

The reason this cap exists, in the author's own words.

## Operations

Run it hourly; it reads the store.

## Scripts

### run
kind: tool

` + "```" + `javascript
async () => 42
` + "```" + `

## Notes

In-band slash commands: /start, /stop.
`

func sectionNames(cf *CapFile) []string {
	names := make([]string, len(cf.Sections))
	for i, s := range cf.Sections {
		names[i] = s.Name
	}
	return names
}

func TestRoundtripKeepsPurposeAndUnmodelledSections(t *testing.T) {
	cf, err := Parse([]byte(docFixture))
	if err != nil {
		t.Fatalf("parse the fixture: %v", err)
	}
	wantPurpose := "The reason this cap exists, in the author's own words."
	if cf.Purpose != wantPurpose {
		t.Errorf("Purpose = %q, want %q", cf.Purpose, wantPurpose)
	}
	want := "Purpose,Operations,Scripts,Notes"
	if got := strings.Join(sectionNames(cf), ","); got != want {
		t.Errorf("section order = %q, want %q — the list is what makes the order replayable", got, want)
	}
	if got := string(Render(cf)); got != docFixture {
		t.Errorf("render(parse(fixture)) is not the fixture\ngot:\n%s\nwant:\n%s", got, docFixture)
	}
}

// A section Render does not know must keep its place, not be appended: the
// telegram CAP.md carries its command list between Purpose and Scripts.
func TestRenderReplaysTheRecordedSectionOrder(t *testing.T) {
	cf := &CapFile{
		Name:        "roundtrip_doc",
		Description: "d",
		Version:     1,
		Scope:       "user",
		Purpose:     "p",
		Scripts:     []Script{{Name: "run", Kind: "tool", Runtime: "bash", Lang: "bash", Body: "echo hi", Schema: `{"type":"object"}`}},
		Sections: []Section{
			{Name: "Requirements", Body: "\nA POSIX shell and curl.\n"},
			{Name: "Purpose"},
			{Name: "Scripts"},
		},
	}

	out := string(Render(cf))
	req := strings.Index(out, "## Requirements")
	pur := strings.Index(out, "## Purpose")
	scr := strings.Index(out, "## Scripts")
	if req < 0 || pur < 0 || scr < 0 {
		t.Fatalf("a section is missing, got:\n%s", out)
	}
	if !(req < pur && pur < scr) {
		t.Errorf("order Requirements@%d Purpose@%d Scripts@%d, want Requirements before Purpose before Scripts:\n%s", req, pur, scr, out)
	}
	if !strings.Contains(out, "A POSIX shell and curl.") {
		t.Errorf("the Requirements body was lost:\n%s", out)
	}
}

// Callers that build a CapFile in memory (bundled installs, save_cap exports)
// carry no section list. Render keeps its canonical order for them.
func TestRenderKeepsTheCanonicalOrderWithoutASectionList(t *testing.T) {
	cf := &CapFile{
		Name:        "plain",
		Description: "d",
		Version:     1,
		Scope:       "user",
		Purpose:     "p",
		Scripts:     []Script{{Name: "run", Kind: "tool", Runtime: "bash", Lang: "bash", Body: "echo hi", Schema: `{"type":"object"}`}},
		DatabaseSQL: "CREATE TABLE cap_plain__items (id TEXT PRIMARY KEY);",
	}
	out := string(Render(cf))
	for _, pair := range [][2]string{{"## Purpose", "## Scripts"}, {"## Scripts", "## Database"}} {
		a, b := strings.Index(out, pair[0]), strings.Index(out, pair[1])
		if a < 0 || b < 0 || a > b {
			t.Fatalf("%q must come before %q, got:\n%s", pair[0], pair[1], out)
		}
	}
}

// The text between the frontmatter and the first header belongs to the document.
// The parser dropped it, so an export deleted it.
func TestPreambleSurvivesTheRoundTrip(t *testing.T) {
	const withPreamble = `---
name: preamble_cap
description: "d"
version: 1
scope: user
---

An intro the author wrote for a human reader.

## Purpose

p

## Scripts

### run
kind: tool
schema: {"type":"object"}

` + "```" + `bash
echo hi
` + "```" + `
`
	cf, err := Parse([]byte(withPreamble))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if want := "An intro the author wrote for a human reader."; cf.Preamble != want {
		t.Errorf("Preamble = %q, want %q", cf.Preamble, want)
	}
	if got := string(Render(cf)); got != withPreamble {
		t.Errorf("the preamble is not reproduced\ngot:\n%s\nwant:\n%s", got, withPreamble)
	}
}

// Two sections of the same unmodelled name are two pieces of the author's text,
// not a duplicate to collapse.
func TestRenderKeepsBothOccurrencesOfAnUnmodelledSection(t *testing.T) {
	cf := &CapFile{
		Name:        "twice",
		Description: "d",
		Version:     1,
		Scope:       "user",
		Purpose:     "p",
		Scripts:     []Script{{Name: "run", Kind: "tool", Runtime: "bash", Lang: "bash", Body: "echo hi", Schema: `{"type":"object"}`}},
		Sections: []Section{
			{Name: "Purpose"},
			{Name: "Notes", Body: "\nfirst note\n"},
			{Name: "Scripts"},
			{Name: "Notes", Body: "\nsecond note\n"},
		},
	}
	out := string(Render(cf))
	if !strings.Contains(out, "first note") || !strings.Contains(out, "second note") {
		t.Errorf("one of the two Notes sections was dropped:\n%s", out)
	}
	if strings.Count(out, "## Notes") != 2 {
		t.Errorf("## Notes occurs %d times, want 2:\n%s", strings.Count(out, "## Notes"), out)
	}
}

// The backup is the last line of defence before an export replaces a file: it has
// to hold the old bytes, be owner-only, and not pile up.
func TestWriteBackupKeepsTheOldBytesOwnerOnlyAndBounded(t *testing.T) {
	dir := t.TempDir()
	capPath := filepath.Join(dir, "CAP.md")

	first := []byte("---\nname: x\n---\n\n## Purpose\n\nhand written\n")
	if err := WriteBackup(capPath, first, "v1"); err != nil {
		t.Fatalf("WriteBackup: %v", err)
	}
	backupPath := filepath.Join(dir, "CAP.md.bak-v1")
	got, err := os.ReadFile(backupPath)
	if err != nil {
		t.Fatalf("read the backup: %v", err)
	}
	if string(got) != string(first) {
		t.Errorf("backup content = %q, want %q", got, first)
	}
	info, err := os.Stat(backupPath)
	if err != nil {
		t.Fatalf("stat the backup: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("backup mode = %o, want 600", perm)
	}

	for i := 2; i <= maxCapBackups+2; i++ {
		label := "v" + string(rune('0'+i))
		if err := WriteBackup(capPath, []byte("body "+label), label); err != nil {
			t.Fatalf("WriteBackup %s: %v", label, err)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	var kept []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "CAP.md.bak-") {
			kept = append(kept, e.Name())
		}
	}
	if len(kept) != maxCapBackups {
		t.Errorf("kept %d backups (%v), want %d — the export runs on every save and start", len(kept), kept, maxCapBackups)
	}
	// The newest revisions are the ones that survive; the oldest copy is gone.
	if _, err := os.Stat(filepath.Join(dir, "CAP.md.bak-v1")); !os.IsNotExist(err) {
		t.Errorf("the oldest backup is still there (stat err = %v), want it pruned", err)
	}
}

// Copies taken at the SAME revision must not replace each other, and the prune must
// keep the newest of them — the name is the only order there is.
func TestWriteBackupKeepsTheNewestCopyOfTheSameRevision(t *testing.T) {
	dir := t.TempDir()
	capPath := filepath.Join(dir, "CAP.md")

	const writes = maxCapBackups + 3
	for i := 1; i <= writes; i++ {
		if err := WriteBackup(capPath, []byte("copy-"+string(rune('0'+i))), "v1"); err != nil {
			t.Fatalf("WriteBackup %d: %v", i, err)
		}
	}

	var kept []string
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), "CAP.md.bak-") {
			continue
		}
		body, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", e.Name(), err)
		}
		kept = append(kept, string(body))
	}
	if len(kept) != maxCapBackups {
		t.Fatalf("kept %d copies (%v), want %d", len(kept), kept, maxCapBackups)
	}
	// The last write must still be there: dropping it would discard exactly the copy
	// the log line promised.
	newest := "copy-" + string(rune('0'+writes))
	found := false
	for _, body := range kept {
		if body == newest {
			found = true
		}
	}
	if !found {
		t.Errorf("kept %v, want the newest write %q among them", kept, newest)
	}
}

// A planted name must not be trusted as the newest: the counter only moves for
// numbers this code writes, so a hand-made "v1-999999999" cannot outrank the real
// copies and get them pruned.
func TestWriteBackupIgnoresAnOutOfRangeCounter(t *testing.T) {
	dir := t.TempDir()
	capPath := filepath.Join(dir, "CAP.md")
	planted := capPath + ".bak-v1-999999999"
	if err := os.WriteFile(planted, []byte("planted"), 0o600); err != nil {
		t.Fatalf("plant the name: %v", err)
	}

	if err := WriteBackup(capPath, []byte("real copy"), "v1"); err != nil {
		t.Fatalf("WriteBackup: %v", err)
	}
	if _, err := os.Stat(planted); err != nil {
		t.Errorf("the real copy replaced a planted name instead of taking a free one: %v", err)
	}
	if _, err := os.Stat(capPath + ".bak-v1"); err != nil {
		t.Errorf("the copy did not land on the plain name: %v", err)
	}
}

// WriteOwnerOnly writes its temp next to the target; the prune must not count it as
// a copy (and certainly not delete it).
func TestPruneIgnoresATempFile(t *testing.T) {
	dir := t.TempDir()
	capPath := filepath.Join(dir, "CAP.md")
	// A temp name this test writes no backup to: the temp of a target that is about
	// to be written is a leftover by design and would be cleared.
	tmp := capPath + ".bak-v9-9.tmp"
	if err := os.WriteFile(tmp, []byte("in flight"), 0o600); err != nil {
		t.Fatalf("write the temp: %v", err)
	}
	for i := 1; i <= maxCapBackups+2; i++ {
		if err := WriteBackup(capPath, []byte("copy"), "v"+string(rune('0'+i))); err != nil {
			t.Fatalf("WriteBackup %d: %v", i, err)
		}
	}
	if _, err := os.Stat(tmp); err != nil {
		t.Errorf("the prune deleted a copy that is still being written: %v", err)
	}
}

// A link planted at the backup name must not be able to switch the safety net off:
// whatever sits there is skipped, and the copy goes to the next free name.
func TestWriteBackupIgnoresAPlantedName(t *testing.T) {
	dir := t.TempDir()
	capPath := filepath.Join(dir, "CAP.md")
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("outside"), 0o600); err != nil {
		t.Fatalf("write the outside file: %v", err)
	}
	if err := os.Symlink(outside, capPath+".bak-v1"); err != nil {
		t.Skipf("symlinks are not available here: %v", err)
	}

	body := []byte("the bytes the export is about to replace")
	if err := WriteBackup(capPath, body, "v1"); err != nil {
		t.Fatalf("WriteBackup: %v", err)
	}
	if got, err := os.ReadFile(outside); err != nil || string(got) != "outside" {
		t.Errorf("the link target was written (content %q, err %v), want it untouched", got, err)
	}
	got, err := os.ReadFile(capPath + ".bak-v1-2")
	if err != nil {
		t.Fatalf("no copy was taken next to the planted name: %v", err)
	}
	if string(got) != string(body) {
		t.Errorf("copy content = %q, want the replaced bytes", got)
	}
}

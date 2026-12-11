package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carsteneu/yesmem/caps"
	"github.com/carsteneu/yesmem/internal/capfile"
	"github.com/carsteneu/yesmem/internal/repo"
)

// docCapFile is a CAP.md with an authored Purpose and an unmodelled section. Both
// are documentation: nothing in the row's structured fields describes them, so
// only a comparison that covers them can see a change.
func docCapFile(purpose string, version int) string {
	return "---\n" +
		"name: doc_cap\n" +
		"description: \"doc cap\"\n" +
		"version: " + itoa(version) + "\n" +
		"scope: user\n" +
		"---\n" +
		"\n## Purpose\n\n" + purpose + "\n" +
		"\n## Operations\n\nRun it hourly.\n" +
		"\n## Scripts\n\n### run\nkind: tool\n\n```javascript\nasync () => 42\n```\n"
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var digits []byte
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}

func writeCapFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("create cap dir: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func capVersion(t *testing.T, h *Handler, name string) int {
	t.Helper()
	return activeCapMeta(t, h, name).Version
}

func activeCapMeta(t *testing.T, h *Handler, name string) CapMeta {
	t.Helper()
	rows, err := h.store.GetActiveLearnings("cap", "", "", "", 0)
	if err != nil {
		t.Fatalf("read cap rows: %v", err)
	}
	for _, l := range rows {
		meta, err := ParseCapMeta(l.Context)
		if err != nil || meta.Name != name {
			continue
		}
		return meta
	}
	t.Fatalf("no active row for cap %q", name)
	return CapMeta{}
}

// sectionNamesOfMeta is what a later export replays: the order is the list.
func sectionNamesOfMeta(meta CapMeta) string {
	names := make([]string, len(meta.Sections))
	for i, s := range meta.Sections {
		names[i] = s.Name
	}
	return strings.Join(names, ",")
}

// A documentation-only edit on the disk has to reach the store. The import gate
// compared scripts and metadata only, so it answered "content matches" and the
// new text never landed — the row's version is the observable proof that the
// save was not a no-op.
func TestDocOnlyChangeOnDiskIsImported(t *testing.T) {
	h, _ := mustHandler(t)
	dir := t.TempDir()
	capPath := filepath.Join(dir, "doc_cap", "CAP.md")

	writeCapFile(t, capPath, docCapFile("first words", 3))
	SyncCapsFromDisk(h, dir, "")
	if got := capVersion(t, h, "doc_cap"); got != 3 {
		t.Fatalf("version after the first import = %d, want 3", got)
	}

	writeCapFile(t, capPath, docCapFile("second words: a doc-only edit", 3))
	SyncCapsFromDisk(h, dir, "")
	if got := capVersion(t, h, "doc_cap"); got != 4 {
		t.Errorf("version after the doc-only edit = %d, want 4 — the sync reported the file as unchanged, so the new text never landed", got)
	}
	meta := activeCapMeta(t, h, "doc_cap")
	if meta.Purpose != "second words: a doc-only edit" {
		t.Errorf("stored purpose = %q, want the edited text", meta.Purpose)
	}
	if got := sectionNamesOfMeta(meta); got != "Purpose,Operations,Scripts" {
		t.Errorf("stored sections = %q, want Purpose,Operations,Scripts", got)
	}
}

// The export is the one place that replaces a file. When the row cannot
// reproduce what the file holds, the old bytes go to a backup first.
func TestExportBacksUpContentTheRowDoesNotCarry(t *testing.T) {
	dir := t.TempDir()
	capPath := filepath.Join(dir, "doc_cap", "CAP.md")

	original := docCapFile("hand written docs the row does not carry", 1)
	writeCapFile(t, capPath, original)

	// A row above the file's revision that knows nothing of the Purpose text —
	// the state an import produced before this change.
	meta := CapMeta{
		Name:        "doc_cap",
		Description: "doc cap",
		Version:     7,
		Scripts: []ScriptMeta{
			{Name: "run", Kind: "tool", Runtime: "repl", Lang: "javascript", Body: "async () => 42", Schema: "{}"},
		},
	}
	if err := WriteCapToDisk(meta, "", dir, nil, ProfileStandard, false); err != nil {
		t.Fatalf("WriteCapToDisk: %v", err)
	}

	backupPath := capPath + ".bak-v1"
	got, err := os.ReadFile(backupPath)
	if err != nil {
		t.Fatalf("the export replaced the file without a backup: %v", err)
	}
	if string(got) != original {
		t.Errorf("backup content is not the replaced file\ngot:\n%s\nwant:\n%s", got, original)
	}
}

// stripVersionAndExpose removes the two lines a re-export is allowed to change:
// the revision moves with every save, and expose is the answer the save brought.
func stripVersionAndExpose(s string) string {
	var kept []string
	for _, line := range strings.Split(s, "\n") {
		if strings.HasPrefix(line, "version: ") || strings.HasPrefix(line, "expose: ") {
			continue
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, "\n")
}

// The whole path, as it runs in production: an agent writes a CAP.md with its own
// Purpose and an extra section, the watcher imports it, a save moves the row above
// the file, and the export rewrites the file. Everything but version and expose has
// to come back byte for byte.
func TestDocSurvivesTheImportSaveExportRoundtrip(t *testing.T) {
	h, _ := mustHandler(t)
	dir := t.TempDir()
	h.capsDir = dir
	capPath := filepath.Join(dir, "doc_cap", "CAP.md")

	const purpose = "The author's own words, which an export must not replace."
	original := docCapFile(purpose, 3)
	writeCapFile(t, capPath, original)

	SyncCapsFromDisk(h, dir, "")
	meta := activeCapMeta(t, h, "doc_cap")
	if meta.Purpose != purpose {
		t.Fatalf("stored purpose after the import = %q, want %q", meta.Purpose, purpose)
	}
	if got := sectionNamesOfMeta(meta); got != "Purpose,Operations,Scripts" {
		t.Fatalf("stored sections after the import = %q, want Purpose,Operations,Scripts", got)
	}

	resp := h.handleSaveCap(map[string]any{
		"name":        "doc_cap",
		"description": "doc cap",
		"expose":      "tool",
	})
	if resp.Error != "" {
		t.Fatalf("save_cap: %s", resp.Error)
	}

	exported, err := os.ReadFile(capPath)
	if err != nil {
		t.Fatalf("read the exported file: %v", err)
	}
	if !strings.Contains(string(exported), purpose) {
		t.Errorf("the exported file lost the purpose text:\n%s", exported)
	}
	if !strings.Contains(string(exported), "## Operations\n\nRun it hourly.\n") {
		t.Errorf("the exported file lost the unmodelled section:\n%s", exported)
	}
	if got, want := stripVersionAndExpose(string(exported)), stripVersionAndExpose(original); got != want {
		t.Errorf("the round trip is not lossless beyond version/expose\ngot:\n%s\nwant:\n%s", got, want)
	}
}

// The installer writes the bundled bytes to disk and the daemon imports them. The
// reddit CAP.md carries a long Purpose with the RSS facts; that is the text the
// export used to replace with the description.
func TestBundledCapKeepsItsPurposeThroughTheImport(t *testing.T) {
	data, err := caps.BundledCaps.ReadFile("bundled-caps/reddit/CAP.md")
	if err != nil {
		t.Fatalf("read the bundled cap: %v", err)
	}
	cf, err := capfile.Parse(data)
	if err != nil {
		t.Fatalf("parse the bundled cap: %v", err)
	}
	if cf.Purpose == "" {
		t.Fatal("the bundled reddit CAP.md carries no purpose; the fixture is not what this test needs")
	}

	h, _ := mustHandler(t)
	dir := t.TempDir()
	writeCapFile(t, filepath.Join(dir, "reddit", "CAP.md"), string(data))
	SyncCapsFromDisk(h, dir, "")

	meta := activeCapMeta(t, h, "reddit")
	if meta.Purpose != cf.Purpose {
		t.Errorf("stored purpose = %q, want the bundled text %q", meta.Purpose, cf.Purpose)
	}
	if got, want := sectionNamesOfMeta(meta), sectionNamesOfFile(cf); got != want {
		t.Errorf("stored sections = %q, want %q", got, want)
	}
}

func sectionNamesOfFile(cf *capfile.CapFile) string {
	names := make([]string, len(cf.Sections))
	for i, s := range cf.Sections {
		names[i] = s.Name
	}
	return strings.Join(names, ",")
}

// A stray "## " header is malformed input, not a section. It must not make the
// whole cap unimportable — the section is dropped, the rest of the file lands.
func TestImportSurvivesAStrayEmptySectionHeader(t *testing.T) {
	h, _ := mustHandler(t)
	dir := t.TempDir()
	content := strings.Replace(docCapFile("still imported", 1), "## Operations", "## ", 1)
	writeCapFile(t, filepath.Join(dir, "doc_cap", "CAP.md"), content)

	SyncCapsFromDisk(h, dir, "")

	meta := activeCapMeta(t, h, "doc_cap")
	if meta.Purpose != "still imported" {
		t.Errorf("Purpose = %q, want the file to have landed", meta.Purpose)
	}
	if got := sectionNamesOfMeta(meta); got != "Purpose,Scripts" {
		t.Errorf("sections = %q, want the unnamed block dropped and the rest kept", got)
	}
}

// A move writes a new row for another binding and there is nothing in the target
// to inherit from, so the documentation has to travel explicitly — otherwise the
// move is another round trip that drops it.
func TestMoveCapKeepsTheDocumentation(t *testing.T) {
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
		"purpose":  "the author's words",
		"sections": `[{"name":"Purpose"},{"name":"Scripts"},{"name":"Notes","body":"\nkeep me\n"}]`,
		"scripts":  string(raw),
	})
	if resp.Error != "" {
		t.Fatalf("seed save_cap: %s", resp.Error)
	}

	if resp := h.handleMoveCap(map[string]any{"name": "movable", "to_project": proj}); resp.Error != "" {
		t.Fatalf("move_cap: %s", resp.Error)
	}

	meta := storedCapMeta(t, s, "movable")
	if meta == nil {
		t.Fatal("the cap vanished")
	}
	if meta.Purpose != "the author's words" {
		t.Errorf("Purpose = %q after the move, want the stored text", meta.Purpose)
	}
	if got := sectionNamesOfMeta(*meta); got != "Purpose,Scripts,Notes" {
		t.Errorf("sections = %q after the move, want Purpose,Scripts,Notes", got)
	}
	if len(meta.Sections) != 3 || meta.Sections[2].Body != "\nkeep me\n" {
		t.Errorf("the unmodelled section's text was lost: %+v", meta.Sections)
	}
}

// The text between the frontmatter and the first header is content for the human
// reader (docs/CAPS-md-spec.md). The export dropped it because the parser collected
// only named sections, and nothing backed it up because nothing compared it.
func TestPreambleSurvivesTheExport(t *testing.T) {
	h, _ := mustHandler(t)
	dir := t.TempDir()
	h.capsDir = dir
	capPath := filepath.Join(dir, "doc_cap", "CAP.md")

	const intro = "This cap exists because the API answer arrived in a shape nobody expected.\nSee the ticket for the whole story."
	content := strings.Replace(docCapFile("the purpose", 1), "---\n\n## Purpose", "---\n\n"+intro+"\n\n## Purpose", 1)
	writeCapFile(t, capPath, content)

	SyncCapsFromDisk(h, dir, "")
	meta := activeCapMeta(t, h, "doc_cap")
	if meta.Preamble != intro {
		t.Fatalf("stored preamble = %q, want %q", meta.Preamble, intro)
	}

	if resp := h.handleSaveCap(map[string]any{"name": "doc_cap", "description": "doc cap", "expose": "tool"}); resp.Error != "" {
		t.Fatalf("save_cap: %s", resp.Error)
	}
	out, err := os.ReadFile(capPath)
	if err != nil {
		t.Fatalf("read the exported file: %v", err)
	}
	if !strings.Contains(string(out), intro) {
		t.Errorf("the export dropped the preamble:\n%s", out)
	}
	// In front of the first section, not appended somewhere.
	if strings.Index(string(out), intro) > strings.Index(string(out), "## Purpose") {
		t.Errorf("the preamble landed after the first section:\n%s", out)
	}
}

// A CAP.md may say "## Scripts" twice. The parser reads the last one; the import has
// to keep working, because it did before this change.
func TestRepeatedModelledHeaderStillImports(t *testing.T) {
	h, _ := mustHandler(t)
	dir := t.TempDir()
	content := docCapFile("p", 2) + "\n## Scripts\n\n### run\nkind: tool\n\n```javascript\nasync () => 43\n```\n"
	writeCapFile(t, filepath.Join(dir, "doc_cap", "CAP.md"), content)

	SyncCapsFromDisk(h, dir, "")

	meta := activeCapMeta(t, h, "doc_cap")
	if got := sectionNamesOfMeta(meta); got != "Purpose,Operations,Scripts" {
		t.Errorf("sections = %q, want the repeated Scripts folded into one slot", got)
	}
	sc := meta.FindScript("run")
	if sc == nil {
		t.Fatal("the script vanished")
	}
	if !strings.Contains(sc.Body, "43") {
		t.Errorf("script body = %q, want the LAST Scripts block (the parser reads that one)", sc.Body)
	}
}

// A row the export could never write is not stored: the export is best-effort, so
// the save would report success and leave a cap living only in the database.
func TestSaveRefusesARowItCouldNotExport(t *testing.T) {
	h, _ := mustHandler(t)
	raw := `[{"name":"run","kind":"tool","runtime":"bash","lang":"bash","body":"echo hi","schema":"{\"type\":\"object\"}"}]`
	half := strings.Repeat("x", capfile.MaxCapFileSize/2)

	resp := h.handleSaveCap(map[string]any{
		"name": "too_big", "description": "d", "scope": "user", "scripts": raw,
		"purpose": half, "preamble": half,
	})
	if resp.Error == "" {
		t.Fatal("the save was accepted, but the row can never be exported")
	}
	if !strings.Contains(resp.Error, "larger than") {
		t.Errorf("error = %q, want it to name the size", resp.Error)
	}
	rows, err := h.store.GetActiveLearnings("cap", "", "", "", 0)
	if err != nil {
		t.Fatalf("read cap rows: %v", err)
	}
	for _, l := range rows {
		if meta, err := ParseCapMeta(l.Context); err == nil && meta.Name == "too_big" {
			t.Fatalf("the oversized row was stored anyway (version %d)", meta.Version)
		}
	}
}

// The catalogue is polled and printed; the documentation bodies belong to the
// name-filtered call, not to the list.
func TestCapListOmitsTheDocumentationBodies(t *testing.T) {
	h, _ := mustHandler(t)
	raw := `[{"name":"run","kind":"tool","runtime":"bash","lang":"bash","body":"echo hi","schema":"{\"type\":\"object\"}"}]`
	if resp := h.handleSaveCap(map[string]any{
		"name": "listed", "description": "d", "scope": "user", "scripts": raw,
		"purpose":  "a long purpose",
		"sections": `[{"name":"Purpose"},{"name":"Scripts"},{"name":"Notes","body":"\nnote text\n"}]`,
	}); resp.Error != "" {
		t.Fatalf("save_cap: %s", resp.Error)
	}

	list := unmarshalCaps(t, h.handleGetCaps(map[string]any{}))
	if len(list) != 1 {
		t.Fatalf("list = %d caps, want 1", len(list))
	}
	if list[0].Meta.Purpose != "" || list[0].Meta.Preamble != "" || list[0].Meta.Sections != nil {
		t.Errorf("list mode shipped the documentation: purpose=%q preamble=%q sections=%+v",
			list[0].Meta.Purpose, list[0].Meta.Preamble, list[0].Meta.Sections)
	}

	full := unmarshalCaps(t, h.handleGetCaps(map[string]any{"name": "listed"}))
	if len(full) != 1 {
		t.Fatalf("name-filtered = %d caps, want 1", len(full))
	}
	if full[0].Meta.Purpose != "a long purpose" || len(full[0].Meta.Sections) != 3 {
		t.Errorf("the name-filtered call lost the documentation: purpose=%q sections=%+v",
			full[0].Meta.Purpose, full[0].Meta.Sections)
	}
}

// Clearing the purpose must not be undone by the export substituting the
// description for a row that never carried one.
func TestClearedPurposeStaysCleared(t *testing.T) {
	h, _ := mustHandler(t)
	dir := t.TempDir()
	h.capsDir = dir
	raw := `[{"name":"run","kind":"tool","runtime":"bash","lang":"bash","body":"echo hi","schema":"{\"type\":\"object\"}"}]`

	if resp := h.handleSaveCap(map[string]any{
		"name": "cleared", "description": "what it does", "scope": "user",
		"purpose": "first words", "scripts": raw,
	}); resp.Error != "" {
		t.Fatalf("seed save_cap: %s", resp.Error)
	}
	if resp := h.handleSaveCap(map[string]any{"name": "cleared", "purpose": ""}); resp.Error != "" {
		t.Fatalf("clear purpose: %s", resp.Error)
	}
	if got := activeCapMeta(t, h, "cleared").Purpose; got != "" {
		t.Fatalf("stored purpose = %q after clearing, want empty", got)
	}

	capPath := filepath.Join(dir, "cleared", "CAP.md")
	SyncCapsFromDisk(h, dir, "")
	out, err := os.ReadFile(capPath)
	if err != nil {
		t.Fatalf("read the exported file: %v", err)
	}
	if strings.Contains(string(out), "## Purpose\n\nwhat it does") {
		t.Errorf("the export put the description back into the purpose:\n%s", out)
	}
	if got := activeCapMeta(t, h, "cleared").Purpose; got != "" {
		t.Errorf("purpose = %q after the round trip, want it to stay cleared", got)
	}
}

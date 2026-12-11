package capfile

import (
	"database/sql"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

// The delete is irreversible and its third stage now touches the filesystem, so
// these tests run the real body with node against a temp HOME holding real
// SQLite files: assertions on the JSON alone would not show that the directory is
// gone, and assertions on the file alone would not show that the databases were
// cleaned first.
//
// The three stages are ordered on purpose. A failure in the databases aborts
// before the disk stage, and a failure on disk is reported in the JSON instead of
// being swallowed — an rm that silently fails would make the delete look
// permanent while SyncCapsFromDisk re-imports the cap at the next daemon start.

const capDeleteDiskCapName = "fixture_cap"

// capDeleteFixture is one temp HOME with the three stores the cap knows.
type capDeleteFixture struct {
	home string
}

func newCapDeleteFixture(t *testing.T) *capDeleteFixture {
	t.Helper()
	return &capDeleteFixture{home: t.TempDir()}
}

func (f *capDeleteFixture) capsDir() string { return filepath.Join(f.home, ".claude", "caps") }
func (f *capDeleteFixture) capDir(name string) string {
	return filepath.Join(f.capsDir(), name)
}
func (f *capDeleteFixture) dataDir() string { return filepath.Join(f.home, ".claude", "yesmem") }

// writeCapDir creates <capsDir>/<name>/CAP.md with the minimum a cap dir has.
func (f *capDeleteFixture) writeCapDir(t *testing.T, name, scope string) {
	t.Helper()
	dir := f.capDir(name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir cap dir: %v", err)
	}
	body := "---\nname: " + name + "\ndescription: fixture\nscope: " + scope + "\n---\n\n## Purpose\n\nfixture\n"
	if err := os.WriteFile(filepath.Join(dir, "CAP.md"), []byte(body), 0o644); err != nil {
		t.Fatalf("write CAP.md: %v", err)
	}
}

// writeManifest writes the installation's provenance file next to the cap dirs.
// The installer keeps it there (capfile/manifest.go), so a name listed in it is a
// bundled cap that `yesmem update` reinstalls.
func (f *capDeleteFixture) writeManifest(t *testing.T, names ...string) {
	t.Helper()
	if err := os.MkdirAll(f.capsDir(), 0o755); err != nil {
		t.Fatalf("mkdir caps dir: %v", err)
	}
	var b strings.Builder
	b.WriteString("caps:\n")
	for _, n := range names {
		b.WriteString("  - name: " + n + "\n    derived_from_hash: " +
			strings.Repeat("a", 64) + "\n    revision: 1\n")
	}
	if err := os.WriteFile(filepath.Join(f.capsDir(), "manifest.yaml"), []byte(b.String()), 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
}

// writeConfig writes the installation's config.yaml, which the handler reads for
// a configured caps_dir (the daemon resolves the same file through
// config.CapsDirPath).
func (f *capDeleteFixture) writeConfig(t *testing.T, body string) {
	t.Helper()
	if err := os.MkdirAll(f.dataDir(), 0o755); err != nil {
		t.Fatalf("mkdir data dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(f.dataDir(), "config.yaml"), []byte(body), 0o644); err != nil {
		t.Fatalf("write config.yaml: %v", err)
	}
}

// writeLearnings creates yesmem.db with only the columns the handler reads.
func (f *capDeleteFixture) writeLearnings(t *testing.T, rows ...[3]string) {
	t.Helper()
	if err := os.MkdirAll(f.dataDir(), 0o755); err != nil {
		t.Fatalf("mkdir data dir: %v", err)
	}
	db, err := sql.Open("sqlite", filepath.Join(f.dataDir(), "yesmem.db"))
	if err != nil {
		t.Fatalf("open yesmem.db: %v", err)
	}
	defer db.Close()
	// knowledge_gaps is part of the real schema and the handler aborts the delete
	// when a gap resolves to one of the rows, so the fixture carries it too.
	for _, q := range []string{
		`CREATE TABLE learnings (
			id            INTEGER PRIMARY KEY,
			content       TEXT,
			category      TEXT,
			project       TEXT,
			superseded_by INTEGER
		)`,
		`CREATE TABLE knowledge_gaps (id INTEGER PRIMARY KEY, topic TEXT, resolved_by INTEGER)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("create %q: %v", q, err)
		}
	}
	for _, r := range rows {
		if _, err := db.Exec(`INSERT INTO learnings (content, category, project, superseded_by)
			VALUES (?, ?, ?, NULL)`, r[0], r[1], r[2]); err != nil {
			t.Fatalf("insert learning: %v", err)
		}
	}
}

// writeCapStore creates caps.db with one data table and the meta row.
func (f *capDeleteFixture) writeCapStore(t *testing.T, name string) {
	t.Helper()
	if err := os.MkdirAll(f.dataDir(), 0o755); err != nil {
		t.Fatalf("mkdir data dir: %v", err)
	}
	db, err := sql.Open("sqlite", filepath.Join(f.dataDir(), "caps.db"))
	if err != nil {
		t.Fatalf("open caps.db: %v", err)
	}
	defer db.Close()
	for _, q := range []string{
		`CREATE TABLE cap_store_meta (cap_name TEXT PRIMARY KEY)`,
		`INSERT INTO cap_store_meta VALUES ('` + name + `')`,
		`CREATE TABLE cap_` + name + `__rows (x INTEGER)`,
		`INSERT INTO cap_` + name + `__rows VALUES (1)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("cap store fixture %q: %v", q, err)
		}
	}
}

// run executes the shipped cap body with node. The body is read from the CAP.md
// and nothing is stubbed except the daemon-side extras it does not use: sh() is
// the real execSync, so sqlite3 and rm are the real ones.
func (f *capDeleteFixture) run(t *testing.T, capName string) map[string]any {
	t.Helper()
	requireLinuxCapHost(t)
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed: the cap body can only be run with it")
	}
	body := bundledScript(t, capDeletePath, "cap_delete")

	module := filepath.Join(t.TempDir(), "cap.mjs")
	script := `import { execSync } from 'node:child_process';
if (!process.env.HOME || process.env.HOME !== process.env.CAP_DELETE_HOME) {
  throw new Error('HOME did not take effect: refusing to run a delete against a real home');
}
const sh = (cmd) => execSync(cmd, {encoding: 'utf8'}).toString();
const handler = ` + body + `;
const out = await handler({cap_name: process.env.CAP_DELETE_NAME});
console.log(JSON.stringify(out));
`
	if err := os.WriteFile(module, []byte(script), 0o644); err != nil {
		t.Fatalf("write module: %v", err)
	}

	cmd := exec.Command(node, module)
	// NODE_OPTIONS may carry a --require pointing at a path outside the test's
	// world (this machine preloads ~/.claude/yesmem/injector.js, and under a
	// sandbox with a masked home that file does not exist, so node dies before the
	// body runs). The cap body needs no preload.
	cmd.Env = append(envWithoutNodePreload(), "HOME="+f.home, "CAP_DELETE_HOME="+f.home, "CAP_DELETE_NAME="+capName)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("run the cap body: %v\n%s", err, out)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	var res map[string]any
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &res); err != nil {
		t.Fatalf("parse the result: %v\n%s", err, out)
	}
	return res
}

func (f *capDeleteFixture) notes(t *testing.T, res map[string]any) string {
	t.Helper()
	raw, ok := res["notes"].([]any)
	if !ok {
		return ""
	}
	parts := make([]string, 0, len(raw))
	for _, n := range raw {
		s, _ := n.(string)
		parts = append(parts, s)
	}
	return strings.Join(parts, " | ")
}

func (f *capDeleteFixture) diskRemoved(t *testing.T, res map[string]any) bool {
	t.Helper()
	disk, ok := res["disk"].(map[string]any)
	if !ok {
		t.Fatalf("result carries no disk stage: %v", res)
	}
	removed, _ := disk["removed"].(bool)
	return removed
}

func (f *capDeleteFixture) learningsCount(t *testing.T) int {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(f.dataDir(), "yesmem.db"))
	if err != nil {
		t.Fatalf("open yesmem.db: %v", err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM learnings`).Scan(&n); err != nil {
		t.Fatalf("count learnings: %v", err)
	}
	return n
}

// The whole point of the change: the directory is gone, the row is gone, the data
// tables are gone, and the result says so.
func TestCapDelete_RemovesTheCapDirectory(t *testing.T) {
	f := newCapDeleteFixture(t)
	f.writeCapDir(t, capDeleteDiskCapName, "user")
	f.writeLearnings(t, [3]string{capDeleteDiskCapName + " — fixture", "cap", "/proj/a"})
	f.writeCapStore(t, capDeleteDiskCapName)

	res := f.run(t, capDeleteDiskCapName)

	if !f.diskRemoved(t, res) {
		t.Fatalf("disk.removed = false, want true: %v", res)
	}
	if _, err := os.Stat(f.capDir(capDeleteDiskCapName)); !os.IsNotExist(err) {
		t.Errorf("cap directory still on disk after the delete: err=%v", err)
	}
	if n := f.learningsCount(t); n != 0 {
		t.Errorf("learnings rows left: %d, want 0", n)
	}
	disk, _ := res["disk"].(map[string]any)
	if path, _ := disk["path"].(string); path != f.capDir(capDeleteDiskCapName) {
		t.Errorf("disk.path = %q, want %q", path, f.capDir(capDeleteDiskCapName))
	}
}

// A removed bundled cap must say that `yesmem update` brings it back: silence
// there makes the delete look permanent while the installer restores the body.
func TestCapDelete_NotesThatABundledCapComesBack(t *testing.T) {
	f := newCapDeleteFixture(t)
	f.writeCapDir(t, capDeleteDiskCapName, "user")
	f.writeManifest(t, capDeleteDiskCapName)
	f.writeLearnings(t, [3]string{capDeleteDiskCapName + " — fixture", "cap", ""})

	res := f.run(t, capDeleteDiskCapName)

	if !f.diskRemoved(t, res) {
		t.Fatalf("the bundled cap directory was not removed: %v", res)
	}
	notes := f.notes(t, res)
	if !strings.Contains(notes, "bundled") || !strings.Contains(notes, "yesmem update") {
		t.Errorf("notes do not say the bundled cap comes back with `yesmem update`: %q", notes)
	}
}

// A cap whose name is not in the manifest is not bundled: no note, no claim.
func TestCapDelete_DoesNotClaimABundledCapWithoutAManifestEntry(t *testing.T) {
	f := newCapDeleteFixture(t)
	f.writeCapDir(t, capDeleteDiskCapName, "user")
	f.writeManifest(t, "some_other_cap")
	f.writeLearnings(t, [3]string{capDeleteDiskCapName + " — fixture", "cap", ""})

	res := f.run(t, capDeleteDiskCapName)

	if !f.diskRemoved(t, res) {
		t.Fatalf("disk.removed = false, want true: %v", res)
	}
	if notes := f.notes(t, res); strings.Contains(notes, "bundled") {
		t.Errorf("an unbundled cap was reported as bundled: %q", notes)
	}
}

// The caps directory is shared: only the exact <name>/ may disappear.
func TestCapDelete_LeavesSiblingCapDirectoriesAlone(t *testing.T) {
	f := newCapDeleteFixture(t)
	f.writeCapDir(t, capDeleteDiskCapName, "user")
	f.writeCapDir(t, "sibling_cap", "user")
	f.writeLearnings(t, [3]string{capDeleteDiskCapName + " — fixture", "cap", ""})

	res := f.run(t, capDeleteDiskCapName)

	if !f.diskRemoved(t, res) {
		t.Fatalf("disk.removed = false, want true: %v", res)
	}
	if _, err := os.Stat(filepath.Join(f.capDir("sibling_cap"), "CAP.md")); err != nil {
		t.Errorf("the sibling cap was damaged: %v", err)
	}
}

// A symlinked cap dir must not be followed: removing it could take a directory
// outside the caps dir with it.
func TestCapDelete_DoesNotFollowASymlinkedCapDirectory(t *testing.T) {
	f := newCapDeleteFixture(t)
	if err := os.MkdirAll(f.capsDir(), 0o755); err != nil {
		t.Fatalf("mkdir caps dir: %v", err)
	}
	target := filepath.Join(t.TempDir(), "outside")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatalf("mkdir target: %v", err)
	}
	keep := filepath.Join(target, "keep.txt")
	if err := os.WriteFile(keep, []byte("do not delete"), 0o644); err != nil {
		t.Fatalf("write target file: %v", err)
	}
	if err := os.Symlink(target, f.capDir(capDeleteDiskCapName)); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	f.writeLearnings(t, [3]string{capDeleteDiskCapName + " — fixture", "cap", ""})

	res := f.run(t, capDeleteDiskCapName)

	if f.diskRemoved(t, res) {
		t.Error("disk.removed = true for a symlinked cap dir, want false")
	}
	if _, err := os.Stat(keep); err != nil {
		t.Errorf("the symlink target was deleted: %v", err)
	}
	if notes := f.notes(t, res); !strings.Contains(notes, "symlink") {
		t.Errorf("notes do not name the refused symlink: %q", notes)
	}
}

// A disk failure must be reported, not swallowed: the databases are already
// committed at that point, so the caller has to learn that half of the delete
// happened.
func TestCapDelete_ReportsADiskFailure(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores the directory mode this test relies on")
	}
	f := newCapDeleteFixture(t)
	f.writeCapDir(t, capDeleteDiskCapName, "user")
	f.writeLearnings(t, [3]string{capDeleteDiskCapName + " — fixture", "cap", ""})
	// Without write permission on the caps dir rm cannot unlink the entry.
	if err := os.Chmod(f.capsDir(), 0o555); err != nil {
		t.Fatalf("chmod caps dir: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(f.capsDir(), 0o755) })

	res := f.run(t, capDeleteDiskCapName)

	if f.diskRemoved(t, res) {
		t.Fatalf("disk.removed = true although the unlink could not work: %v", res)
	}
	notes := f.notes(t, res)
	disk, _ := res["disk"].(map[string]any)
	_, hasErr := disk["error"]
	if !hasErr && !strings.Contains(notes, "could not remove") {
		t.Errorf("a failed disk stage was not reported: %v", res)
	}
	if n := f.learningsCount(t); n != 0 {
		t.Errorf("the databases were not cleaned before the disk failure: %d rows left", n)
	}
}

// No learnings row is the "only the cap store was cleaned" path. The directory
// still has to go, otherwise the cap returns at the next daemon start with no
// database state at all.
func TestCapDelete_RemovesTheDirectoryWithoutALearningsRow(t *testing.T) {
	f := newCapDeleteFixture(t)
	f.writeCapDir(t, capDeleteDiskCapName, "user")
	f.writeCapStore(t, capDeleteDiskCapName)

	res := f.run(t, capDeleteDiskCapName)

	if !f.diskRemoved(t, res) {
		t.Fatalf("disk.removed = false on the no-learnings path: %v", res)
	}
	if _, err := os.Stat(f.capDir(capDeleteDiskCapName)); !os.IsNotExist(err) {
		t.Errorf("cap directory still on disk: err=%v", err)
	}
}

// A store that cannot answer the guard must not be read as "nothing left": the
// shared directory would be deleted while another project still owns that name.
// A sh() that returns stdout instead of throwing is exactly how that silent
// answer would arrive (CAP.md, "Failure handling"), so the guard carries the same
// completion sentinel as the transactions.
func TestCapDelete_KeepsTheDirectoryWhenTheGuardCannotBeAnswered(t *testing.T) {
	f := newCapDeleteFixture(t)
	f.writeCapDir(t, capDeleteDiskCapName, "user")
	if err := os.MkdirAll(f.dataDir(), 0o755); err != nil {
		t.Fatalf("mkdir data dir: %v", err)
	}
	db, err := sql.Open("sqlite", filepath.Join(f.dataDir(), "yesmem.db"))
	if err != nil {
		t.Fatalf("open yesmem.db: %v", err)
	}
	// No superseded_by column: the guard query fails, the delete queries do not.
	for _, q := range []string{
		`CREATE TABLE learnings (id INTEGER PRIMARY KEY, content TEXT, category TEXT, project TEXT)`,
		`CREATE TABLE knowledge_gaps (id INTEGER PRIMARY KEY, topic TEXT, resolved_by INTEGER)`,
		`INSERT INTO learnings (content, category, project) VALUES ('` + capDeleteDiskCapName + ` — fixture', 'cap', '/proj/a')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("fixture %q: %v", q, err)
		}
	}
	db.Close()

	res := f.run(t, capDeleteDiskCapName)

	if f.diskRemoved(t, res) {
		t.Errorf("disk.removed = true although the guard could not be answered: %v", res)
	}
	if _, err := os.Stat(f.capDir(capDeleteDiskCapName)); err != nil {
		t.Errorf("the directory was removed without a clean guard answer: %v", err)
	}
	if notes := f.notes(t, res); !strings.Contains(notes, "could not ask") {
		t.Errorf("notes do not say the guard failed: %q", notes)
	}
}

// The caps directory is configurable (config.CapsDirPath honours caps_dir). A
// hardcoded <HOME>/.claude/caps would leave the real directory behind and
// SyncCapsFromDisk would re-import the cap — the exact bug this stage fixes.
func TestCapDelete_HonoursAConfiguredCapsDir(t *testing.T) {
	f := newCapDeleteFixture(t)
	f.writeConfig(t, "caps_dir: custom_caps\n")
	custom := filepath.Join(f.home, "custom_caps", capDeleteDiskCapName)
	if err := os.MkdirAll(custom, 0o755); err != nil {
		t.Fatalf("mkdir custom cap dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(custom, "CAP.md"), []byte("---\nname: "+capDeleteDiskCapName+"\n---\n"), 0o644); err != nil {
		t.Fatalf("write custom CAP.md: %v", err)
	}
	// A stale copy at the default path must survive: it is not this installation's.
	f.writeCapDir(t, capDeleteDiskCapName, "user")
	f.writeLearnings(t, [3]string{capDeleteDiskCapName + " — fixture", "cap", ""})

	res := f.run(t, capDeleteDiskCapName)

	if !f.diskRemoved(t, res) {
		t.Fatalf("disk.removed = false with a configured caps_dir: %v", res)
	}
	if _, err := os.Stat(custom); !os.IsNotExist(err) {
		t.Errorf("the configured caps dir was not cleaned: %v", err)
	}
	if _, err := os.Stat(f.capDir(capDeleteDiskCapName)); err != nil {
		t.Errorf("the same-named directory at the default path was removed although it is not this installation's: %v", err)
	}
}

// An active cap row of the same name must keep the shared disk path: the caps
// directory is not per project, so the row of another project still owns the
// file. This is the rule the disk stage has to consult after the databases are
// done — a concurrent save between the two statements is what it protects.
func TestCapDelete_KeepsTheDirectoryWhileAnActiveRowRemains(t *testing.T) {
	body := stripComments(capDeleteBody(t))
	if !strings.Contains(body, "superseded_by IS NULL") {
		t.Error("the disk stage does not ask whether an active cap row with this name remains")
	}
	if !strings.Contains(body, "kept") {
		t.Error("the disk stage cannot report that it kept the directory")
	}
}

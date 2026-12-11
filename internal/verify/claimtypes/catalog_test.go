package claimtypes

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/carsteneu/yesmem/internal/verify/engine"
)

// formerDefaults is the language data as it stood in Go code before the catalog
// existed. The embedded file has to reproduce it value for value: a language is
// data, and moving data out of the code must not change what a claim decides.
func formerDefaults() []engine.Language {
	return []engine.Language{
		{
			Name:             "go",
			Extensions:       []string{".go"},
			TestFilePatterns: []string{`_test\.go$`},
			TestCommand:      "go test ./...",
			CoverageCommand:  "go test -coverprofile=.yesmem-cover.out ./...",
			CoverageFormat:   "go-cover",
			CoverageArtifact: ".yesmem-cover.out",
			BuildErrorPatterns: []string{
				`(?m)^# `,
				`(?m)^\./[^\s:]*\.go:\d+(?::\d+)?: `,
				`\[build failed\]`,
			},
			SandboxReadOnly: []string{engine.ToolEnv("GOMODCACHE")},
			SandboxEnv: map[string]string{
				"GOMODCACHE":  engine.ToolEnv("GOMODCACHE"),
				"GOCACHE":     engine.CacheDirPlaceholder,
				"TMPDIR":      engine.SandboxTmpDir,
				"GOFLAGS":     "-mod=mod",
				"CGO_ENABLED": "0",
			},
			Requires: []string{"go"},
		},
		{
			Name:             "php",
			Extensions:       []string{".php"},
			TestFilePatterns: []string{`Test\.php$`},
			TestCommand:      "vendor/bin/phpunit",
			CoverageCommand:  "vendor/bin/phpunit --coverage-cobertura .yesmem-coverage.xml",
			CoverageFormat:   "cobertura",
			CoverageArtifact: ".yesmem-coverage.xml",
			BuildErrorPatterns: []string{
				`(?i)PHP Parse error`,
				`(?i)PHP Fatal error:  Uncaught (?:Error|TypeError|ParseError)`,
				`(?i)Cannot declare .* because the name is already in use`,
			},
		},
		{
			Name:             "python",
			Extensions:       []string{".py"},
			TestFilePatterns: []string{`^test_.*\.py$`, `_test\.py$`},
			TestCommand:      "python3 -m pytest -q",
			CoverageCommand:  "python3 -m pytest -q --cov-report=xml:.yesmem-coverage.xml",
			CoverageFormat:   "cobertura",
			CoverageArtifact: ".yesmem-coverage.xml",
			BuildErrorPatterns: []string{
				`(?i)\bSyntaxError\b`,
				`(?i)\bIndentationError\b`,
			},
		},
	}
}

// The catalog is the source of the default languages now. The claim kinds read
// these fields, so a value that drifted in the move out of Go code would change
// a verdict nobody asked to change.
func TestTheEmbeddedCatalogReproducesTheFormerDefaults(t *testing.T) {
	if got, want := DefaultLanguages(), formerDefaults(); !reflect.DeepEqual(got, want) {
		t.Fatalf("DefaultLanguages() = %+v\nwant %+v", got, want)
	}
}

// node was never a gate language: a project that never asked for a JS suite must
// not be handed one when it changes a .ts file. It stays a proposal, so a
// package.json is still detected and offered.
func TestNodeStaysAProposalOnly(t *testing.T) {
	catalog := BuiltinCatalog()
	var node *CatalogEntry
	for index := range catalog {
		if catalog[index].Language.Name == "node" {
			node = &catalog[index]
		}
	}
	if node == nil {
		t.Fatal("no node entry in the built-in catalog")
	}
	if !node.ProposeOnly {
		t.Error("node is not marked propose_only, so it would become a gate language")
	}
	for _, language := range DefaultLanguages() {
		if language.Name == "node" {
			t.Fatal("node is a default gate language, which changes what .js/.ts files resolve to")
		}
	}
	if got := len(DefaultLanguages()); got != 3 {
		t.Errorf("default languages = %d, want 3 (go, php, python)", got)
	}
}

// Detection is catalog data too: every entry says which manifests make it a
// candidate, and what has to be present before its command can run.
func TestTheBuiltinCatalogNamesItsManifests(t *testing.T) {
	cases := map[string]struct {
		files   []string
		require []string
	}{
		"go":     {files: []string{"go.mod"}},
		"php":    {files: []string{"composer.json"}, require: []string{"vendor/bin/phpunit"}},
		"node":   {files: []string{"package.json"}},
		"python": {files: []string{"pyproject.toml", "requirements.txt", "setup.py"}},
	}
	for name, want := range cases {
		entry, ok := catalogEntryNamed(BuiltinCatalog(), name)
		if !ok {
			t.Fatalf("no %q entry", name)
		}
		if entry.Detect == nil {
			t.Fatalf("%s: no detection rule", name)
		}
		if !reflect.DeepEqual(entry.Detect.Files, want.files) {
			t.Errorf("%s: detect files = %v, want %v", name, entry.Detect.Files, want.files)
		}
		if !reflect.DeepEqual(entry.Detect.RequireFiles, want.require) {
			t.Errorf("%s: require files = %v, want %v", name, entry.Detect.RequireFiles, want.require)
		}
	}
	// npm writes a placeholder into every new package.json and it exits non-zero
	// by design; proposing "npm test" for it would write a profile that can only
	// fail.
	node, _ := catalogEntryNamed(BuiltinCatalog(), "node")
	if node.Detect.RequireJSON == nil || node.Detect.RequireJSON.Key != "scripts.test" {
		t.Fatalf("node: no scripts.test requirement: %+v", node.Detect)
	}
	if len(node.Detect.RequireJSON.Placeholders) == 0 {
		t.Error("node: npm's placeholder is not named, so it would be proposed as a suite")
	}
}

// The point of the catalog: a language nobody wrote Go code for. Rust is the
// example from the docs, and this test is the proof that the example works.
func TestAUserCatalogAddsALanguageWithoutACodeChange(t *testing.T) {
	dataDir := catalogDir(t)
	writeCatalog(t, dataDir, `languages:
  - name: rust
    detect:
      files: [Cargo.toml]
    source_extensions: [".rs"]
    test_file_patterns: ["_test\\.rs$"]
    test_command: cargo test --offline
    build_error_patterns: ["(?m)^error\\[E\\d+\\]"]
    requires: [cargo]
    sandbox_readonly: ["{toolenv:CARGO_HOME}"]
    sandbox_env:
      CARGO_TARGET_DIR: "{cache}"
`)

	catalog := LoadCatalog(dataDir)
	if len(catalog.Warnings) != 0 {
		t.Fatalf("warnings = %v, want none", catalog.Warnings)
	}
	rust, ok := languageNamedOK(catalog.Languages(), "rust")
	if !ok {
		t.Fatalf("the catalog added no rust entry: %+v", catalog.Languages())
	}
	if rust.TestCommand != "cargo test --offline" {
		t.Errorf("test command = %q", rust.TestCommand)
	}
	if len(rust.SandboxReadOnly) != 1 || rust.SandboxReadOnly[0] != engine.ToolEnv("CARGO_HOME") {
		t.Errorf("read-only roots = %v", rust.SandboxReadOnly)
	}
	// The built-in entries are still there: a mixed repository keeps its other
	// languages, and the catalog only adds.
	if len(catalog.Languages()) != 4 {
		t.Errorf("languages = %d, want 4 (go, php, python, rust)", len(catalog.Languages()))
	}
	// A gate has to be able to reach the file at all: this is what "the gate
	// covers the files" means at the data layer.
	rules := compileLanguages(catalog.Languages())
	if got, ok := rules.forFile("src/lib.rs"); !ok || got.language.Name != "rust" {
		t.Fatalf(".rs resolved to %v (%v), want rust", got.language.Name, ok)
	}
}

// The same replacement rules as the project profile: a field the operator names
// replaces the built-in one, a field they leave out keeps it.
func TestTheUserCatalogOverridesOneField(t *testing.T) {
	dataDir := catalogDir(t)
	writeCatalog(t, dataDir, `languages:
  - name: go
    test_command: go test -count=1 ./...
`)

	catalog := LoadCatalog(dataDir)
	goEntry, ok := languageNamedOK(catalog.Languages(), "go")
	if !ok {
		t.Fatal("no go entry")
	}
	if goEntry.TestCommand != "go test -count=1 ./..." {
		t.Errorf("test command = %q, want the operator's", goEntry.TestCommand)
	}
	if len(goEntry.SandboxEnv) == 0 || goEntry.SandboxEnv["GOMODCACHE"] != engine.ToolEnv("GOMODCACHE") {
		t.Errorf("the operator's entry lost the built-in sandbox bridge: %+v", goEntry.SandboxEnv)
	}
}

// An operator's typo must not take the gate down: the entry is reported with its
// file and its name, and every other entry keeps working.
func TestABrokenUserEntryLeavesTheRestUsable(t *testing.T) {
	dataDir := catalogDir(t)
	writeCatalog(t, dataDir, `languages:
  - name: rust
    source_extensions: [".rs"]
    test_file_patterns: ["_test\\.rs$"]
    test_command: cargo test
    build_error_patterns: ["(?m)^error"]
  - name: broken
    source_extensions: ["rs"]
    test_command: broken test
  - name: alsocatalog
    source_extensions: [".x"]
    test_file_patterns: ["x$"]
    test_command: x test
    unknown_field: 1
`)

	catalog := LoadCatalog(dataDir)
	if len(catalog.Warnings) != 2 {
		t.Fatalf("warnings = %v, want two (one per broken entry)", catalog.Warnings)
	}
	joined := strings.Join(catalog.Warnings, "\n")
	for _, want := range []string{CatalogFileName, "broken", "alsocatalog"} {
		if !strings.Contains(joined, want) {
			t.Errorf("warnings do not name %q:\n%s", want, joined)
		}
	}
	if _, ok := languageNamedOK(catalog.Languages(), "rust"); !ok {
		t.Fatalf("the readable entry is gone because another one is broken: %+v", catalog.Languages())
	}
	if _, ok := languageNamedOK(catalog.Languages(), "broken"); ok {
		t.Error("the broken entry was applied")
	}
	if len(catalog.Languages()) != 4 {
		t.Errorf("languages = %d, want the three defaults and rust", len(catalog.Languages()))
	}
}

// No catalog file is the ordinary case and not a warning: the built-ins apply
// exactly as they did before the catalog existed.
func TestAMissingCatalogLeavesTheBuiltins(t *testing.T) {
	catalog := LoadCatalog(catalogDir(t))
	if len(catalog.Warnings) != 0 {
		t.Fatalf("warnings = %v, want none for a missing file", catalog.Warnings)
	}
	if got, want := catalog.Languages(), DefaultLanguages(); !reflect.DeepEqual(got, want) {
		t.Fatalf("languages = %+v, want the built-in entries", got)
	}
	// A caller without a data directory (a test, a library use) has no operator
	// catalog by definition.
	if got := LoadCatalog("").Languages(); !reflect.DeepEqual(got, DefaultLanguages()) {
		t.Fatalf("LoadCatalog(\"\") = %+v, want the built-in entries", got)
	}
}

// The catalog lives where the daemon keeps its own state, and the caller passes
// that directory in: a second hardcoded home layout is what this file avoids.
func TestTheCatalogPathDerivesFromTheDataDirectory(t *testing.T) {
	dir := t.TempDir()
	if got, want := CatalogPath(dir), filepath.Join(dir, CatalogFileName); got != want {
		t.Errorf("CatalogPath = %q, want %q", got, want)
	}
	if CatalogPath("") != "" {
		t.Error("an empty data directory named a catalog path")
	}
}

// A project profile is repository-controlled and the catalog is not: detection
// is the operator's business, so a repository must not be able to declare a
// detection rule the verifier would apply.
func TestAProjectProfileCannotCarryDetectionRules(t *testing.T) {
	repo := profileRepo(t, "detect-in-project")
	writeRawProfile(t, repo, "languages:\n"+
		"  - name: go\n"+
		"    detect:\n"+
		"      files: [Cargo.toml]\n")

	_, err := ResolveLanguages(repo, DefaultLanguages())
	if err == nil {
		t.Fatal("a project profile declared a detection rule and was accepted")
	}
	if !strings.Contains(err.Error(), "detect") {
		t.Errorf("error = %v, want it to name the field", err)
	}
}

// A detection rule without a placeholder is not a mistake: the key only has to
// carry a value. npm's generated placeholder is data one entry names, not a rule
// every manifest has to satisfy.
func TestADetectionRuleNeedsNoPlaceholder(t *testing.T) {
	dir := catalogDir(t)
	writeCatalog(t, dir, `languages:
  - name: rust
    detect:
      files: [Cargo.toml]
      require_json_key:
        file: Cargo.toml
        key: package.name
    source_extensions: [".rs"]
    test_file_patterns: ["_test\\.rs$"]
    test_command: cargo test
    build_error_patterns: ["(?m)^error"]
`)
	catalog := LoadCatalog(dir)
	if len(catalog.Warnings) != 0 {
		t.Fatalf("warnings = %v, want none for a rule without a placeholder", catalog.Warnings)
	}
	if _, ok := languageNamedOK(catalog.Languages(), "rust"); !ok {
		t.Fatal("the entry was refused")
	}
}

// The catalog declares 'languages' and nothing else. A top-level key from the
// project profile would be a rule the catalog never applies, so it is named
// instead of ignored.
func TestTheCatalogRejectsAnUnknownTopLevelKey(t *testing.T) {
	dir := catalogDir(t)
	writeCatalog(t, dir, `diff_base: integration
languages:
  - name: rust
    source_extensions: [".rs"]
    test_file_patterns: ["_test\\.rs$"]
    test_command: cargo test
`)
	catalog := LoadCatalog(dir)
	if len(catalog.Warnings) != 1 {
		t.Fatalf("warnings = %v, want one naming the key", catalog.Warnings)
	}
	for _, want := range []string{CatalogFileName, "diff_base"} {
		if !strings.Contains(catalog.Warnings[0], want) {
			t.Errorf("warning %q does not name %q", catalog.Warnings[0], want)
		}
	}
	if _, ok := languageNamedOK(catalog.Languages(), "rust"); ok {
		t.Error("a file with an unknown top-level key was applied")
	}
}

// A verdict travels to logs and messages, so a warning must not carry the
// operator's home layout: a host path in a session log is a leak the project
// fixes everywhere else by rendering the home as <home>.
func TestAnUnreadableCatalogNamesNoHostPath(t *testing.T) {
	dir := catalogDir(t)
	writeCatalog(t, dir, "languages:\n  - name: rust\n    source_extensions: [\".rs\"]\n"+
		"    test_file_patterns: [\"x$\"]\n    test_command: cargo test\n")
	path := CatalogPath(dir)
	if err := os.Chmod(path, 0o000); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0o644) })
	if os.Geteuid() == 0 {
		t.Skip("root reads a file with mode 0000")
	}

	catalog := LoadCatalog(dir)
	if len(catalog.Warnings) != 1 {
		t.Fatalf("warnings = %v, want one", catalog.Warnings)
	}
	if strings.Contains(catalog.Warnings[0], dir) {
		t.Errorf("the warning carries the host path: %q", catalog.Warnings[0])
	}
	if !strings.Contains(catalog.Warnings[0], "cannot be read") {
		t.Errorf("warning = %q, want it to say that the file cannot be read", catalog.Warnings[0])
	}
	if len(catalog.Languages()) != 3 {
		t.Errorf("languages = %d, want the built-in three", len(catalog.Languages()))
	}
}

// One file must not be able to turn into thousands of findings: the verifier
// runs on a single slot, and a warning is a verdict that travels.
func TestTheCatalogBoundsHowManyWarningsOneFileCauses(t *testing.T) {
	dir := catalogDir(t)
	var body strings.Builder
	body.WriteString("languages:\n")
	for index := 0; index < MaxCatalogWarnings+10; index++ {
		fmt.Fprintf(&body, "  - name: broken%d\n    bogus: 1\n", index)
	}
	writeCatalog(t, dir, body.String())

	catalog := LoadCatalog(dir)
	if len(catalog.Warnings) != MaxCatalogWarnings+1 {
		t.Fatalf("warnings = %d, want %d and one summary", len(catalog.Warnings), MaxCatalogWarnings)
	}
	summary := catalog.Warnings[len(catalog.Warnings)-1]
	if !strings.Contains(summary, "and 10 more") {
		t.Errorf("summary = %q, want it to count the rest", summary)
	}
}

// A pipe at the catalog path must not block the verifier's only slot: open(2)
// on a FIFO waits for a writer, so the read refuses the type before it reads.
func TestACatalogThatIsNotARegularFileDoesNotBlock(t *testing.T) {
	dir := catalogDir(t)
	if err := syscall.Mkfifo(CatalogPath(dir), 0o600); err != nil {
		t.Skipf("mkfifo is not available here: %v", err)
	}

	done := make(chan Catalog, 1)
	go func() { done <- LoadCatalog(dir) }()
	select {
	case catalog := <-done:
		if len(catalog.Warnings) != 1 {
			t.Fatalf("warnings = %v, want one about the file type", catalog.Warnings)
		}
		if !strings.Contains(catalog.Warnings[0], "regular file") {
			t.Errorf("warning = %q, want it to name the requirement", catalog.Warnings[0])
		}
	case <-time.After(10 * time.Second):
		t.Fatal("LoadCatalog blocked on a FIFO")
	}
}

// A catalogued language becomes a gate language, so it has to carry what a
// quality claim needs: without test-file patterns every file is a production
// line and a test is mutated; without build-error patterns a build failure is
// counted as a killed mutant. An entry that cannot supply them is refused by name
// instead of quietly degrading every claim about its files.
func TestACataloguedLanguageWithoutPatternsIsRefused(t *testing.T) {
	dir := catalogDir(t)
	writeCatalog(t, dir, `languages:
  - name: rust
    source_extensions: [".rs"]
    test_command: cargo test
`)
	catalog := LoadCatalog(dir)
	if len(catalog.Warnings) != 1 {
		t.Fatalf("warnings = %v, want one naming the missing patterns", catalog.Warnings)
	}
	for _, want := range []string{"rust", "test_file_patterns", "build_error_patterns"} {
		if !strings.Contains(catalog.Warnings[0], want) {
			t.Errorf("warning %q does not name %q", catalog.Warnings[0], want)
		}
	}
	if _, ok := languageNamedOK(catalog.Languages(), "rust"); ok {
		t.Error("an incomplete language became a gate language")
	}
	if got := len(catalog.Languages()); got != 3 {
		t.Errorf("languages = %d, want the built-in three", got)
	}
}

// One entry, one finding: the entry's name appears once, not once per layer that
// wanted to add it.
func TestACatalogWarningNamesTheEntryOnce(t *testing.T) {
	dir := catalogDir(t)
	writeCatalog(t, dir, `languages:
  - name: rust
    source_extensions: ["rs"]
    test_file_patterns: ["_test\\.rs$"]
    test_command: cargo test
`)
	catalog := LoadCatalog(dir)
	if len(catalog.Warnings) != 1 {
		t.Fatalf("warnings = %v, want one", catalog.Warnings)
	}
	if got := strings.Count(catalog.Warnings[0], `"rust"`); got != 1 {
		t.Errorf("the warning names the entry %d times: %q", got, catalog.Warnings[0])
	}
}

// An entry that is applied is named in the report: two runs over the same commit
// must not differ without the verdict saying why.
func TestAnAppliedCatalogEntryIsNamed(t *testing.T) {
	dir := catalogDir(t)
	writeCatalog(t, dir, `languages:
  - name: rust
    source_extensions: [".rs"]
    test_file_patterns: ["_test\\.rs$"]
    test_command: cargo test
    build_error_patterns: ["(?m)^error"]
  - name: go
    test_command: go test -count=1 ./...
`)
	catalog := LoadCatalog(dir)
	joined := strings.Join(catalog.Applied, "\n")
	for _, want := range []string{`adds the language "rust"`, `overrides the language "go"`} {
		if !strings.Contains(joined, want) {
			t.Errorf("applied = %q, want it to say %q", joined, want)
		}
	}
	// An entry that changes nothing is not reported: the finding has to mean
	// something.
	plain := LoadCatalog(catalogDir(t))
	if len(plain.Applied) != 0 {
		t.Errorf("applied = %v for a catalog without a file", plain.Applied)
	}
}

func languageNamedOK(languages []engine.Language, name string) (engine.Language, bool) {
	for _, language := range languages {
		if language.Name == name {
			return language, true
		}
	}
	return engine.Language{}, false
}

func catalogDir(t *testing.T) string {
	t.Helper()
	return t.TempDir()
}

func writeCatalog(t *testing.T, dataDir, body string) {
	t.Helper()
	path := CatalogPath(dataDir)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write catalog: %v", err)
	}
}

package claimtypes

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"syscall"

	"gopkg.in/yaml.v3"

	"github.com/carsteneu/yesmem/internal/verify/engine"
)

// CatalogFileName is the operator's language catalog, beside the daemon's own
// state. It is not part of a repository: a repository's word is .yesmem/verify.yaml,
// which is read on top of this one.
const CatalogFileName = "verify-languages.yaml"

//go:embed languages.yaml
var builtinCatalogYAML []byte

// DetectRule says what makes init propose a language. It is the declarative half
// of auto-detection: a language the catalog grows does not need a detector in
// Go code, because the manifest names and the preconditions are data.
type DetectRule struct {
	// Files is the manifest of the language: the entry is a candidate when any
	// one of them exists.
	Files []string `yaml:"files"`
	// RequireFiles have to exist before the proposed command can run at all:
	// PHP's vendor tree is the case, and init names what is missing instead of
	// proposing a command that can only fail.
	RequireFiles []string `yaml:"require_files"`
	// RequireJSON is a value inside a manifest file that has to be there and to
	// be a real one: a package.json without scripts.test names no suite.
	RequireJSON *JSONProbe `yaml:"require_json_key"`
}

// JSONProbe is one key inside one JSON manifest.
type JSONProbe struct {
	File string `yaml:"file"`
	Key  string `yaml:"key"`
	// Placeholders are values that exist but name no suite, such as npm's
	// generated "no test specified". They are reported, never proposed.
	Placeholders []string `yaml:"placeholders"`
}

// CatalogEntry is one catalogued language: the language data a claim works
// with, the rule init detects it by, and whether it is only ever a proposal.
type CatalogEntry struct {
	Language engine.Language
	Detect   *DetectRule
	// ProposeOnly marks an entry init may offer but no claim applies on its own.
	// node is the case: a project that never asked for a JS suite must not be
	// handed one because it changed a .ts file.
	ProposeOnly bool
}

// Catalog is the language data one run starts from: the built-in entries with
// the operator's catalog applied on top, and what the operator's file had wrong.
//
// A warning is not an error. The operator's file is their own state, and one
// mistyped entry must not take the gate down for every repository on the
// machine; the entry is skipped, named, and the rest applies. A project's
// .yesmem/verify.yaml is the other case: it is repository-controlled, so a
// broken one blocks the run (see ResolveProfile).
type Catalog struct {
	Entries  []CatalogEntry
	Warnings []string
	// Applied names the operator entries that changed the language data, so a
	// verdict that depends on them can say so.
	Applied []string
}

// CatalogPath is the operator's catalog inside the given data directory. An
// empty directory names no catalog, and a caller that passes none gets the
// built-in entries alone.
func CatalogPath(dataDir string) string {
	if dataDir == "" {
		return ""
	}
	return filepath.Join(dataDir, CatalogFileName)
}

// BuiltinCatalog is the catalog every run starts from, compiled into the binary.
//
// An entry error in it is a build defect, not a runtime case: the file is not
// read from the world, so the panic below is unreachable by construction and a
// test parses the same bytes strictly.
func BuiltinCatalog() []CatalogEntry {
	builtinOnce.Do(func() { builtinEntries = mustBuiltinCatalog() })
	entries := make([]CatalogEntry, len(builtinEntries))
	copy(entries, builtinEntries)
	return entries
}

var (
	builtinOnce    sync.Once
	builtinEntries []CatalogEntry
)

func mustBuiltinCatalog() []CatalogEntry {
	entries, warnings, err := collectCatalogEntries(builtinCatalogYAML)
	if err != nil {
		panic("claimtypes: the embedded language catalog cannot be read: " + err.Error())
	}
	if len(warnings) > 0 {
		panic("claimtypes: the embedded language catalog has an invalid entry: " + warnings[0])
	}
	return catalogEntriesFrom(entries)
}

// catalogEntriesFrom lifts the file's entries into catalog entries: the language
// data with the field replacement rules, plus the rule and the mark that make an
// entry detectable.
func catalogEntriesFrom(file []profileLanguage) []CatalogEntry {
	entries := make([]CatalogEntry, 0, len(file))
	for _, entry := range file {
		catalogEntry := CatalogEntry{Language: engine.Language{Name: entry.Name}}
		applyProfileLanguage(&catalogEntry.Language, entry)
		if entry.Detect != nil {
			detect := *entry.Detect
			catalogEntry.Detect = &detect
		}
		if entry.ProposeOnly != nil {
			catalogEntry.ProposeOnly = *entry.ProposeOnly
		}
		entries = append(entries, catalogEntry)
	}
	return entries
}

// MaxCatalogWarnings bounds what one operator file may cost. Every warning is a
// verdict, and a verdict travels to logs and messages: a file of a million bytes
// of broken entries would otherwise become tens of thousands of findings on the
// verifier's single slot.
const MaxCatalogWarnings = 32

// LoadCatalog reads the built-in entries and the operator's catalog, in that
// order, and returns the merged list. A missing operator file is not a warning:
// it is the ordinary case.
func LoadCatalog(dataDir string) Catalog {
	catalog := Catalog{Entries: BuiltinCatalog()}
	path := CatalogPath(dataDir)
	if path == "" {
		return catalog
	}
	data, found, err := readCatalogFile(path)
	if err != nil {
		catalog.Warnings = append(catalog.Warnings, CatalogFileName+": "+err.Error())
		return catalog
	}
	if !found {
		return catalog
	}
	user, warnings, err := collectCatalogEntries(data)
	catalog.Warnings = append(catalog.Warnings, capCatalogWarnings(warnings)...)
	if err != nil {
		// The container is unusable, so nothing in the file can be applied. The
		// other entries of the catalog are the built-in ones, and those stay.
		catalog.Warnings = append(catalog.Warnings, CatalogFileName+": "+err.Error())
		return catalog
	}
	builtin := catalog.Entries
	var mergeWarnings []string
	catalog.Entries, mergeWarnings = mergeCatalog(builtin, user)
	catalog.Warnings = append(catalog.Warnings, capCatalogWarnings(mergeWarnings)...)
	catalog.Applied = describeApplied(builtin, catalog.Entries)
	return catalog
}

// capCatalogWarnings keeps one file's findings bounded, the way MaxClaims bounds
// the report's. The rest are counted, not listed: a summary that says how many
// were dropped is still an instruction to fix the file.
func capCatalogWarnings(warnings []string) []string {
	capped := make([]string, 0, MaxCatalogWarnings+1)
	for index, warning := range warnings {
		if index == MaxCatalogWarnings {
			capped = append(capped, fmt.Sprintf("%s: and %d more entries were not read "+
				"(the catalog reports at most %d findings)", CatalogFileName,
				len(warnings)-MaxCatalogWarnings, MaxCatalogWarnings))
			break
		}
		capped = append(capped, CatalogFileName+": "+warning)
	}
	return capped
}

// Languages is the gate's view of the catalog: every entry a claim may apply,
// without the proposals that nobody asked for.
func (c Catalog) Languages() []engine.Language {
	languages := make([]engine.Language, 0, len(c.Entries))
	for _, entry := range c.Entries {
		if entry.ProposeOnly {
			continue
		}
		languages = append(languages, entry.Language)
	}
	return languages
}

// Detectable is init's view: the entries that name a manifest, in catalog order.
// The order is the detection order, and the first candidate is the one init
// proves.
func (c Catalog) Detectable() []CatalogEntry {
	entries := make([]CatalogEntry, 0, len(c.Entries))
	for _, entry := range c.Entries {
		if entry.Detect == nil {
			continue
		}
		entries = append(entries, entry)
	}
	return entries
}

// mergeCatalog applies the operator's entries to the built-in ones with the same
// rules the project file uses: a field it names replaces, a field it does not
// name keeps the built-in value, and an entry the built-ins do not know is
// appended. A name replaces its entry: two entries for one language are one
// entry, and the later one's fields stand.
//
// A name the built-ins do not know has to arrive complete. A gate language
// without test-file patterns mutates test files, and one without build-error
// patterns counts a build failure as a killed mutant — the two errors a quality
// claim must never make. An entry that cannot supply them is skipped by name; a
// field emptied on a known entry is already refused by validateProfileLanguage.
func mergeCatalog(base []CatalogEntry, file []profileLanguage) ([]CatalogEntry, []string) {
	merged := make([]CatalogEntry, len(base))
	copy(merged, base)
	var warnings []string

	for _, entry := range file {
		index := -1
		for candidate := range merged {
			if merged[candidate].Language.Name == entry.Name {
				index = candidate
				break
			}
		}
		if index < 0 {
			if missing := missingLanguageData(entry); missing != "" {
				warnings = append(warnings, fmt.Sprintf(
					"language %q: a new language needs %s, else a quality claim would mutate test files "+
						"or count a build failure as a killed mutant; the entry is skipped",
					entry.Name, missing))
				continue
			}
			merged = append(merged, CatalogEntry{})
			index = len(merged) - 1
		}
		target := &merged[index]
		target.Language.Name = entry.Name
		applyProfileLanguage(&target.Language, entry)
		if entry.Detect != nil {
			detect := *entry.Detect
			target.Detect = &detect
		}
		if entry.ProposeOnly != nil {
			target.ProposeOnly = *entry.ProposeOnly
		}
	}
	return merged, warnings
}

// missingLanguageData names the fields a new entry has to carry, or "" when it
// carries them.
func missingLanguageData(entry profileLanguage) string {
	var missing []string
	if entry.TestFilePatterns == nil || len(*entry.TestFilePatterns) == 0 {
		missing = append(missing, "test_file_patterns")
	}
	if entry.BuildErrorPattern == nil || len(*entry.BuildErrorPattern) == 0 {
		missing = append(missing, "build_error_patterns")
	}
	return strings.Join(missing, " and ")
}

// describeApplied names the operator's entries that changed the merged language
// data. A verdict that differs from the built-in run has to say what made it
// differ: the catalog is host state, and a report that silently depends on it
// cannot be read by anyone else.
func describeApplied(builtin, merged []CatalogEntry) []string {
	var applied []string
	for _, entry := range merged {
		base, known := catalogEntryNamed(builtin, entry.Language.Name)
		switch {
		case !known:
			applied = append(applied, fmt.Sprintf(
				"the language catalog adds the language %q", entry.Language.Name))
		case !sameCatalogEntry(base, entry):
			applied = append(applied, fmt.Sprintf(
				"the language catalog overrides the language %q", entry.Language.Name))
		}
	}
	return applied
}

// sameCatalogEntry compares the half of an entry the gate uses. The detection
// rule is init's business and changes no verdict.
func sameCatalogEntry(a, b CatalogEntry) bool {
	if a.ProposeOnly != b.ProposeOnly {
		return false
	}
	return reflect.DeepEqual(a.Language, b.Language)
}

func catalogEntryNamed(entries []CatalogEntry, name string) (CatalogEntry, bool) {
	for _, entry := range entries {
		if entry.Language.Name == name {
			return entry, true
		}
	}
	return CatalogEntry{}, false
}

// collectCatalogEntries parses the entries one by one, so that one entry's
// mistake costs that entry and not the file. The container is the exception: a
// file whose top level or whose 'languages' is unreadable declares nothing, and
// err says so.
func collectCatalogEntries(data []byte) (entries []profileLanguage, warnings []string, err error) {
	if err := rejectUnknownTopLevelKeys(data); err != nil {
		return nil, nil, err
	}
	nodes, err := languagesNodes(data)
	if err != nil {
		return nil, nil, err
	}
	for index, node := range nodes {
		entry, decodeErr := decodeCatalogLanguage(node)
		if decodeErr != nil {
			warnings = append(warnings, describeEntryFailure(node, index, decodeErr))
			continue
		}
		entries = append(entries, entry)
	}
	return entries, warnings, nil
}

// describeEntryFailure names the entry an error belongs to. Some messages already
// carry the entry's name (the field validation does), and prefixing it again would
// print the same name twice in the only feedback the operator gets.
func describeEntryFailure(node *yaml.Node, index int, err error) string {
	message := err.Error()
	name := catalogEntryName(node)
	switch {
	case name == "":
		return fmt.Sprintf("language %d: %s", index+1, message)
	case strings.Contains(message, `"`+name+`"`):
		return message
	default:
		return fmt.Sprintf("language %q: %s", name, message)
	}
}

// rejectUnknownTopLevelKeys keeps the catalog to what it declares: a key from the
// project profile (diff_base, say) would be configuration the catalog never
// applies, and ignoring it would leave the operator with a rule that does nothing.
func rejectUnknownTopLevelKeys(data []byte) error {
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		return err
	}
	if document.Kind == 0 || len(document.Content) == 0 {
		return nil // languagesNodes reports the empty document
	}
	root := document.Content[0]
	if root.Kind != yaml.MappingNode {
		return nil // languagesNodes reports the shape
	}
	for index := 0; index+1 < len(root.Content); index += 2 {
		if key := root.Content[index].Value; key != "languages" {
			return fmt.Errorf("unknown key %q; the catalog declares 'languages'", key)
		}
	}
	return nil
}

// decodeCatalogLanguage reads one entry strictly: an unknown key is a typo, and
// ignoring it would leave the operator with a rule that never applies. The item
// is decoded on its own so the error names the entry, not the document.
func decodeCatalogLanguage(node *yaml.Node) (profileLanguage, error) {
	data, err := yaml.Marshal(node)
	if err != nil {
		return profileLanguage{}, err
	}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	var entry profileLanguage
	if err := decoder.Decode(&entry); err != nil {
		return profileLanguage{}, errors.New(describeProfileDecodeError(err))
	}
	if strings.TrimSpace(entry.Name) == "" {
		return profileLanguage{}, errors.New("no 'name'")
	}
	if err := validateProfileLanguage(entry); err != nil {
		return profileLanguage{}, err
	}
	if err := validateDetect(entry.Detect); err != nil {
		return profileLanguage{}, err
	}
	return entry, nil
}

var (
	unknownFieldPattern  = regexp.MustCompile(`field (\S+) not found in type \S+`)
	unknownAnchorPattern = regexp.MustCompile(`unknown anchor '([^']+)' referenced`)
)

// describeProfileDecodeError names what the reader wrote. The YAML decoder
// reports the Go type it was decoding into, which is a message about this
// package, not about the file.
func describeProfileDecodeError(err error) string {
	message := unknownFieldPattern.ReplaceAllString(err.Error(), "unknown field $1")
	if unknownAnchorPattern.MatchString(message) {
		// The catalog decodes one entry at a time, so an anchor defined in a
		// neighbour is not visible; the project profile decodes the whole
		// document and does resolve it.
		message += " (an entry is read on its own: an anchor has to be defined inside the same entry)"
	}
	return message
}

// catalogEntryName is the entry's own name, for an error message about an entry
// that may not decode far enough to have one.
func catalogEntryName(node *yaml.Node) string {
	if node == nil || node.Kind != yaml.MappingNode {
		return ""
	}
	for index := 0; index+1 < len(node.Content); index += 2 {
		if node.Content[index].Value != "name" {
			continue
		}
		return strings.TrimSpace(node.Content[index+1].Value)
	}
	return ""
}

// validateDetect rejects a detection rule that could not be applied. A rule that
// matches nothing would leave the language silently undetectable, which is the
// failure this validation exists to prevent.
func validateDetect(detect *DetectRule) error {
	if detect == nil {
		return nil
	}
	if len(detect.Files) == 0 {
		return errors.New("detect declares no 'files'; a rule that names no manifest detects nothing")
	}
	for _, name := range append(append([]string{}, detect.Files...), detect.RequireFiles...) {
		if !manifestPathShape(name) {
			return fmt.Errorf("detect names %q, which is not a path inside the project", name)
		}
	}
	if probe := detect.RequireJSON; probe != nil {
		if !manifestPathShape(probe.File) || strings.TrimSpace(probe.Key) == "" {
			return errors.New("detect.require_json_key needs a 'file' and a 'key'")
		}
	}
	return nil
}

// manifestPathShape reports whether a string is a relative path inside the
// project: detection reads the repository, never a place outside it.
func manifestPathShape(name string) bool {
	if name == "" || filepath.IsAbs(name) {
		return false
	}
	cleaned := filepath.Clean(name)
	return cleaned != ".." && !strings.HasPrefix(cleaned, ".."+string(os.PathSeparator))
}

// readCatalogFile reads the operator's catalog. It is a regular file, bounded,
// and never followed through a symlink: the same rules the project profile has,
// because it is host state read by the verifier.
func readCatalogFile(path string) (data []byte, found bool, err error) {
	file, openErr := openRegularFile(path, "catalog")
	if errors.Is(openErr, os.ErrNotExist) {
		return nil, false, nil
	}
	if openErr != nil {
		return nil, false, openErr
	}
	defer func() { _ = file.Close() }()

	catalogData, readErr := readBounded(file, MaxProfileBytes)
	if readErr != nil {
		return nil, false, readErr
	}
	return catalogData, true, nil
}

// openRegularFile opens an existing regular file for reading and refuses anything
// else. It is the profile's and the catalog's one way in.
//
// O_NOFOLLOW alone is not enough. It guards the last path component only, and
// open(2) blocks on a FIFO, so a Stat on the descriptor would never run. The Lstat
// answers that before the open, O_NONBLOCK answers it for the window in which the
// entry is swapped after the Lstat (a FIFO then fails or returns at once instead of
// blocking the verifier's single slot), and the Stat repeats the type check on the
// descriptor. The open still carries O_NOFOLLOW, because the entry can be swapped
// to a symlink between the two. Same pattern as capfile's openRegularNoFollow.
//
// The errors name no path: a verdict carries this text into logs and messages, and
// the operator's home layout is not the report's business.
func openRegularFile(path, noun string) (*os.File, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, readFailure(err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("is a symbolic link; a %s must be a regular file", noun)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("is %s; a %s must be a regular file", describeFileMode(info.Mode()), noun)
	}
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return nil, fmt.Errorf("is a symbolic link; a %s must be a regular file", noun)
		}
		return nil, readFailure(err)
	}
	stat, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, readFailure(err)
	}
	if !stat.Mode().IsRegular() {
		_ = file.Close()
		return nil, fmt.Errorf("is %s; a %s must be a regular file", describeFileMode(stat.Mode()), noun)
	}
	return file, nil
}

// readFailure renders a failed read as the reason alone. The *os.PathError the
// runtime returns carries the path, and the path is exactly what must not travel
// into a verdict.
func readFailure(err error) error {
	var pathErr *os.PathError
	if errors.As(err, &pathErr) {
		return fmt.Errorf("cannot be read: %w", pathErr.Err)
	}
	return fmt.Errorf("cannot be read: %w", err)
}

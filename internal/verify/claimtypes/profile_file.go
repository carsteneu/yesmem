package claimtypes

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/carsteneu/yesmem/internal/verify/engine"
)

// ProfilePath is where a project states its own verify profile, relative to the
// repository root.
//
// The file is the project's word about its own stack. It is read at the
// consumer, next to the built-in entries it overrides, and it may only narrow or
// correct them: a field it names replaces the built-in one, and a field neither
// side fills stays empty, which the claim that needs it reports as an
// environment gap.
const ProfilePath = ".yesmem/verify.yaml"

// MaxProfileBytes bounds the profile file. It is read on the verifier's single
// slot before any claim runs, so an unbounded read would be an unbounded
// allocation out of repository content; the report has the same ceiling.
const MaxProfileBytes = 1 << 20

// profileFile is the file's document shape. The pointer fields are what makes
// "absent" and "empty" two different statements: absent keeps the built-in
// value, an explicit empty value removes it.
type profileFile struct {
	Languages []profileLanguage `yaml:"languages"`
	// DiffBase names the revision a scope claim is judged from. A repository
	// whose integration line is neither main nor master cannot state that in a
	// ref name, and the merge-base heuristic then diffs a branch against a line
	// it never left. The declaration is read from the commit, so it is the
	// project's word and not the report's.
	DiffBase string `yaml:"diff_base"`
	// Budget is how long one verification run of this project needs. A suite that
	// compiles from cold does not fit the built-in default, and only the project
	// knows how long its own suite takes. The verifier caps it: a repository may
	// ask for more time, never for unbounded time.
	Budget string `yaml:"budget"`
}

type profileLanguage struct {
	Name              string             `yaml:"name"`
	SourceExtensions  *[]string          `yaml:"source_extensions"`
	TestFilePatterns  *[]string          `yaml:"test_file_patterns"`
	TestCommand       *string            `yaml:"test_command"`
	CoverageCommand   *string            `yaml:"coverage_command"`
	CoverageFormat    *string            `yaml:"coverage_format"`
	CoverageArtifact  *string            `yaml:"coverage_artifact"`
	BuildErrorPattern *[]string          `yaml:"build_error_patterns"`
	SandboxReadOnly   *[]string          `yaml:"sandbox_readonly"`
	SandboxEnv        *map[string]string `yaml:"sandbox_env"`
	Requires          *[]string          `yaml:"requires"`
	SandboxCache      *string            `yaml:"sandbox_cache"`
	// Detect and ProposeOnly are catalog fields. They are read here because the
	// catalog carries the same entries as the project profile, and a project
	// profile that names one is refused in parseProfile: detection belongs to
	// the operator's catalog, not to the repository under judgement. omitempty
	// keeps the writer from emitting them into a generated profile, where they
	// would read as a statement the project never made.
	Detect      *DetectRule `yaml:"detect,omitempty"`
	ProposeOnly *bool       `yaml:"propose_only,omitempty"`
}

// ProfileCommands are the commands the project's own file states, split by the
// claim family that may run them. A file that names no command leaves the list
// empty, which widens nothing.
type ProfileCommands struct {
	Tests    []string
	Coverage []string
	// DiffBase is the revision the profile names for a scope claim, or "" when
	// the file does not declare one.
	DiffBase string
	// Budget is the run budget the profile names, or 0 when it declares none.
	Budget time.Duration
}

// CommittedProfile reads the commands from the profile the commits carry.
//
// The bytes come from the commit, never from the file beside it. A command right
// has to be bound to the content that is judged: a worktree file can be edited, or
// hidden from git (assume-unchanged, skip-worktree, a clean filter), between the
// moment it is read and the moment the command runs.
func CommittedProfile(repo string) (ProfileCommands, bool) {
	if repo == "" {
		return ProfileCommands{}, false
	}
	ctx := &engine.Ctx{Repo: repo}
	result := ctx.Git("cat-file", "blob", "HEAD:"+ProfilePath)
	// Stdout carries the last TailBytes of the stream, not the whole of it: a
	// blob at that size was truncated on the way in, and a fragment must never be
	// read as the document.
	if result.Code != 0 || len(result.Stdout) >= engine.TailBytes || len(result.Stdout) > MaxProfileBytes {
		return ProfileCommands{}, false
	}
	entries, err := parseProfile([]byte(result.Stdout))
	if err != nil {
		return ProfileCommands{}, false
	}
	return commandsOf(entries), true
}

// ResolvedProfile is the language data of one run together with the commands the
// project's own file names.
type ResolvedProfile struct {
	Languages []engine.Language
	Commands  ProfileCommands
}

// ResolveProfile reads the project's file once and returns both halves of what it
// says: the languages a quality claim works with, and the commands a test or
// coverage claim may run.
//
// An error means the file exists and cannot be used. It is returned, never
// swallowed: falling back to the built-in entry would run a suite the project
// explicitly said is not its own, and the verdict would be attributed to a
// profile nobody chose.
//
// Only the file's entries become commands. The built-in languages are the
// fallback the file overrides, and treating their commands as the project's word
// would widen a caller's narrower allowlist in a repository that has no profile.
func ResolveProfile(repo string, builtin []engine.Language) (ResolvedProfile, error) {
	file, found, err := loadProfileFile(repo)
	if err != nil {
		return ResolvedProfile{}, err
	}
	if !found {
		return ResolvedProfile{Languages: builtin}, nil
	}
	languages, err := mergeLanguages(builtin, file.Languages)
	if err != nil {
		return ResolvedProfile{}, err
	}
	return ResolvedProfile{Languages: languages, Commands: commandsOf(file)}, nil
}

// commandsOf collects the commands the file names, one list per claim family. An
// entry the file names as empty is no command: it removes the built-in value and
// names nothing that may run.
func commandsOf(document profileDocument) ProfileCommands {
	commands := ProfileCommands{DiffBase: document.DiffBase, Budget: document.Budget}
	for _, entry := range document.Languages {
		if entry.TestCommand != nil && strings.TrimSpace(*entry.TestCommand) != "" {
			commands.Tests = append(commands.Tests, *entry.TestCommand)
		}
		if entry.CoverageCommand != nil && strings.TrimSpace(*entry.CoverageCommand) != "" {
			commands.Coverage = append(commands.Coverage, *entry.CoverageCommand)
		}
	}
	return commands
}

// ResolveLanguages is the language-only projection of ResolveProfile, for a
// caller that needs no commands. A verification run reads ResolveProfile, because
// the commands and the languages come from the same file and must come from the
// same read.
func ResolveLanguages(repo string, builtin []engine.Language) ([]engine.Language, error) {
	resolved, err := ResolveProfile(repo, builtin)
	if err != nil {
		return nil, err
	}
	return resolved.Languages, nil
}

// WriteProfileFile writes the profile an init proved. It refuses to replace an
// existing file: the profile is the project's decision, not a generated
// artifact, and a second init must not overwrite an edited one.
func WriteProfileFile(repo string, languages []engine.Language) (string, error) {
	path := filepath.Join(repo, ProfilePath)
	switch _, err := os.Stat(path); {
	case err == nil:
		return "", fmt.Errorf("%s already exists; edit it or remove it before running init again", ProfilePath)
	case !errors.Is(err, os.ErrNotExist):
		return "", fmt.Errorf("%s cannot be checked: %v", ProfilePath, err)
	}

	document := profileFile{}
	for _, language := range languages {
		document.Languages = append(document.Languages, profileLanguageOf(language))
	}
	data, err := yaml.Marshal(document)
	if err != nil {
		return "", fmt.Errorf("%s cannot be written: %v", ProfilePath, err)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("%s cannot be created: %v", ProfilePath, err)
	}
	// A committed .yesmem may be a symlink into any directory the operator can
	// write. Following it would create a file named verify.yaml outside the
	// repository, so the parent has to resolve inside it.
	if err := refuseSymlinkedParent(repo, dir); err != nil {
		return "", err
	}
	// O_EXCL refuses to follow a symlink at the final component and refuses to
	// replace a file that appeared after the Stat above; the parent directory is
	// checked by refuseSymlinkedParent.
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return "", fmt.Errorf("%s cannot be written: %v", ProfilePath, err)
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		// A half-written profile would steer later runs and could never be
		// repaired by another init: leave no file rather than a partial one.
		_ = os.Remove(path)
		return "", fmt.Errorf("%s cannot be written: %v", ProfilePath, err)
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(path)
		return "", fmt.Errorf("%s cannot be written: %v", ProfilePath, err)
	}
	return path, nil
}

// refuseSymlinkedParent rejects a profile directory that resolves outside the
// repository.
func refuseSymlinkedParent(repo, dir string) error {
	resolvedRepo, err := filepath.EvalSymlinks(repo)
	if err != nil {
		return fmt.Errorf("%s cannot be resolved: %v", repo, err)
	}
	resolvedDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return fmt.Errorf("%s cannot be resolved: %v", ProfilePath, err)
	}
	if resolvedDir == resolvedRepo || strings.HasPrefix(resolvedDir, resolvedRepo+string(os.PathSeparator)) {
		return nil
	}
	return fmt.Errorf("%s resolves to %q, which is outside the repository; refusing to write there",
		ProfilePath, resolvedDir)
}

// describeFileMode names what the path is instead of a regular file, so the
// error says why it was refused.
func describeFileMode(mode os.FileMode) string {
	switch {
	case mode&os.ModeSymlink != 0:
		return "a symbolic link"
	case mode.IsDir():
		return "a directory"
	case mode&os.ModeNamedPipe != 0:
		return "a named pipe"
	default:
		return "not a regular file"
	}
}

// profileLanguageOf is the document form of one entry. An empty field is left
// out rather than written as an empty value: the writer emits what the profile
// says, and a reader that later sees the file must not read a generated empty
// value as a statement.
func profileLanguageOf(language engine.Language) profileLanguage {
	entry := profileLanguage{Name: language.Name}
	if len(language.Extensions) > 0 {
		entry.SourceExtensions = &language.Extensions
	}
	if len(language.TestFilePatterns) > 0 {
		entry.TestFilePatterns = &language.TestFilePatterns
	}
	if language.TestCommand != "" {
		entry.TestCommand = &language.TestCommand
	}
	if language.CoverageCommand != "" {
		entry.CoverageCommand = &language.CoverageCommand
	}
	if language.CoverageFormat != "" {
		entry.CoverageFormat = &language.CoverageFormat
	}
	if language.CoverageArtifact != "" {
		entry.CoverageArtifact = &language.CoverageArtifact
	}
	if len(language.BuildErrorPatterns) > 0 {
		entry.BuildErrorPattern = &language.BuildErrorPatterns
	}
	if len(language.SandboxReadOnly) > 0 {
		entry.SandboxReadOnly = &language.SandboxReadOnly
	}
	if len(language.SandboxEnv) > 0 {
		entry.SandboxEnv = &language.SandboxEnv
	}
	if len(language.Requires) > 0 {
		entry.Requires = &language.Requires
	}
	if language.SandboxCache != "" {
		entry.SandboxCache = &language.SandboxCache
	}
	return entry
}

// readBounded reads at most limit bytes and refuses a larger file. The profile
// and the catalog are both read on the verifier's single slot, so their size is
// bounded like the report's: host or repository content must not be able to make
// the daemon allocate without limit.
func readBounded(reader io.Reader, limit int) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(reader, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > limit {
		return nil, fmt.Errorf("is larger than %d bytes; the file is configuration, not data", limit)
	}
	return data, nil
}

// loadProfileFile reads the project's file. found is false when there is none,
// which is the ordinary case and not an error.
func loadProfileFile(repo string) (document profileDocument, found bool, err error) {
	if repo == "" {
		return profileDocument{}, false, nil
	}
	path := filepath.Join(repo, ProfilePath)
	// A profile is a regular file, opened once: following a symlink would read a
	// host path (or block on a FIFO) from repository content, and a dangling link
	// would silently read as "no profile" and fall back to the built-ins.
	file, openErr := openRegularFile(path, "profile")
	if errors.Is(openErr, os.ErrNotExist) {
		return profileDocument{}, false, nil
	}
	if openErr != nil {
		return profileDocument{}, false, fmt.Errorf("%s %v", ProfilePath, openErr)
	}
	defer func() { _ = file.Close() }()

	data, readErr := readBounded(file, MaxProfileBytes)
	if readErr != nil {
		return profileDocument{}, false, fmt.Errorf("%s %v", ProfilePath, readErr)
	}
	document, parseErr := parseProfile(data)
	if parseErr != nil {
		return profileDocument{}, false, fmt.Errorf("%s: %v", ProfilePath, parseErr)
	}
	return document, true, nil
}

// profileDocument is what the file says: the language entries and the
// repository-level settings beside them.
type profileDocument struct {
	Languages []profileLanguage
	DiffBase  string
	Budget    time.Duration
}

// parseProfile turns the bytes into the file's document shape.
//
// The container is checked on the YAML node before the typed decode, because a
// type error from the decoder names a Go type, not the field the human wrote.
// Everything below the container is decoded strictly: an unknown key is a
// person's typo, and ignoring it would leave them with a setting that never
// applies.
func parseProfile(data []byte) (profileDocument, error) {
	if _, err := languagesNodes(data); err != nil {
		return profileDocument{}, err
	}

	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	var parsed profileFile
	if err := decoder.Decode(&parsed); err != nil {
		return profileDocument{}, err
	}
	for index, entry := range parsed.Languages {
		if strings.TrimSpace(entry.Name) == "" {
			return profileDocument{}, fmt.Errorf("language %d has no 'name'", index+1)
		}
		if entry.Detect != nil || entry.ProposeOnly != nil {
			// Detection and the proposal-only mark are the operator's catalog's
			// business. A repository that declared them would write a rule the
			// verifier reads about itself, and init never consults this file.
			return profileDocument{}, fmt.Errorf("language %q: 'detect' and 'propose_only' belong in "+
				"the language catalog (%s), not in a project profile", entry.Name, CatalogFileName)
		}
		if err := validateProfileLanguage(entry); err != nil {
			return profileDocument{}, err
		}
	}
	budget, err := parseProfileBudget(parsed.Budget)
	if err != nil {
		return profileDocument{}, err
	}
	return profileDocument{
		Languages: parsed.Languages,
		DiffBase:  strings.TrimSpace(parsed.DiffBase),
		Budget:    budget,
	}, nil
}

// parseProfileBudget reads the project's run budget. Empty means no declaration;
// anything else has to be a positive Go duration, because a value nobody can apply
// would leave the reader with a setting that never takes effect.
func parseProfileBudget(value string) (time.Duration, error) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return 0, nil
	}
	budget, err := time.ParseDuration(trimmed)
	if err != nil {
		return 0, fmt.Errorf("budget %q is not a duration (e.g. 20m, 1h)", trimmed)
	}
	if budget <= 0 {
		return 0, fmt.Errorf("budget %q must be positive", trimmed)
	}
	return budget, nil
}

// languagesNodes returns the entries of a profile-shaped document without
// decoding them: the container is checked on the YAML node before the typed
// decode, because a type error from the decoder names a Go type, not the field
// the human wrote. Both the project profile and the catalog read their entries
// here, so the container's rules have one place.
func languagesNodes(data []byte) ([]*yaml.Node, error) {
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		return nil, err
	}
	if document.Kind == 0 || len(document.Content) == 0 {
		return nil, errors.New("the file declares no 'languages'; nothing in it would apply")
	}
	root := document.Content[0]
	if root.Kind != yaml.MappingNode {
		return nil, errors.New("the file must be a mapping with a 'languages' key")
	}
	var list *yaml.Node
	for index := 0; index+1 < len(root.Content); index += 2 {
		if root.Content[index].Value == "languages" {
			list = root.Content[index+1]
		}
	}
	if list == nil {
		return nil, errors.New("the file declares no 'languages'; nothing in it would apply")
	}
	if list.Kind != yaml.SequenceNode {
		return nil, errors.New("'languages' must be a list of language entries")
	}
	if len(list.Content) == 0 {
		return nil, errors.New("'languages' is an empty list; the file would change nothing")
	}
	return list.Content, nil
}

// validateProfileLanguage rejects the settings that would be silently dead:
// an extension without its dot matches no file, and a pattern the claim compiles
// with regexp.MustCompile would turn a typo into a panic during a run.
func validateProfileLanguage(entry profileLanguage) error {
	if entry.SourceExtensions != nil {
		if len(*entry.SourceExtensions) == 0 {
			return fmt.Errorf("language %q: source_extensions is empty; "+
				"a language with no extension covers no file", entry.Name)
		}
		for _, extension := range *entry.SourceExtensions {
			if !strings.HasPrefix(extension, ".") {
				return fmt.Errorf("language %q: source_extension %q must start with a dot",
					entry.Name, extension)
			}
		}
	}
	if entry.TestFilePatterns != nil && len(*entry.TestFilePatterns) == 0 {
		// Without this list every file is a production line, test files
		// included, and a mutant inside a test would count as a kill.
		return fmt.Errorf("language %q: test_file_patterns is empty; "+
			"a quality claim would then mutate test files", entry.Name)
	}
	for _, field := range []struct {
		name     string
		patterns *[]string
	}{
		{"test_file_patterns", entry.TestFilePatterns},
		{"build_error_patterns", entry.BuildErrorPattern},
	} {
		if field.patterns == nil {
			continue
		}
		for _, pattern := range *field.patterns {
			if _, err := regexp.Compile(pattern); err != nil {
				return fmt.Errorf("language %q: %s: %v", entry.Name, field.name, err)
			}
		}
	}
	if entry.Requires != nil {
		for _, tool := range *entry.Requires {
			if !programNameShape(tool) {
				// A path here is a mount claim in disguise, and the mount is
				// sandbox_readonly's business: a requirement is a program the
				// verifier looks up, never a place it binds.
				return fmt.Errorf("language %q: requires %q must be a program name, not a path",
					entry.Name, tool)
			}
		}
	}
	return nil
}

// programNameShape reports whether a string names a program the verifier can
// look up: one bare name, no directory part and no traversal.
func programNameShape(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}
	if strings.ContainsRune(name, os.PathSeparator) {
		return false
	}
	return filepath.Base(name) == name
}

// mergeLanguages applies the file to the built-in entries.
//
// A field the file names replaces the built-in one, a field it does not name
// keeps it, and a language the built-ins do not know is appended. The built-in
// set is never reduced: a mixed repository keeps its other languages.
func mergeLanguages(builtin []engine.Language, file []profileLanguage) ([]engine.Language, error) {
	merged := make([]engine.Language, len(builtin))
	copy(merged, builtin)

	for _, entry := range file {
		index := -1
		for candidate := range merged {
			if merged[candidate].Name == entry.Name {
				index = candidate
				break
			}
		}
		if index < 0 {
			merged = append(merged, engine.Language{})
			index = len(merged) - 1
		}
		language := &merged[index]
		language.Name = entry.Name
		applyProfileLanguage(language, entry)
	}
	return merged, nil
}

// applyProfileLanguage is the one place the replacement rules live: a field the
// entry names replaces, a field it does not name keeps its value. The project
// file and the catalog both come through here, so a rule cannot drift between
// them.
func applyProfileLanguage(language *engine.Language, entry profileLanguage) {
	if entry.SourceExtensions != nil {
		language.Extensions = *entry.SourceExtensions
	}
	if entry.TestFilePatterns != nil {
		language.TestFilePatterns = *entry.TestFilePatterns
	}
	if entry.TestCommand != nil {
		language.TestCommand = *entry.TestCommand
	}
	if entry.CoverageCommand != nil {
		language.CoverageCommand = *entry.CoverageCommand
	}
	if entry.CoverageFormat != nil {
		language.CoverageFormat = *entry.CoverageFormat
	}
	if entry.CoverageArtifact != nil {
		language.CoverageArtifact = *entry.CoverageArtifact
	}
	if entry.BuildErrorPattern != nil {
		language.BuildErrorPatterns = *entry.BuildErrorPattern
	}
	if entry.SandboxReadOnly != nil {
		language.SandboxReadOnly = *entry.SandboxReadOnly
	}
	if entry.SandboxEnv != nil {
		language.SandboxEnv = *entry.SandboxEnv
	}
	if entry.Requires != nil {
		language.Requires = *entry.Requires
	}
	if entry.SandboxCache != nil {
		language.SandboxCache = *entry.SandboxCache
	}
}

package verify

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/carsteneu/yesmem/internal/verify/claimtypes"
	"github.com/carsteneu/yesmem/internal/verify/engine"
)

// InitDetection is one stack the manifests named, with the file that named it.
type InitDetection struct {
	Name     string
	Manifest string
	Language engine.Language
}

// InitProof is the one real run that decides whether a proposal is written.
//
// A proof that never started carries a Reason and no exit: the difference
// matters, because a sandbox that cannot start says nothing about the command.
type InitProof struct {
	Command   string
	Exit      int
	Sandboxed bool
	Output    string
	Reason    string
	// Class names what kept the proof from judging the command. ClassEnvironment
	// means the run never started or ran outside the sandbox, so its outcome is a
	// gap in what the machine could provide; no class means the command answered,
	// and a non-zero exit is a red suite.
	Class Class
}

// InitResult is what one init did, in the order a reader needs it.
type InitResult struct {
	// Detected is every stack the manifests named, in detection order. Only the
	// first is proved.
	Detected []InitDetection
	// Proven is the run that decided the outcome, nil when no stack was found.
	Proven *InitProof
	// Written is the profile's path, empty when nothing was written.
	Written string
	// Notes are what a human has to know: what was skipped, why a proof failed,
	// and how to add a profile by hand.
	Notes []string
	// Example is a minimal file to copy when nothing was detected.
	Example string
}

// InitOptions is one init run.
type InitOptions struct {
	Repo string
	// TmpDir holds the throwaway checkout of the proof run.
	TmpDir string
	// Catalog is the language catalog init detects by. Empty means the built-in
	// entries with the operator's catalog applied on top, read from DataDir.
	Catalog []claimtypes.CatalogEntry
	// DataDir locates the operator's catalog. It is ignored when Catalog is set.
	// Empty means no operator catalog: the built-in entries alone.
	DataDir string
	// Budget bounds the whole init; zero means InitBudget.
	Budget time.Duration
	// Prove is the proof run. Nil means the sandboxed one. It is a seam for the
	// tests: a unit test must not start a sandbox.
	Prove func(engine.Language) InitProof
}

const (
	// InitBudget bounds a whole init run. It is the verifier's default run budget,
	// not a second number: the proof run is the same kind of work as a
	// verification and must not be cheaper to hang in.
	InitBudget = DefaultBudget
	// initProofTimeout bounds the one proof run. It is the gate's own per-command
	// limit, plus a margin for the cold checkout: a proof that gives up earlier than
	// the gate would refuse a command the gate accepts, and then the agent is sent
	// to the orchestrator over a suite that would have passed.
	initProofTimeout = engine.DefaultTestTimeout + 2*time.Minute
	// maxManifestBytes bounds a manifest this init reads. A file larger than
	// this is not a manifest, and reading it whole would be an unbounded read
	// out of repository content.
	maxManifestBytes = 1 << 20
)

// profileExample is the shape a human can write by hand when auto-detection
// found nothing. It is the same file the writer produces, for a Go project.
const profileExample = `languages:
  - name: go
    source_extensions: [".go"]
    test_file_patterns: ["_test\\.go$"]
    test_command: go test ./...
`

// ErrProfileExists is the init's refusal: the project already has a profile, and
// init does not replace one. It is a sentinel so a caller can tell a refusal
// (nothing to do) from a failure (nothing written).
var ErrProfileExists = errors.New("the project already has a verify profile")

// InitProfile makes a project's first profile: it detects the stack from the
// manifests, proves the proposal with one real run in the sandbox, and writes the
// file only if that run passed.
//
// Nothing here is guessed into a file. A stack the manifests do not name, a
// command that does not pass, a sandbox that does not start: each one leaves the
// repository without a profile and the reader with the reason.
func InitProfile(options InitOptions) (InitResult, error) {
	result := InitResult{Example: profileExample}
	if options.Repo == "" {
		return result, errors.New("no repository to initialise")
	}
	profilePath := filepath.Join(options.Repo, claimtypes.ProfilePath)
	switch _, err := os.Stat(profilePath); {
	case err == nil:
		return result, fmt.Errorf("%w: %s already exists; edit it or remove it and run init again",
			ErrProfileExists, claimtypes.ProfilePath)
	case !errors.Is(err, os.ErrNotExist):
		return result, fmt.Errorf("%s cannot be checked: %v", claimtypes.ProfilePath, err)
	}

	base := options.Catalog
	if len(base) == 0 {
		// The operator's catalog is the operator's state, so a broken entry in it
		// is reported here and the run continues: init must not refuse to look at
		// a project because a language entry elsewhere was mistyped.
		loaded := claimtypes.LoadCatalog(options.DataDir)
		base = loaded.Detectable()
		result.Notes = append(result.Notes, loaded.Warnings...)
	}
	detections, notes := detectLanguages(options.Repo, base)
	result.Detected = detections
	result.Notes = append(result.Notes, notes...)
	if len(detections) == 0 {
		result.Notes = append(result.Notes, fmt.Sprintf(
			"nothing was detected: none of %s exists in the checkout. Write %s by hand, for example:",
			strings.Join(catalogManifests(base), ", "), claimtypes.ProfilePath))
		if path := claimtypes.CatalogPath(options.DataDir); path != "" {
			result.Notes = append(result.Notes, fmt.Sprintf(
				"a language the catalog does not know is added as an entry in %s; "+
					"a profile written by hand is proved with `yesmem verify-claims --prove` before it is committed.",
				path))
		}
		return result, nil
	}
	if len(detections) > 1 {
		result.Notes = append(result.Notes, fmt.Sprintf(
			"%d stacks were detected; the proof run judges the first (%s). "+
				"Add the others to %s by hand once their commands are proven.",
			len(detections), detections[0].Name, claimtypes.ProfilePath))
	}

	prove := options.Prove
	if prove == nil {
		prove = func(language engine.Language) InitProof {
			return proveInSandbox(options.Repo, options.TmpDir, language, options.Budget)
		}
	}
	chosen := detections[0]
	proof := prove(chosen.Language)
	result.Proven = &proof
	result.Notes = append(result.Notes, classifyProof(&proof)...)
	if proof.Class == ClassEnvironment || proof.Exit != 0 {
		result.Notes = append(result.Notes, fmt.Sprintf(
			"nothing was written; a profile whose command was never proved is a guess. "+
				"Fix the command, or write %s by hand.", claimtypes.ProfilePath))
		return result, nil
	}

	written, err := claimtypes.WriteProfileFile(options.Repo, []engine.Language{chosen.Language})
	if err != nil {
		return result, err
	}
	result.Written = written
	return result, nil
}

// detectLanguages derives the proposal from the catalog: every entry names the
// manifests that make it a candidate and the files that have to be there before
// its command can run, so detection is data like the language itself.
//
// The entry is the proposal wherever the catalog knows one: it is the entry this
// project's verifications run with, so a profile written from it changes nothing
// that was already proven.
func detectLanguages(repo string, catalog []claimtypes.CatalogEntry) (detections []InitDetection, notes []string) {
	for _, entry := range catalog {
		if entry.Detect == nil {
			continue
		}
		manifest := firstExisting(repo, entry.Detect.Files...)
		if manifest == "" {
			continue
		}
		if note := missingRequirement(repo, entry, manifest); note != "" {
			notes = append(notes, note)
			continue
		}
		detections = append(detections, InitDetection{
			Name:     entry.Language.Name,
			Manifest: manifest,
			Language: entry.Language,
		})
	}
	return detections, notes
}

// missingRequirement names what the entry declares and the checkout does not
// have. Proposing a command whose first run can only fail would write a profile
// that is red by construction.
func missingRequirement(repo string, entry claimtypes.CatalogEntry, manifest string) string {
	for _, required := range entry.Detect.RequireFiles {
		if fileExists(filepath.Join(repo, required)) {
			continue
		}
		return fmt.Sprintf("%s (%s): %s is missing in the checkout, so the suite cannot run. "+
			"Commit it (or install it) and run init again, or write the command by hand.",
			entry.Language.Name, manifest, required)
	}
	probe := entry.Detect.RequireJSON
	if probe == nil {
		return ""
	}
	path := filepath.Join(repo, probe.File)
	value, problem := jsonKeyValue(path, probe.Key)
	switch {
	case problem != "":
		return fmt.Sprintf("%s (%s): %s %s; nothing is proposed for it",
			entry.Language.Name, manifest, probe.File, problem)
	case value == "":
		return fmt.Sprintf("%s (%s): no %s, so there is no suite to prove. "+
			"Add one, or write the command by hand.", entry.Language.Name, manifest, probe.Key)
	}
	for _, placeholder := range probe.Placeholders {
		if strings.Contains(value, placeholder) {
			return fmt.Sprintf("%s (%s): %s is a placeholder (%q), which is not a suite. "+
				"Replace it, or write the command by hand.",
				entry.Language.Name, manifest, probe.Key, value)
		}
	}
	return ""
}

// catalogManifests lists the files the catalog detects by, in catalog order, for
// the note that says nothing matched.
func catalogManifests(catalog []claimtypes.CatalogEntry) []string {
	var names []string
	for _, entry := range catalog {
		if entry.Detect == nil {
			continue
		}
		names = append(names, entry.Detect.Files...)
	}
	return names
}

// jsonKeyValue reads a dotted key from a JSON manifest. A file this init cannot
// read is a problem for the reader, not a reason to propose a command the file
// never named.
func jsonKeyValue(path, key string) (value, problem string) {
	file, err := os.Open(path)
	if err != nil {
		return "", "cannot be read: " + err.Error()
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, maxManifestBytes+1))
	if err != nil {
		return "", "cannot be read: " + err.Error()
	}
	if len(data) > maxManifestBytes {
		return "", fmt.Sprintf("is larger than %d bytes, which is not a manifest", maxManifestBytes)
	}
	var manifest map[string]any
	if err := json.Unmarshal(data, &manifest); err != nil {
		return "", "is not valid JSON: " + err.Error()
	}
	var current any = manifest
	for _, part := range strings.Split(key, ".") {
		object, ok := current.(map[string]any)
		if !ok {
			return "", ""
		}
		current, ok = object[part]
		if !ok {
			return "", ""
		}
	}
	text, _ := current.(string)
	return strings.TrimSpace(text), ""
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func firstExisting(repo string, names ...string) string {
	for _, name := range names {
		if fileExists(filepath.Join(repo, name)) {
			return name
		}
	}
	return ""
}

// verify-claims init / prove admit the command they are about to prove as an
// entry of its own: the command comes from the operator's catalog or from the
// project's profile, and the gate admits a profile entry beside the allowlist
// (engine.PrepareProfileCommand). Refusing it here would send the operator to
// commit a profile this mode called unproven while the gate accepts it.
func prepareProofCommand(command string, allowlist []string) ([]string, *engine.Verdict) {
	argv, _, problem := engine.PrepareProfileCommand(command, allowlist, []string{command})
	return argv, problem
}

// proveInSandbox runs the proposal's test command once, in a throwaway checkout,
// under the same sandbox and the same allowlist the verification uses. The run is
// the whole point: a profile whose command was never run is a guess.
func proveInSandbox(repo, tmpDir string, language engine.Language, budget time.Duration) InitProof {
	proof := InitProof{Command: language.TestCommand}
	if tmpDir == "" {
		proof.Reason = "no working directory for the proof run"
		return proof
	}
	if budget <= 0 {
		budget = InitBudget
	}
	head := engine.Head(repo)
	if head == "" {
		proof.Reason = "the repository has no commit to run: the verifier inspects a checkout, " +
			"so init needs a git repository"
		return proof
	}
	ctx := &engine.Ctx{
		Repo:      repo,
		TmpDir:    tmpDir,
		Sandbox:   engine.SandboxRequire,
		Allowlist: engine.DefaultCommandAllowlist,
		Deadline:  time.Now().Add(budget),
		Languages: []engine.Language{language},
	}
	argv, problem := prepareProofCommand(language.TestCommand, ctx.Allowlist)
	if problem != nil {
		proof.Reason = problem.Reason
		return proof
	}
	checkout, failure := ctx.NewCheckout("init", head)
	if failure != nil {
		proof.Reason = failure.Reason
		return proof
	}
	defer checkout.Close()

	outcome, problem := ctx.RunInDirWithin(checkout.Dir, language.TestCommand, argv, initProofTimeout)
	if problem != nil {
		proof.Reason = problem.Reason
		return proof
	}
	proof.Exit = outcome.Code
	proof.Sandboxed = outcome.Sandboxed
	// The raw tail, not the five-line display an ordinary verdict carries: a
	// failed proof has to say which package failed, and the last five lines of a
	// suite run are the summary, not the cause.
	proof.Output = outcome.RawOutput
	return proof
}

package verify

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/carsteneu/yesmem/internal/verify/claimtypes"
	"github.com/carsteneu/yesmem/internal/verify/engine"
)

// ProveOptions is one proof run of a profile that already exists.
type ProveOptions struct {
	Repo   string
	TmpDir string
	// DataDir locates the operator's catalog, so a project file that overrides a
	// catalogued entry is proved with the merged entry and not a bare one.
	DataDir string
	// Budget bounds the run; zero means InitBudget.
	Budget time.Duration
	// Ceiling caps a project's declaration for an interactive proof run. A caller that
	// knows the operator's ceiling passes it; zero means the verifier's own.
	Ceiling time.Duration
	// Prove is the proof run. Nil means the sandboxed one.
	Prove func(engine.Language) InitProof
}

// ProveProfile runs the test command the project's own profile names, once, in
// the verifier's sandbox, and writes nothing.
//
// This is the step a hand-written profile needs before it may be committed: init
// writes a profile only after a green run, and a profile that was written by hand
// (because the catalog knows no entry for the language, or because the project
// needs a narrower command than the catalogued one) has not been through that.
// The command comes from .yesmem/verify.yaml and nothing else: proving a
// built-in entry instead would attribute its command to a profile that never
// named it.
func ProveProfile(options ProveOptions) (InitResult, error) {
	result := InitResult{Example: profileExample}
	if options.Repo == "" {
		return result, errors.New("no repository to prove")
	}
	catalog := claimtypes.LoadCatalog(options.DataDir)
	result.Notes = append(result.Notes, catalog.Warnings...)
	resolved, err := claimtypes.ResolveProfile(options.Repo, catalog.Languages())
	if err != nil {
		return result, err
	}
	if len(resolved.Commands.Tests) == 0 {
		if _, statErr := os.Stat(filepath.Join(options.Repo, claimtypes.ProfilePath)); errors.Is(statErr, os.ErrNotExist) {
			// Saying "names no test_command" about a file that is not there would
			// send the reader looking for the wrong defect.
			return result, fmt.Errorf("there is no %s in this repository; "+
				"run `yesmem verify-claims --init` to detect a stack and prove its command",
				claimtypes.ProfilePath)
		}
		return result, fmt.Errorf("%s names no test_command; add the command to the profile "+
			"and prove it, or run `yesmem verify-claims --init` to detect a stack",
			claimtypes.ProfilePath)
	}

	command := resolved.Commands.Tests[0]
	chosen := engine.Language{}
	found := false
	for _, language := range resolved.Languages {
		if language.TestCommand == command {
			chosen = language
			found = true
			break
		}
	}
	if !found {
		// Two entries under one name are one entry, and the later one's command
		// wins. Proving the earlier one would report a verdict about a command the
		// profile does not carry.
		return result, fmt.Errorf("%s names the command %q, which no language entry carries "+
			"(two entries under one name are one entry; the later one's command wins)",
			claimtypes.ProfilePath, command)
	}
	result.Detected = []InitDetection{{
		Name:     chosen.Name,
		Manifest: claimtypes.ProfilePath,
		Language: chosen,
	}}
	if extra := len(resolved.Commands.Tests) - 1; extra > 0 {
		result.Notes = append(result.Notes, fmt.Sprintf(
			"the profile names %d test commands; the proof run judges the first (%s).",
			len(resolved.Commands.Tests), chosen.TestCommand))
	}

	prove := options.Prove
	if prove == nil {
		ceiling := options.Ceiling
		if ceiling <= 0 {
			ceiling = MaxBudget
		}
		budget := EffectiveBudget(resolved.Commands.Budget, options.Budget, ceiling)
		prove = func(language engine.Language) InitProof {
			return proveInSandbox(options.Repo, options.TmpDir, language, budget)
		}
	}
	proof := prove(chosen)
	result.Proven = &proof
	result.Notes = append(result.Notes, classifyProof(result.Proven)...)
	return result, nil
}

// classifyProof names the proof's class and returns what a human has to know
// about the run: whether it judged the command at all, and if it did not, what
// kept it from doing so. The class is set here, in one place, so the injected
// seam of a unit test reports it exactly as a real run does.
func classifyProof(proof *InitProof) []string {
	if proof.Reason != "" || !proof.Sandboxed {
		// The run never judged the command: what it found is a gap in what the
		// machine could provide, not an answer about the code.
		proof.Class = ClassEnvironment
	}
	switch {
	case proof.Reason != "":
		return []string{fmt.Sprintf("the proof run of %q could not start: %s",
			proof.Command, proof.Reason)}
	case !proof.Sandboxed:
		// A pass outside the sandbox says nothing about the run the verifier will
		// make, and a profile written from it would be trusted as if it had been
		// proven.
		return []string{fmt.Sprintf("the proof run of %q did not run in the sandbox; "+
			"an unsandboxed run proves nothing about the verifier's run", proof.Command)}
	case proof.Exit != 0:
		return []string{fmt.Sprintf("the proof run of %q exited %d. The run happens in a clean clone "+
			"of HEAD, so dependencies that are ignored or uncommitted (vendor/, node_modules/, .venv/) "+
			"are not there", proof.Command, proof.Exit)}
	}
	return nil
}

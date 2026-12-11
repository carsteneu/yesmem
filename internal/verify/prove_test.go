package verify

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carsteneu/yesmem/internal/verify/claimtypes"
	"github.com/carsteneu/yesmem/internal/verify/engine"
)

// writeProveProfile puts a hand-written profile in the project, the way a human
// who added a language to the catalog would.
func writeProveProfile(t *testing.T, repo, body string) {
	t.Helper()
	path := filepath.Join(repo, claimtypes.ProfilePath)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write profile: %v", err)
	}
}

// A profile written by hand is a guess until its command ran. --prove is that
// run, and it writes nothing: the file is the project's word, not the prover's.
func TestProveRunsTheCommandTheProfileNames(t *testing.T) {
	repo := initRepo(t, "prove-green")
	writeProveProfile(t, repo, "languages:\n"+
		"  - name: rust\n"+
		"    source_extensions: [\".rs\"]\n"+
		"    test_file_patterns: [\"_test\\\\.rs$\"]\n"+
		"    test_command: cargo test --offline\n")

	var proved engine.Language
	result, err := ProveProfile(ProveOptions{Repo: repo, Prove: func(language engine.Language) InitProof {
		proved = language
		return InitProof{Command: language.TestCommand, Exit: 0, Sandboxed: true}
	}})
	if err != nil {
		t.Fatalf("ProveProfile: %v", err)
	}
	if proved.TestCommand != "cargo test --offline" {
		t.Fatalf("proved command = %q, want the profile's", proved.TestCommand)
	}
	if result.Written != "" {
		t.Errorf("written = %q, want nothing: a proof must not write", result.Written)
	}
	if result.Proven == nil || result.Proven.Exit != 0 || result.Proven.Class != ClassNone {
		t.Fatalf("proven = %+v, want a green run that judged the command", result.Proven)
	}
	if result.Proven.Command != "cargo test --offline" {
		t.Errorf("proven command = %q", result.Proven.Command)
	}
}

// A red run proves the opposite of what a committed profile needs, and the
// result says so in the class: an environment gap is not the command's fault.
func TestProveKeepsTheReasonOfAFailedRun(t *testing.T) {
	repo := initRepo(t, "prove-red")
	writeProveProfile(t, repo, "languages:\n"+
		"  - name: rust\n"+
		"    source_extensions: [\".rs\"]\n"+
		"    test_file_patterns: [\"_test\\\\.rs$\"]\n"+
		"    test_command: cargo test --offline\n")

	result, err := ProveProfile(ProveOptions{Repo: repo, Prove: func(language engine.Language) InitProof {
		return InitProof{Command: language.TestCommand, Exit: 1, Sandboxed: true, Output: "test failed"}
	}})
	if err != nil {
		t.Fatalf("ProveProfile: %v", err)
	}
	if result.Proven == nil || result.Proven.Exit != 1 {
		t.Fatalf("proven = %+v, want the red run", result.Proven)
	}
	if result.Proven.Class != ClassNone {
		t.Errorf("class = %q, want none: a red suite is the command's answer, not a gap", result.Proven.Class)
	}
	if !notesContain(result, "exited 1") {
		t.Errorf("notes do not name the exit: %v", result.Notes)
	}

	gap, err := ProveProfile(ProveOptions{Repo: repo, Prove: func(engine.Language) InitProof {
		return InitProof{Reason: "sandbox required but bubblewrap is not available in PATH"}
	}})
	if err != nil {
		t.Fatalf("ProveProfile: %v", err)
	}
	if gap.Proven == nil || gap.Proven.Class != ClassEnvironment {
		t.Fatalf("proven = %+v, want an environment gap", gap.Proven)
	}
}

// The proof has to judge a command under the same rule the gate will apply: a
// profile entry that is not on the allowlist is still the project's own command,
// and refusing it here would send the operator to commit an unproven profile that
// the gate would then accept. The escape rules stay untouched.
func TestAProofAdmitsTheCommandTheProfileNames(t *testing.T) {
	argv, problem := prepareProofCommand("make integration", engine.DefaultCommandAllowlist)
	if problem != nil {
		t.Fatalf("the profile's own command was refused: %s", problem.Reason)
	}
	if len(argv) == 0 || argv[0] != "make" {
		t.Fatalf("argv = %v, want the parsed command", argv)
	}

	if _, problem := prepareProofCommand("go test; rm -rf /", engine.DefaultCommandAllowlist); problem == nil {
		t.Fatal("a command carrying a shell separator was admitted")
	}
}

// A command no language entry carries cannot be proved as that language: two
// entries under one name are one entry, and the later one's command wins. Proving
// the earlier command would report a verdict about a command the merged profile
// does not name.
func TestProveRefusesACommandNoEntryCarries(t *testing.T) {
	repo := initRepo(t, "prove-collision")
	writeProveProfile(t, repo, "languages:\n"+
		"  - name: rust\n"+
		"    source_extensions: [\".rs\"]\n"+
		"    test_command: cargo test --offline\n"+
		"  - name: rust\n"+
		"    test_command: cargo test --release\n")

	_, err := ProveProfile(ProveOptions{Repo: repo, Prove: func(engine.Language) InitProof {
		t.Fatal("a proof ran for a command the merged profile does not name")
		return InitProof{}
	}})
	if err == nil {
		t.Fatal("ProveProfile proved a command no entry carries")
	}
	if !strings.Contains(err.Error(), "cargo test --offline") {
		t.Errorf("error = %v, want it to name the command", err)
	}
}

// There is nothing to prove without a command, and the answer names the mode
// that produces one instead of running something nobody asked for.
func TestProveWithoutAProfileNamesTheInitMode(t *testing.T) {
	repo := initRepo(t, "prove-none")

	_, err := ProveProfile(ProveOptions{Repo: repo, Prove: func(engine.Language) InitProof {
		t.Fatal("a proof ran without a profile")
		return InitProof{}
	}})
	if err == nil {
		t.Fatal("ProveProfile without a profile succeeded")
	}
	if !strings.Contains(err.Error(), "--init") {
		t.Errorf("error = %v, want it to name the init mode", err)
	}
	// The file is not there, so the message must not talk about a field of it:
	// the reader would look for a defect in a file that does not exist.
	if !strings.Contains(err.Error(), "there is no") {
		t.Errorf("error = %v, want it to name the missing file", err)
	}
}

// A profile that carries languages but no command names nothing that may run:
// proving the built-in entry instead would attribute its command to the profile.
func TestProveWithoutACommandInTheProfileFails(t *testing.T) {
	repo := initRepo(t, "prove-nocommand")
	writeProveProfile(t, repo, "languages:\n"+
		"  - name: rust\n"+
		"    source_extensions: [\".rs\"]\n")

	_, err := ProveProfile(ProveOptions{Repo: repo, Prove: func(engine.Language) InitProof {
		t.Fatal("a proof ran without a named command")
		return InitProof{}
	}})
	if err == nil {
		t.Fatal("ProveProfile without a test command succeeded")
	}
	if !strings.Contains(err.Error(), "test_command") {
		t.Errorf("error = %v, want it to name the missing field", err)
	}
}

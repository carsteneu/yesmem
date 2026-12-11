package engine

import (
	"strings"
	"testing"
)

// The project's own profile names the command its stack runs. That command needs
// no built-in entry: a PHP project whose suite is `./vendor/bin/phpunit` with a
// custom bootstrap, or a Makefile target no built-in knows, is the project's word
// about itself. The guard is the exact entry, never a family of commands.
func TestPrepareProfileCommandAdmitsExactlyTheProjectCommand(t *testing.T) {
	allowlist := []string{"go test"}
	profile := []string{"make integration"}

	argv, _, verdict := PrepareProfileCommand("make integration", allowlist, profile)
	if verdict != nil {
		t.Fatalf("the project's own command was refused: %s", verdict.Reason)
	}
	if strings.Join(argv, " ") != "make integration" {
		t.Errorf("argv = %v, want the project command's tokens", argv)
	}

	// A command that merely starts with the project's entry is not that entry:
	// an extra argument changes what runs, and only the project's own words are
	// admitted.
	for _, command := range []string{
		"make integration --all",
		"make integration-fast",
		"make integration2",
		"make",
		"./make integration",
	} {
		if _, _, refused := PrepareProfileCommand(command, allowlist, profile); refused == nil {
			t.Errorf("%q was admitted, want a refusal: it is not the profile's exact command", command)
		}
	}
}

// A runner whose invocation carries a task-specific argument can never be
// admitted by an exact entry: a Playwright run names the one spec under test, a
// unittest run names one module. Without a placeholder such a project is
// permanently unverifiable, however carefully it writes its profile.
func TestPrepareProfileCommandAdmitsATrailingPlaceholder(t *testing.T) {
	allowlist := []string{"go test"}
	profile := []string{"node node_modules/@playwright/test/cli.js test *"}
	spec := "node node_modules/@playwright/test/cli.js test -c tests/inhalte/playwright.config.mjs banner_design.spec.mjs"

	argv, _, verdict := PrepareProfileCommand(spec, allowlist, profile)
	if verdict != nil {
		t.Fatalf("the profile's placeholder did not admit %q: %s", spec, verdict.Reason)
	}
	if strings.Join(argv, " ") != spec {
		t.Errorf("argv = %v, want the invoked command's own tokens", argv)
	}
	// The placeholder stands for further tokens, and for none.
	if _, _, refused := PrepareProfileCommand("node node_modules/@playwright/test/cli.js test",
		allowlist, profile); refused != nil {
		t.Errorf("the bare prefix was refused: %s", refused.Reason)
	}

	// The prefix is the guard: the tool stays the one the profile named.
	for _, command := range []string{
		"node ./attacker.js test",
		"node node_modules/other/cli.js test spec.mjs",
		"bash node_modules/@playwright/test/cli.js test spec.mjs",
		"node node_modules/@playwright/test/cli.js run spec.mjs",
	} {
		if _, _, refused := PrepareProfileCommand(command, allowlist, profile); refused == nil {
			t.Errorf("%q was admitted; the placeholder must only widen the argument list", command)
		}
	}
}

// A star inside a token is not a placeholder: only a token of its own at the end
// of the entry widens the list, so a typo cannot become a wildcard.
func TestProfilePlaceholderIsATokenOfItsOwn(t *testing.T) {
	for _, entry := range []string{"go test --r*", "go test * --json", "go*"} {
		if IsProfileCommand("go test --race", []string{entry}) {
			t.Errorf("%q acted as a wildcard", entry)
		}
	}
}

// The refusal has to say what the profile would have accepted, or the agent
// retries the same shape and spends another run.
func TestPrepareProfileCommandNamesTheProfileEntry(t *testing.T) {
	_, _, verdict := PrepareProfileCommand("make integration --all", []string{"go test"},
		[]string{"make integration"})
	if verdict == nil {
		t.Fatal("a command extending the profile entry was admitted")
	}
	if !strings.Contains(verdict.Reason, "make integration") {
		t.Errorf("reason = %q, want it to name the profile's command", verdict.Reason)
	}
	if verdict.Class != ClassEnvironment {
		t.Errorf("class = %q, want the allowlist gate's class", verdict.Class)
	}
}

// The built-in allowlist keeps its own behaviour: the profile entry is an
// addition for one claim family, not a replacement.
func TestPrepareProfileCommandKeepsTheAllowlistBehaviour(t *testing.T) {
	allowlist := []string{"go test"}
	profile := []string{"make integration"}

	if _, _, verdict := PrepareProfileCommand("go test -run TestOne ./internal/...", allowlist, profile); verdict != nil {
		t.Errorf("an allowlisted command was refused: %s", verdict.Reason)
	}
	if _, _, verdict := PrepareProfileCommand("curl http://example.invalid", allowlist, profile); verdict == nil {
		t.Error("a command outside both lists was admitted")
	}
}

// A repository without a profile is exactly the old verifier: the empty list
// widens nothing, including for a caller-supplied narrower allowlist.
func TestPrepareProfileCommandWithoutAProfileIsTheOldGate(t *testing.T) {
	allowlist := []string{"go test"}

	for _, command := range []string{"vendor/bin/phpunit", "make integration", "go test ./..."} {
		_, _, withProfile := PrepareProfileCommand(command, allowlist, nil)
		_, _, plain := PrepareCommand(command, allowlist)
		if (withProfile == nil) != (plain == nil) {
			t.Errorf("%q: profile gate and plain gate disagree (profile=%v, plain=%v)",
				command, withProfile, plain)
		}
	}
}

// A refusal that names only the entries a project already wrote leaves the reader
// where the run started: the runner it wants to call names its target in the
// call, so no exact entry can ever match it. The refusal has to name the way out.
func TestRefusalNamesThePlaceholder(t *testing.T) {
	_, _, verdict := PrepareProfileCommand(
		"node node_modules/@playwright/test/cli.js test tests/inhalte/banner.spec.mjs",
		[]string{"go test"},
		[]string{"python3 -m unittest discover -s tests"})
	if verdict == nil {
		t.Fatal("the runner call was admitted")
	}
	if !strings.Contains(verdict.Reason, ProfilePlaceholder) {
		t.Errorf("the refusal does not name the placeholder: %q", verdict.Reason)
	}
}

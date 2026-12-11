package claimtypes

import (
	"strings"
	"testing"
	"time"
)

// A project may declare how long its verification run needs, because its suite is
// the thing that knows. The value travels with the commands the file names, so the
// caller reads one file once.
func TestAProjectProfileCanDeclareItsRunBudget(t *testing.T) {
	repo := profileRepo(t, "budget")
	writeRawProfile(t, repo, "budget: 30m\n"+
		"languages:\n  - name: go\n    test_command: go test ./...\n")

	resolved, err := ResolveProfile(repo, DefaultLanguages())
	if err != nil {
		t.Fatalf("ResolveProfile: %v", err)
	}
	if got := resolved.Commands.Budget; got != 30*time.Minute {
		t.Fatalf("budget = %s, want 30m", got)
	}
}

// The declaration is read from the commit, like the commands: a run that is judged
// must not be steered by an uncommitted edit beside it.
func TestTheCommittedProfileCarriesTheBudget(t *testing.T) {
	repo, _ := makeClaimRepo(t, "budgetcommitted", map[string]string{ProfilePath: "budget: 25m\n" +
		"languages:\n  - name: go\n    test_command: go test ./...\n"})

	commands, ok := CommittedProfile(repo)
	if !ok {
		t.Fatal("the committed profile does not read back")
	}
	if commands.Budget != 25*time.Minute {
		t.Errorf("committed budget = %s, want 25m", commands.Budget)
	}
}

// A budget nobody can apply is a schema error, like every other field: silently
// ignoring it would leave the reader with a setting that never takes effect.
func TestABrokenBudgetIsRefused(t *testing.T) {
	for _, body := range []string{"budget: soon\n", "budget: -5m\n", "budget: 0s\n"} {
		t.Run(strings.TrimSpace(body), func(t *testing.T) {
			repo := profileRepo(t, "budget-broken")
			writeRawProfile(t, repo, body+
				"languages:\n  - name: go\n    test_command: go test ./...\n")

			_, err := ResolveLanguages(repo, DefaultLanguages())
			if err == nil {
				t.Fatal("a broken budget was accepted")
			}
			if !strings.Contains(err.Error(), "budget") {
				t.Errorf("error = %v, want it to name the field", err)
			}
		})
	}
}

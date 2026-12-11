package guard

import (
	"strings"
	"testing"
)

// projectWith builds the composed rules with a project block, the way LoadRules
// hands them over: the standard rules, then the deviations between the markers.
func projectWith(deviations string) string {
	return "1. Never ship a secret.\n\n" +
		projectRulesHeading + "\n" + deviations + "\n" + projectRulesEnd + "\n"
}

// shellBlockRequest is a Bash call judged without a model: the data directory is
// empty, so the guard has no credential and the deterministic half is the whole
// answer.
func shellBlockRequest(t *testing.T, command, rules string) Request {
	t.Helper()
	req := bashRequest(command, rules)
	req.DataDir = t.TempDir()
	return req
}

// A repository can protect a command its own stack must never run. Without a line
// like this the shell path only knows the numbers the Decision Policy classifies,
// so a project has no way to stop a publish or a force-push.
func TestShellBlockStopsACommandTheProjectForbids(t *testing.T) {
	rules := projectWith("1000. shell-block: ^npm publish")

	decision := Check(shellBlockRequest(t, "npm publish --access public", rules))
	if decision.Decision != "BLOCK" {
		t.Fatalf("decision = %s, want BLOCK: %s", decision.Decision, decision.Detail)
	}
	if !decision.Enforceable {
		t.Error("a project's own shell-block must be enforceable, not advice")
	}
	reason := strings.Join(decision.Violations, " ")
	if !strings.Contains(reason, "1000") {
		t.Errorf("the violation does not name the rule: %q", reason)
	}
	if !strings.Contains(reason, "npm publish") {
		t.Errorf("the violation does not name the pattern: %q", reason)
	}
}

// The pattern is a guard, not a blanket: a command the project did not name runs
// on into the ordinary path. Asserted on the branch itself — the path behind it is
// the model, and a test that measured it would depend on an endpoint.
func TestShellBlockLetsOtherCommandsThrough(t *testing.T) {
	rules := projectWith("1000. shell-block: ^npm publish")

	if decision, judged := checkShellBlock(shellBlockRequest(t, "npm run build", rules)); judged {
		t.Fatalf("an unnamed command was blocked by the project's pattern: %v", decision.Violations)
	}
}

// Only the project's own text declares one. A standard rule may not, or an
// installation could not be overridden project by project.
func TestShellBlockOnlyCountsInsideTheProjectBlock(t *testing.T) {
	rules := "1. shell-block: ^npm publish\n\n" + projectRulesHeading + "\n## End of Project Rules\n"

	if decision, judged := checkShellBlock(shellBlockRequest(t, "npm publish", rules)); judged {
		t.Fatalf("a standard rule acted as a shell-block: %v", decision.Violations)
	}
}

// A number below the reserved floor is prose, not a rule the model may cite, and
// the same has to hold for the pattern it carries.
func TestShellBlockBelowTheFloorIsIgnored(t *testing.T) {
	rules := projectWith("25. shell-block: ^npm publish")

	if decision, judged := checkShellBlock(shellBlockRequest(t, "npm publish", rules)); judged {
		t.Fatalf("a rule below the floor blocked a command: %v", decision.Violations)
	}
}

// A pattern that does not compile must not stop the session: it is dropped, and
// the drop is reported so the typo is visible instead of silently absent.
func TestShellBlockDropsAnUncompilablePattern(t *testing.T) {
	rules := projectWith("1000. shell-block: ^npm (publish")

	if decision, judged := checkShellBlock(shellBlockRequest(t, "npm publish", rules)); judged {
		t.Fatalf("a broken pattern blocked a command: %v", decision.Violations)
	}
	patterns, problems := shellBlockPatterns(projectBlockBody(rules))
	if len(patterns) != 0 {
		t.Errorf("a broken pattern was compiled: %v", patterns)
	}
	if len(problems) != 1 || !strings.Contains(problems[0], "1000") {
		t.Errorf("the dropped pattern was not reported: %v", problems)
	}
}

// A dropped pattern has to reach the reader, or the project believes it guards a
// command it does not.
func TestShellBlockDropTravelsWithTheAnswer(t *testing.T) {
	rules := projectWith("1000. shell-block: ^npm (publish")
	req := shellBlockRequest(t, "npm run build", rules)

	decision := shellBlockNotice(req, Decision{Decision: "PASS"})
	if !strings.Contains(decision.Detail, "shell-block ignored") {
		t.Errorf("the drop is not named: %q", decision.Detail)
	}
	if !strings.Contains(decision.Detail, "1000") {
		t.Errorf("the drop does not name the rule: %q", decision.Detail)
	}
	// A block is answered by the rule, not by the typo next to it.
	if blocked := shellBlockNotice(req, Decision{Decision: "BLOCK"}); strings.Contains(blocked.Detail, "shell-block ignored") {
		t.Errorf("a block carried the typo notice: %q", blocked.Detail)
	}
}

// Several lines are several guards, and the one that matches is the one the
// answer names.
func TestShellBlockKeepsEveryLine(t *testing.T) {
	rules := projectWith("1000. shell-block: ^npm publish\n1001. shell-block: ^git push --force")

	for command, want := range map[string]string{
		"npm publish":      "1000",
		"git push --force": "1001",
	} {
		decision := Check(shellBlockRequest(t, command, rules))
		if decision.Decision != "BLOCK" {
			t.Errorf("%q: decision = %s, want BLOCK", command, decision.Decision)
			continue
		}
		if reason := strings.Join(decision.Violations, " "); !strings.Contains(reason, want) {
			t.Errorf("%q: the violation names %q, want %q", command, reason, want)
		}
	}
	if decision, judged := checkShellBlock(shellBlockRequest(t, "git push --follow", rules)); judged {
		t.Errorf("a command no line names was blocked: %v", decision.Violations)
	}
}

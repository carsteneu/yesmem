package verify

import (
	"context"
	"strings"
	"testing"

	"github.com/carsteneu/yesmem/internal/verify/engine"
)

// A changed file no language profile covers is not the report's defect: the
// report is right about what changed, the verifier has no language to judge it
// with. The class says so, and the reason keeps the file and its extension so a
// reader can add the language without guessing.
func TestUncoveredChangedFilesAreAProfileGap(t *testing.T) {
	repo, base, head := profileRepo(t, "profile-gap",
		map[string]string{"src/lib.rs": "pub fn limit() -> i32 { 2 }\n"},
		map[string]string{"src/lib.rs": "pub fn limit() -> i32 { 1 }\n"},
	)
	cases := []struct {
		claim string
		kind  string
	}{
		{claim: "[MUTATION: changed-lines]", kind: "mutation"},
		{claim: "[COVERAGE: changed-lines]", kind: "coverage_delta"},
	}
	for _, test := range cases {
		t.Run(test.claim, func(t *testing.T) {
			report, err := Verify(context.Background(), Request{
				Repo:    repo,
				Base:    base,
				Report:  "[COMMIT: " + head + "]\n" + test.claim + "\n",
				TmpDir:  profileRepoDir(t, "profile-gap-tmp"),
				Sandbox: engine.SandboxOff,
			})
			if err != nil {
				t.Fatalf("Verify: %v", err)
			}
			verdict := verdictOfKind(t, report, test.kind)
			if verdict.Class != ClassProfileMissing {
				t.Fatalf("class = %q (%s), want a profile gap", verdict.Class, verdict.Reason)
			}
			for _, want := range []string{"no language profile covers", "src/lib.rs", ".rs"} {
				if !strings.Contains(verdict.Reason, want) {
					t.Errorf("reason %q does not name %q", verdict.Reason, want)
				}
			}
			if report.Decision.Kind != "profile_missing" {
				t.Errorf("decision = %q (%s), want profile_missing", report.Decision.Kind, report.Decision.Reason)
			}
		})
	}
}

// A diff that changed only test files is still the report's own defect: the
// verifier had a language for it and nothing to judge, which is what the report
// asserted anyway.
func TestATestOnlyDiffStaysADefect(t *testing.T) {
	repo, base, head := profileRepo(t, "profile-gap-tests",
		map[string]string{"internal/app/app_test.go": "package app\n"},
		map[string]string{"internal/app/app_test.go": "package app\n\nvar _ = 1\n"},
	)

	report, err := Verify(context.Background(), Request{
		Repo:    repo,
		Base:    base,
		Report:  "[COMMIT: " + head + "]\n[MUTATION: changed-lines]\n",
		TmpDir:  profileRepoDir(t, "profile-gap-tests-tmp"),
		Sandbox: engine.SandboxOff,
	})
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	verdict := verdictOfKind(t, report, "mutation")
	if verdict.Class != ClassDefect {
		t.Fatalf("class = %q (%s), want a defect", verdict.Class, verdict.Reason)
	}
}

// A diff of test files plus one uncovered document is still the report's defect,
// not a language gap: the verifier had the language and there was nothing to judge.
func TestATestOnlyDiffBesideAnUncoveredFileStaysADefect(t *testing.T) {
	repo, base, head := profileRepo(t, "profile-gap-mixed",
		map[string]string{
			"internal/app/app_test.go": "package app\n",
			"CHANGELOG.md":             "one\n",
		},
		map[string]string{
			"internal/app/app_test.go": "package app\n\nvar _ = 1\n",
			"CHANGELOG.md":             "two\n",
		},
	)

	report, err := Verify(context.Background(), Request{
		Repo:    repo,
		Base:    base,
		Report:  "[COMMIT: " + head + "]\n[MUTATION: changed-lines]\n",
		TmpDir:  profileRepoDir(t, "profile-gap-mixed-tmp"),
		Sandbox: engine.SandboxOff,
	})
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	verdict := verdictOfKind(t, report, "mutation")
	if verdict.Class != ClassDefect {
		t.Fatalf("class = %q (%s), want a defect: a test-only diff has nothing to mutate",
			verdict.Class, verdict.Reason)
	}
}

// The exit code is for a script, and a script has to tell the three apart: a wrong
// report, an exhausted budget, and "one language entry is missing". Without its own
// code a profile gap reads as "nothing proven" (3) or, worse, as a defect.
func TestAProfileGapHasItsOwnExitCode(t *testing.T) {
	gap := Unverifiable("no language profile covers: a.rs (.rs)").WithClass(ClassProfileMissing)
	gap.Kind = "mutation"

	if got := ExitCode([]Verdict{gap}, true); got != ExitProfileMissing {
		t.Errorf("strict exit = %d, want %d", got, ExitProfileMissing)
	}
	// Outside strict mode the gap is still not success, and it is not "nothing
	// proven" either: it has its own code in both modes, or one run would report
	// "blocked" and "exit 0" at once.
	if got := ExitCode([]Verdict{gap}, false); got != ExitProfileMissing {
		t.Errorf("non-strict exit = %d, want %d", got, ExitProfileMissing)
	}
	confirmedEarly := Confirmed("proved")
	confirmedEarly.Kind = "commit_exists"
	if got := ExitCode([]Verdict{confirmedEarly, gap}, false); got != ExitProfileMissing {
		t.Errorf("non-strict exit beside a proven claim = %d, want %d", got, ExitProfileMissing)
	}
	// A defect still outranks it, and a proven claim beside it does not make the run
	// a success.
	defect := Unverifiable("bad").WithClass(ClassDefect)
	defect.Kind = "profile"
	if got := ExitCode([]Verdict{gap, defect}, true); got != ExitDefect {
		t.Errorf("exit = %d, want the defect", got)
	}
	confirmed := Confirmed("proved")
	confirmed.Kind = "commit_exists"
	if got := ExitCode([]Verdict{confirmed, gap}, true); got != ExitProfileMissing {
		t.Errorf("exit = %d, want the gap beside a proven claim", got)
	}
}

// The reason has to be actionable for the file it names: an extension it can be
// added for, and — when the changed files are not code at all — the other honest
// answer instead of a language nobody should invent.
func TestTheProfileGapReasonFitsTheFiles(t *testing.T) {
	repo, base, head := profileRepo(t, "profile-gap-wording",
		map[string]string{"README.md": "one\n", "LICENSE": "a\n"},
		map[string]string{"README.md": "two\n", "LICENSE": "b\n"},
	)
	report, err := Verify(context.Background(), Request{
		Repo: repo, Base: base,
		Report: "[COMMIT: " + head + "]\n[COVERAGE: changed-lines]\n",
		TmpDir: profileRepoDir(t, "profile-gap-wording-tmp"), Sandbox: engine.SandboxOff,
	})
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	verdict := verdictOfKind(t, report, "coverage_delta")
	if verdict.Class != ClassProfileMissing {
		t.Fatalf("class = %q (%s)", verdict.Class, verdict.Reason)
	}
	if strings.Contains(verdict.Reason, "()") {
		t.Errorf("reason renders an empty extension: %q", verdict.Reason)
	}
	if !strings.Contains(verdict.Reason, "(no extension)") {
		t.Errorf("reason = %q, want a name for the extensionless file", verdict.Reason)
	}
	if !strings.Contains(verdict.Reason, "no changed file is code") {
		t.Errorf("reason = %q, want the answer for files that are not code", verdict.Reason)
	}
}

// agent has something to do, and it is not the report it has to correct.
// A profile gap outranks a budget limit but never a refutation or a defect: the
// agent has something to do, and it is not the report it has to correct.
func TestAProfileGapOutranksALimitButNotADefect(t *testing.T) {
	policy := YesloopDonePolicy()
	gap := engine.Unverifiable("no language profile covers: a.rs (.rs)").
		WithClass(ClassProfileMissing)
	gap.Kind = "mutation"
	limit := engine.Unverifiable("budget").WithClass(ClassLimit)
	limit.Kind = "coverage_delta"
	defect := engine.Unverifiable("bad").WithClass(ClassDefect)
	defect.Kind = "profile"

	if got := policy.Decide([]Verdict{limit, gap}); got.Kind != "profile_missing" {
		t.Errorf("decision = %q, want profile_missing over limit", got.Kind)
	}
	if got := policy.Decide([]Verdict{gap, defect}); got.Kind != "defect" {
		t.Errorf("decision = %q, want defect over profile_missing", got.Kind)
	}
}

package verify

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/carsteneu/yesmem/internal/verify/engine"
)

// A proof gives up no earlier than the gate would: otherwise the agent is refused a
// command the gate accepts, and the ladder sends it to the orchestrator over a suite
// that would have passed.
func TestTheProofOutlastsTheGatesCommandLimit(t *testing.T) {
	if initProofTimeout <= engine.DefaultTestTimeout {
		t.Fatalf("proof timeout %s <= the gate's per-command limit %s",
			initProofTimeout, engine.DefaultTestTimeout)
	}
	if InitBudget < initProofTimeout {
		t.Fatalf("init budget %s < one proof run %s", InitBudget, initProofTimeout)
	}
}

// One cold suite has to fit inside a run: the per-command timeout is the larger
// of the two numbers was the bug, a run that dies as "limit" while its first
// command is still allowed to run.
func TestTheDefaultBudgetFitsOneColdSuite(t *testing.T) {
	if DefaultBudget <= engine.DefaultTestTimeout {
		t.Fatalf("run budget %s <= command timeout %s: a single cold suite could never finish",
			DefaultBudget, engine.DefaultTestTimeout)
	}
	if MaxBudget < DefaultBudget {
		t.Fatalf("ceiling %s < default %s", MaxBudget, DefaultBudget)
	}
}

// A repository may ask for more time than the default and never for more than the
// ceiling: its file is repository-controlled, the machine is not.
func TestEffectiveBudgetRespectsTheCeiling(t *testing.T) {
	cases := []struct {
		name     string
		declared time.Duration
		fallback time.Duration
		ceiling  time.Duration
		want     time.Duration
	}{
		{name: "nothing declared", fallback: 20 * time.Minute, ceiling: MaxBudget, want: 20 * time.Minute},
		{name: "declared", declared: 30 * time.Minute, fallback: 20 * time.Minute, ceiling: MaxBudget, want: 30 * time.Minute},
		{name: "declared over the ceiling", declared: 2 * time.Hour, fallback: 20 * time.Minute, ceiling: MaxBudget, want: MaxBudget},
		{name: "no fallback", ceiling: MaxBudget, want: DefaultBudget},
		// Zero means "nobody capped this", never "unlimited": a repository's own
		// declaration must not become unbounded because a caller forgot the argument.
		{name: "no ceiling", declared: time.Hour, fallback: time.Minute, want: DefaultBudget},
		{name: "zero ceiling", declared: 10 * time.Hour, fallback: time.Minute, want: DefaultBudget},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			if got := EffectiveBudget(test.declared, test.fallback, test.ceiling); got != test.want {
				t.Errorf("EffectiveBudget(%s, %s, %s) = %s, want %s",
					test.declared, test.fallback, test.ceiling, got, test.want)
			}
		})
	}
}

// An exhausted budget is a machine verdict, and the reader has to learn where the
// number comes from: the built-in default is the one thing nobody can raise from
// the outside.
func TestTheLimitMessageNamesTheBudgetAndWhereToRaiseIt(t *testing.T) {
	report, err := Verify(context.Background(), Request{
		Report: "[COMMIT: " + strings.Repeat("a", 40) + "]\n",
		TmpDir: t.TempDir(),
		Budget: time.Nanosecond,
	})
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	var limit *Verdict
	for index := range report.Verdicts {
		if report.Verdicts[index].Class == ClassLimit {
			limit = &report.Verdicts[index]
		}
	}
	if limit == nil {
		t.Fatalf("no limit verdict in %+v", report.Verdicts)
	}
	for _, want := range []string{"budget", "done_verify.budget", "budget:"} {
		if !strings.Contains(limit.Reason, want) {
			t.Errorf("reason %q does not name %q", limit.Reason, want)
		}
	}
	if !strings.Contains(limit.Reason, "1ns") {
		t.Errorf("reason %q does not name the budget that applied", limit.Reason)
	}
}

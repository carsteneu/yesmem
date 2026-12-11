package claimtypes

import (
	"strings"
	"testing"

	"github.com/carsteneu/yesmem/internal/verify/engine"
)

// A base that spans a whole history is not the branch's fork point, and the
// verdict has to say so: the reader cannot act on "diff scope mismatch" when the
// real cause is a base the repository never named.
func TestDiffScopeNamesAWideBase(t *testing.T) {
	base := map[string]string{"planned.toy": "one\n"}
	head := map[string]string{"planned.toy": "two\n"}
	for _, name := range []string{"m1.toy", "m2.toy", "m3.toy", "m4.toy", "m5.toy", "m6.toy",
		"m7.toy", "m8.toy", "m9.toy", "m10.toy", "m11.toy", "m12.toy", "m13.toy", "m14.toy",
		"m15.toy", "m16.toy", "m17.toy", "m18.toy", "m19.toy", "m20.toy", "m21.toy", "m22.toy"} {
		head[name] = "inherited\n"
	}
	repo, baseCommit, headCommit := makeMutationRepo(t, "diffscope-wide", base, head)

	claim := engine.Claim{
		Kind:   "diff_scope",
		Commit: headCommit,
		Files:  []string{"planned.toy"},
	}
	ctx := &engine.Ctx{Repo: repo, Base: baseCommit}
	verdict := CheckDiffScope(claim, ctx)
	if verdict.Status != engine.StatusRefuted {
		t.Fatalf("status = %s, want refuted: the scope still does not match", verdict.Status)
	}
	if !strings.Contains(verdict.Reason, "diff_base") {
		t.Errorf("reason does not name the remedy: %q", verdict.Reason)
	}
	if !strings.Contains(verdict.Reason, ProfilePath) {
		t.Errorf("reason does not name where to declare it: %q", verdict.Reason)
	}
}

// A narrow mismatch is the report's own defect and must stay a plain refutation:
// naming the base there would send the reader after the wrong cause.
func TestDiffScopeKeepsANarrowMismatchPlain(t *testing.T) {
	base := map[string]string{"planned.toy": "one\n"}
	head := map[string]string{"planned.toy": "two\n", "extra.toy": "not planned\n"}
	repo, baseCommit, headCommit := makeMutationRepo(t, "diffscope-narrow", base, head)

	claim := engine.Claim{
		Kind:   "diff_scope",
		Commit: headCommit,
		Files:  []string{"planned.toy"},
	}
	ctx := &engine.Ctx{Repo: repo, Base: baseCommit}
	verdict := CheckDiffScope(claim, ctx)
	if verdict.Status != engine.StatusRefuted {
		t.Fatalf("status = %s, want refuted", verdict.Status)
	}
	if strings.Contains(verdict.Reason, "diff_base") {
		t.Errorf("a narrow mismatch was blamed on the base: %q", verdict.Reason)
	}
}

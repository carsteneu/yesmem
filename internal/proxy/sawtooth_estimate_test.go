package proxy

import (
	"testing"
	"time"
)

// Regression tests for the collapse loop of 2026-11-16 (req 3530, session
// ses_e35dab10effeNXZWn1BcP167oy): the estimator reported 830k for a 12-message
// payload that the API charged 67k for. Two things kept the loop alive:
//
//  1. the validity band of the calibration sample (0.5..2.0) could not
//     represent a counting error of one order of magnitude, so the measured
//     ratio 0.081 was discarded and the collapse budget stayed at 1x;
//  2. the frozen-prefix expiry compared our own (inflated) count against a
//     threshold measured in API tokens, so the prefix looked expired on every
//     following request and the collapse repeated.
//
// Helpers carry the sawtoothEstimate prefix so parallel loops in this package
// cannot collide on a name.

const sawtoothEstimateThread = "opencode:ses_sawtooth_estimate"

// sawtoothEstimateSample records one response the way the proxy does: the
// estimate of the payload that was sent, then the API total for it.
func sawtoothEstimateSample(st *SawtoothTrigger, thread string, estimate, actual int, collapsed bool) {
	st.SetSentEstimate(thread, estimate)
	st.UpdateAfterResponse(thread, actual, 12, collapsed)
}

// TestEstimateFactorBand_RepresentsCountingErrorOfAnOrderOfMagnitude pins the
// live sample: estimate 830k, actual 67k. A factor pinned at 1.0 leaves the
// collapse budget 12x too large, so the next collapse keeps a fraction of what
// the floor allows.
func TestEstimateFactorBand_RepresentsCountingErrorOfAnOrderOfMagnitude(t *testing.T) {
	st := NewSawtoothTrigger(24*time.Hour, 800000, 640000)

	sawtoothEstimateSample(st, sawtoothEstimateThread, 830000, 67428, true)

	got := st.estimateFactorFor(sawtoothEstimateThread)
	if got > 0.09 || got < 0.07 {
		t.Fatalf("estimateFactor = %.4f after a sample of 67428/830000, want about 0.081: a real counting error of one order of magnitude must be representable, not discarded", got)
	}
}

// TestSawtoothEstimateBand_BoundsTheStepPerSample restores the property the
// narrow band used to provide and the ClearSentEstimate comment still claims:
// one sample cannot move the factor across the whole band. The sample slot is
// per thread, so two overlapping requests (parallel subagents share a thread id)
// can pair one estimate with the other response.
func TestSawtoothEstimateBand_BoundsTheStepPerSample(t *testing.T) {
	st := NewSawtoothTrigger(24*time.Hour, 800000, 640000)

	// The thread believes its count runs 20x above the API; one response says the
	// opposite. The EMA alone would jump to 2.03, i.e. 40x the previous value.
	st.estimateFactor[sawtoothEstimateThread] = 0.05
	sawtoothEstimateSample(st, sawtoothEstimateThread, 1000, 4000, false)

	if got := st.estimateFactorFor(sawtoothEstimateThread); got > 0.16 {
		t.Fatalf("estimateFactor = %.3f after one sample from 0.05, want at most 0.15 (a 3x step): a single mispaired sample must stay a transient", got)
	}
}

// TestEstimateFactorBand_StillRejectsNonSamples keeps the guard the band exists
// for: a response that cannot describe our counting error (cache-only usage,
// foreign payload, wrong unit) must leave the factor untouched.
func TestEstimateFactorBand_StillRejectsNonSamples(t *testing.T) {
	st := NewSawtoothTrigger(24*time.Hour, 800000, 640000)

	// ratio 5000: implausible for any payload we counted ourselves
	sawtoothEstimateSample(st, sawtoothEstimateThread, 1000, 5_000_000, false)
	if got := st.estimateFactorFor(sawtoothEstimateThread); got != 1 {
		t.Fatalf("estimateFactor = %.4f after a 5000x sample, want the untouched 1.0", got)
	}

	// ratio 0.0002: a cache-hit-only response reports almost nothing
	sawtoothEstimateSample(st, sawtoothEstimateThread, 5_000_000, 1000, false)
	if got := st.estimateFactorFor(sawtoothEstimateThread); got != 1 {
		t.Fatalf("estimateFactor = %.4f after a 0.0002x sample, want the untouched 1.0", got)
	}
}

// TestSawtoothExpiry_ComparesInMeasuredUnits is the loop repro. The frozen
// prefix is still the 12-message stump our estimator calls 830k; the API
// measured 67k for it one request ago. The prefix must not be declared expired
// on our own inflated count.
func TestSawtoothExpiry_ComparesInMeasuredUnits(t *testing.T) {
	s := los26aSawtoothServer(800000, nil)
	sawtoothEstimateSample(s.sawtoothTrigger, sawtoothEstimateThread, 830000, 67428, true)

	// 12 messages: our count says 830k, the API said 67428 + 13k overhead.
	if s.frozenPrefixExpired(1, "yesmem", sawtoothEstimateThread, "gd-flash", 80000, 830000, 0, 13000) {
		t.Fatal("frozen prefix declared expired although the API measured 67k for it one request ago and the threshold is 800k")
	}
}

// TestSawtoothExpiry_StillRebuildsWhenPayloadReallyGrows is the counter-check:
// without a measured sample the raw count is all we have, and a payload above
// the threshold must still be rebuilt.
func TestSawtoothExpiry_StillRebuildsWhenPayloadReallyGrows(t *testing.T) {
	s := los26aSawtoothServer(800000, nil)

	if !s.frozenPrefixExpired(1, "yesmem", sawtoothEstimateThread, "gd-flash", 80000, 830000, 0, 13000) {
		t.Fatal("frozen prefix kept although the combined payload (843k) exceeds the 800k threshold and no measurement exists")
	}

	// A measured sample must not keep a genuinely oversized prefix either: the
	// anchor corrects the unit, it does not disable the threshold.
	sawtoothEstimateSample(s.sawtoothTrigger, sawtoothEstimateThread, 830000, 965000, true)
	if !s.frozenPrefixExpired(2, "yesmem", sawtoothEstimateThread, "gd-flash", 80000, 830000, 130000, 13000) {
		t.Fatal("frozen prefix kept although the measured payload really is ~1.1M, above the 800k threshold")
	}
}

// TestCollapseBudget_AnchorsOnMeasuredSize is the arithmetic of the live case:
// with the measured factor the budget in our own units maps back to the floor in
// API units, which is what makes the collapse land near tokenFloor instead of at
// keep_recent.
func TestCollapseBudget_AnchorsOnMeasuredSize(t *testing.T) {
	s := los26aSawtoothServer(800000, nil)
	// factor 0.081 = the thread's own count runs 12x above the API.
	s.sawtoothTrigger.estimateFactor[sawtoothEstimateThread] = 0.081

	const floor, overhead = 400000, 13000
	budget := s.collapseContentBudget(sawtoothEstimateThread, floor, overhead)
	apiTokens := int(float64(budget)*0.081) + overhead

	if apiTokens < floor*9/10 || apiTokens > floor*11/10 {
		t.Fatalf("budget %d estimate-units map to %d API tokens, want ~%d: the collapsed payload must land near the floor", budget, apiTokens, floor)
	}
}

// TestFrozenPrefixRecountsTokensRestoredFromDisk covers the deploy seam the
// consequence review found: a prefix frozen by the previous estimator generation
// carries its count into the cold process (sawtooth.go loadFrozenFromDB). That
// count is then the numerator of every following calibration sample, so a 658k
// count for 12 short messages keeps the ratio pinned at ~0.1 and the collapse
// budget ten times too large — in units that are accurate again.
func TestFrozenPrefixRecountsTokensRestoredFromDisk(t *testing.T) {
	const thread = "opencode:ses_sawtooth_reload"

	stubs := []any{
		map[string]any{"role": "user", "content": longString(4000)},
		map[string]any{"role": "assistant", "content": longString(4000)},
		map[string]any{"role": "user", "content": longString(4000)},
	}
	// The prefix as the previous estimator generation counted it, then a cold
	// process that only knows what was persisted.
	warm := NewFrozenStubs()
	var saved string
	warm.SetPersistFunc(func(key, value string) { saved = value })
	warm.Store(thread, stubs, len(stubs), map[string]any{"role": "assistant", "content": "-"}, 658000, 900000)

	cold := NewFrozenStubs()
	cold.SetLoadFunc(func(key string) (string, bool) { return saved, saved != "" })

	s := los26aSawtoothServer(800000, nil)
	s.frozenStubs = cold

	current := append(append([]any{}, stubs...), map[string]any{"role": "assistant", "content": longString(400)})
	frozen := s.frozenStubFor(thread, current)
	if frozen == nil {
		t.Fatal("frozenStubFor = nil, want the prefix stored on disk")
	}
	// 3 x 4000 characters at 3.6 bytes per token, plus per-message overhead.
	if frozen.Tokens > 5000 {
		t.Fatalf("frozen prefix tokens = %d, want the 12-message stub recounted (~3300), not the 658000 persisted by the previous estimator generation: the stale count pins every following calibration sample", frozen.Tokens)
	}
}

// TestSawtoothEstimateBand_UpperBoundCoversMeasuredUndercount pins the top of the
// band to a documented measurement instead of an arbitrary value: text-only
// counting was measured at 46k estimated against 179k actual, so a genuine sample
// of that size must be representable.
func TestSawtoothEstimateBand_UpperBoundCoversMeasuredUndercount(t *testing.T) {
	st := NewSawtoothTrigger(24*time.Hour, 800000, 640000)

	sawtoothEstimateSample(st, sawtoothEstimateThread, 46000, 179000, false)
	got := st.estimateFactorFor(sawtoothEstimateThread)
	if got < 3.7 || got > 3.9 {
		t.Fatalf("estimateFactor = %.3f after a 179000/46000 sample, want about 3.89: a measured 3.9x undercount must be representable", got)
	}
}

package proxy

import (
	"fmt"
	"io"
	"log"
	"testing"
	"time"
)

// A response that was measured on a COLLAPSED payload carries the token count of
// the substituted prefix, not of the client's history. The stored pair is only
// valid while that substitution is still in effect: once the frozen prefix is
// gone (proxy restart, TTL, eviction) the next request ships the raw history, and
// an estimate of "lastActual + tail" describes a payload the model never sees.
//
// Measured 2026-11-15, session ses_e54dbdf52ffeTztOhY7ze3IFS2: 2042 messages went
// out uncollapsed (1,171,268 tokens against a 1,048,576 window) three requests in
// a row, because the estimate still said ~277k from a collapse two days earlier.
// Every retry repeated the same 400 and no new actual could ever correct it.
func TestEstimateAfterCollapsedResponseWithoutFrozenCountsTheWholeHistory(t *testing.T) {
	s := &Server{
		logger:      log.New(io.Discard, "", 0),
		frozenStubs: NewFrozenStubs(),
	}
	s.sawtoothTrigger = NewSawtoothTrigger(time.Hour, 800000, 400000)

	tid := "tid-collapse-gone"
	messages := historyOf(2000)

	// The earlier response was measured on a payload where 1949 messages had been
	// replaced by stubs: 51 messages, 277144 tokens.
	s.sawtoothTrigger.UpdateAfterResponse(tid, 277144, 51, true)

	got := s.estimateTotalTokens(tid, messages, 0)
	want := s.countMessageTokens(messages)

	if got != want {
		t.Fatalf("estimate = %d, want the full count %d: without a frozen prefix the stored total describes a payload that is not being sent", got, want)
	}
	// The guard has to change the answer, not merely agree by coincidence: the
	// pre-fix value was the measured total plus the tail.
	if tail := 277144 + s.countMessageTokens(messages[51:]); got == tail {
		t.Fatalf("estimate = %d: the collapsed total was reused as if the history still consisted of stubs", got)
	}
}

// The same stored pair, with the frozen prefix still in place: the substitution
// does happen, so the measured total stays the better estimate.
func TestEstimateAfterCollapsedResponseWithFrozenKeepsTheMeasuredTotal(t *testing.T) {
	s := &Server{
		logger:      log.New(io.Discard, "", 0),
		frozenStubs: NewFrozenStubs(),
	}
	s.sawtoothTrigger = NewSawtoothTrigger(time.Hour, 800000, 400000)

	tid := "tid-collapse-live"
	messages := historyOf(2000)

	s.frozenStubs.Store(tid, historyOf(51), 51, messages[50], 500, 500)
	s.sawtoothTrigger.UpdateAfterResponse(tid, 277144, 51, true)

	got := s.estimateTotalTokens(tid, messages, 0)
	want := 277144 + s.countMessageTokens(messages[51:])

	if got != want {
		t.Fatalf("estimate = %d, want %d: with the frozen prefix in place the measured total plus the tail is the right estimate", got, want)
	}
}

// A response measured on an untouched payload needs no such guard: its total
// describes the whole history the client sent, so the tail arithmetic holds even
// without frozen stubs.
func TestEstimateAfterUncollapsedResponseUsesTheTail(t *testing.T) {
	s := &Server{
		logger:      log.New(io.Discard, "", 0),
		frozenStubs: NewFrozenStubs(),
	}
	s.sawtoothTrigger = NewSawtoothTrigger(time.Hour, 800000, 400000)

	tid := "tid-plain"
	messages := historyOf(2000)
	s.sawtoothTrigger.UpdateAfterResponse(tid, 400000, 1500, false)

	got := s.estimateTotalTokens(tid, messages, 0)
	want := 400000 + s.countMessageTokens(messages[1500:])

	if got != want {
		t.Fatalf("estimate = %d, want %d", got, want)
	}
}

// State that outlived its thread is no longer a measurement of the payload a
// resumed request sends: the estimate must count the history instead of extending
// a total from another era. The count itself still feeds the pause trigger, so it
// stays — what changes is how much weight the estimate gives it.
func TestStaleSawtoothStateIsNotUsedAsATotal(t *testing.T) {
	st := NewSawtoothTrigger(time.Hour, 800000, 400000)
	st.SetLoadFunc(func(key string) (string, bool) {
		if key != "sawtooth:stale" {
			t.Fatalf("unexpected key %q", key)
		}
		return fmt.Sprintf(`{"tokens":277144,"msg_count":51,"ts":%d}`, time.Now().Add(-3*sawtoothStateTTL).Unix()), true
	})

	if !st.GetLastCollapsed("stale") {
		t.Fatal("a state older than the TTL must be marked as not describing the current payload")
	}
	if got := st.GetLastTokens("stale"); got != 277144 {
		t.Fatalf("GetLastTokens = %d, want 277144: the count still drives the pause trigger", got)
	}

	s := &Server{logger: log.New(io.Discard, "", 0), frozenStubs: NewFrozenStubs(), sawtoothTrigger: st}
	messages := historyOf(2000)
	if got, want := s.estimateTotalTokens("stale", messages, 0), s.countMessageTokens(messages); got != want {
		t.Fatalf("estimate = %d, want the full count %d: a total from a previous era must not be extended with a tail", got, want)
	}
}

// Within the TTL the state is still the best information available, so the
// measurement is trusted and the tail arithmetic holds.
func TestLoadRestoresSawtoothStateWithinTTL(t *testing.T) {
	st := NewSawtoothTrigger(time.Hour, 800000, 400000)
	st.SetLoadFunc(func(string) (string, bool) {
		return fmt.Sprintf(`{"tokens":277144,"msg_count":51,"ts":%d}`, time.Now().Add(-10*time.Minute).Unix()), true
	})

	if got := st.GetLastTokens("fresh"); got != 277144 {
		t.Fatalf("GetLastTokens = %d, want 277144", got)
	}
	if got := st.GetLastMessageCount("fresh"); got != 51 {
		t.Fatalf("GetLastMessageCount = %d, want 51", got)
	}
	if st.GetLastCollapsed("fresh") {
		t.Fatal("a recent state describes the payload it measured: it must not be flagged")
	}
}

// historyOf builds n messages of comparable size, so a per-message token count is
// meaningful and the difference between "full history" and "tail" is unmistakable.
func historyOf(n int) []any {
	out := make([]any, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, map[string]any{
			"role":    "user",
			"content": fmt.Sprintf("message %d: a line of text long enough to carry a measurable token count", i),
		})
	}
	return out
}

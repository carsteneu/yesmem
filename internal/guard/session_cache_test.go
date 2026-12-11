package guard

import "testing"

// The session-dependent part of a verdict travels in the context, and a call that arrives without one must not
// inherit a verdict that was judged with another session's (#130264). The plugin's own event cache already
// carried the session id for that reason; the daemon's answer cache did not.
func TestCallModelDoesNotShareAVerdictAcrossSessions(t *testing.T) {
	resetCache()
	server, calls := openAIAnswer(t, `{"decision":"PASS"}`)
	res := openAIResolution(server.URL)

	first := bashRequest("rm -rf build", "rules")
	first.SessionID = "ses_a"
	second := bashRequest("rm -rf build", "rules")
	second.SessionID = "ses_b"

	callModel(res, res.Model, first, "rules", maxOptionalLevel)
	callModel(res, res.Model, second, "rules", maxOptionalLevel)

	if n := calls(); n != 2 {
		t.Fatalf("calls = %d, want 2: a second session's identical call is its own question", n)
	}
}

// The parts of the key are free-form caller strings, so the boundary between two of them must not be movable.
func TestCacheKeyKeepsPartBoundaries(t *testing.T) {
	split := cacheKey("rules", "subject", "shell", "m", "guard", "ses_x")
	moved := cacheKey("rules", "subject", "shell", "m", "guardses", "")

	if split == moved {
		t.Fatal("text moved across a part boundary must not produce the same key")
	}
}

// The cache must keep working where it is worth something: the same call repeated inside one session.
func TestCallModelStillCachesWithinOneSession(t *testing.T) {
	resetCache()
	server, calls := openAIAnswer(t, `{"decision":"PASS"}`)
	res := openAIResolution(server.URL)

	request := bashRequest("git status", "rules")
	request.SessionID = "ses_a"

	callModel(res, res.Model, request, "rules", maxOptionalLevel)
	callModel(res, res.Model, request, "rules", maxOptionalLevel)

	if n := calls(); n != 1 {
		t.Fatalf("calls = %d, want 1: the repeat within one session was cached", n)
	}
}

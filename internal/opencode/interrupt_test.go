package opencode

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TestInterruptSession_PostsToTheSessionAndReportsTheResult: the stop path asks
// the service to stop the session's execution (operation session.interrupt) and
// needs the service's own answer, not an assumption.
func TestInterruptSession_PostsToTheSessionAndReportsTheResult(t *testing.T) {
	var method, path, query string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		method, path, query = r.Method, r.URL.Path, r.URL.RawQuery
		json.NewEncoder(w).Encode(map[string]any{"interrupted": true})
	}))
	defer srv.Close()

	interrupted, err := testClient(srv).InterruptSession(context.Background(), "ses_interrupt")
	if err != nil {
		t.Fatalf("InterruptSession: %v", err)
	}
	if !interrupted {
		t.Error("interrupted = false, want true from the service answer")
	}
	if method != http.MethodPost {
		t.Errorf("method = %q, want POST", method)
	}
	if path != "/api/session/ses_interrupt/interrupt" {
		t.Errorf("path = %q, want /api/session/ses_interrupt/interrupt", path)
	}
	// resume=true re-promotes steering input and wakes the session again
	// (packages/core/src/session/execution.ts:188-201). A stop must not ask for
	// that, so the parameter travels absent.
	if strings.Contains(query, "resume") {
		t.Errorf("query = %q, want no resume parameter on a stop", query)
	}
}

// TestInterruptSession_AnIdleSessionIsNotAnError: the service answers
// interrupted=false when no execution is active (run-coordinator.go:18-24). That
// is a successful call and the caller must read it as "nothing was running",
// not as a failure.
func TestInterruptSession_AnIdleSessionIsNotAnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"interrupted": false})
	}))
	defer srv.Close()

	interrupted, err := testClient(srv).InterruptSession(context.Background(), "ses_idle")
	if err != nil {
		t.Fatalf("InterruptSession: %v", err)
	}
	if interrupted {
		t.Error("interrupted = true, want false for an idle session")
	}
}

// TestInterruptSession_SurfacesAServiceError: a stop that cannot reach the
// service must be able to say so. The daemon reports the text and still ends the
// process, so the error has to survive as an error.
func TestInterruptSession_SurfacesAServiceError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]any{"message": "boom"})
	}))
	defer srv.Close()

	interrupted, err := testClient(srv).InterruptSession(context.Background(), "ses_broken")
	if err == nil {
		t.Fatal("InterruptSession returned no error for status 500")
	}
	if interrupted {
		t.Error("interrupted = true although the service refused with 500")
	}
	if Rejected(err) {
		t.Errorf("Rejected(err) = true for a 500; a server failure proves nothing about whether the interrupt landed: %v", err)
	}
}

// TestInterruptSession_RejectsAnEmptySessionID: the daemon must never spend a
// request on an empty id — the URL would address the session collection.
func TestInterruptSession_RejectsAnEmptySessionID(t *testing.T) {
	called := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		if !checkAuth(w, r) {
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"interrupted": true})
	}))
	defer srv.Close()

	if _, err := testClient(srv).InterruptSession(context.Background(), ""); err == nil {
		t.Fatal("InterruptSession accepted an empty session id")
	}
	if called {
		t.Error("InterruptSession sent a request for an empty session id")
	}
}

// TestInterruptSession_RejectsAResponseWithoutTheInterruptedField: a service
// that answers in another envelope (or a future shape) must not be read as
// "nothing was running" — that is a claim, and the field is the only thing that
// can support it.
func TestInterruptSession_RejectsAResponseWithoutTheInterruptedField(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"interrupted": true}})
	}))
	defer srv.Close()

	interrupted, err := testClient(srv).InterruptSession(context.Background(), "ses_envelope")
	if err == nil {
		t.Fatal("InterruptSession accepted a response without the interrupted field")
	}
	if interrupted {
		t.Error("interrupted = true for a response the client could not read")
	}
}

// TestChildSessions_AsksTheServiceByParentID: the interrupt is per session and
// the service does not cascade (packages/core/src/tool/plugin/session-interrupt.ts:28-35
// walks the children itself), so the daemon has to ask for them.
func TestChildSessions_AsksTheServiceByParentID(t *testing.T) {
	var gotParent, gotLimit string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		if r.URL.Path != "/api/session" {
			http.NotFound(w, r)
			return
		}
		gotParent = r.URL.Query().Get("parentID")
		gotLimit = r.URL.Query().Get("limit")
		json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{
			{"id": "ses_child_1", "parentID": "ses_parent", "location": map[string]any{"directory": "/w"}},
			{"id": "ses_child_2", "parentID": "ses_parent", "location": map[string]any{"directory": "/w"}},
		}})
	}))
	defer srv.Close()

	children, err := testClient(srv).ChildSessions(context.Background(), "ses_parent", 1000)
	if err != nil {
		t.Fatalf("ChildSessions: %v", err)
	}
	if gotParent != "ses_parent" {
		t.Errorf("parentID query = %q, want ses_parent", gotParent)
	}
	if gotLimit != "1000" {
		t.Errorf("limit query = %q, want 1000", gotLimit)
	}
	if len(children) != 2 {
		t.Fatalf("len(children) = %d, want 2: %+v", len(children), children)
	}
	if children[0].ID != "ses_child_1" || children[1].ParentID != "ses_parent" {
		t.Errorf("children = %+v, want the two rows with their parent link", children)
	}
}

// TestInterruptSession_RejectsASessionIDThatIsAPath: the id becomes a path
// segment of a state-changing URL. url.PathEscape leaves "." unreserved, so an
// id like ".." would move the request to another route instead of the session.
// The client refuses it before the request is built.
func TestInterruptSession_RejectsASessionIDThatIsAPath(t *testing.T) {
	called := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		if !checkAuth(w, r) {
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"interrupted": true})
	}))
	defer srv.Close()

	for _, id := range []string{"..", ".", "../..", "ses_a/../..", "ses_a?x=1", "ses_a\\b", "ses_a b"} {
		interrupted, err := testClient(srv).InterruptSession(context.Background(), id)
		if err == nil {
			t.Errorf("InterruptSession(%q) accepted a session id that is not a plain id", id)
		}
		if interrupted {
			t.Errorf("InterruptSession(%q) reported an interrupt it never requested", id)
		}
	}
	// The same shape reaches a read through ChildSessions; it is refused there too.
	if _, err := testClient(srv).ChildSessions(context.Background(), "../..", 10); err == nil {
		t.Error("ChildSessions accepted a parent id that is a path")
	}
	if called {
		t.Error("a request was sent for a session id that is not a plain id")
	}
}

// TestAssistantActivitySince_CountsAbortedTurnsSeparately: an interrupt settles
// the running turn as failed with error.type "aborted" (step.ts:67,280 ->
// message-updater.ts:287-290). That settlement is the interrupt's own aftermath,
// not work that continued, so it must not read as activity unless the caller
// wants it.
func TestAssistantActivitySince_CountsAbortedTurnsSeparately(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		now := time.Now().UnixMilli()
		json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{
			{"id": "m_aborted", "type": "assistant", "time": map[string]any{"created": now - 1000, "completed": now},
				"error": map[string]any{"type": "aborted", "message": "Step interrupted"}},
			{"id": "m_real", "type": "assistant", "time": map[string]any{"created": now - 3000, "completed": now - 2000}},
		}})
	}))
	defer srv.Close()

	act, err := testClient(srv).AssistantActivitySince(context.Background(), "ses_aborted", time.Now().Add(-time.Minute))
	if err != nil {
		t.Fatalf("AssistantActivitySince: %v", err)
	}
	if act.Since != 2 {
		t.Errorf("Since = %d, want 2 settled turns in the window", act.Since)
	}
	if act.Aborted != 1 {
		t.Errorf("Aborted = %d, want 1 (the aborted settlement only)", act.Aborted)
	}
}

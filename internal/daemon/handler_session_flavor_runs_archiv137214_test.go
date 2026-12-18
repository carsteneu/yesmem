package daemon

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/carsteneu/yesmem/internal/models"
)

// TestHandleGetSessionFlavorsForSessionPreservesABAArchiv137214 proves the
// handler passes the session's phase prose through unchanged: a flavor that
// returns after a different one (A-B-A) keeps both occurrences.
func TestHandleGetSessionFlavorsForSessionPreservesABAArchiv137214(t *testing.T) {
	h, s := mustHandler(t)
	now := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
	for _, tc := range []struct {
		flavor, content string
		at              time.Time
	}{
		{"Phase A", "a1", now},
		{"Phase B", "b1", now.Add(time.Minute)},
		{"Phase A", "a2", now.Add(2 * time.Minute)},
	} {
		s.InsertLearning(&models.Learning{
			SessionID: "ses_archiv137214", Category: "gotcha", Content: tc.content,
			CreatedAt: tc.at, ModelUsed: "haiku", SessionFlavor: tc.flavor,
		})
	}

	resp := h.handleGetSessionFlavorsForSession(map[string]any{"session_id": "ses_archiv137214"})
	if resp.Error != "" {
		t.Fatalf("error: %s", resp.Error)
	}
	var flavors []map[string]any
	if err := json.Unmarshal(resp.Result, &flavors); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	want := []string{"Phase A", "Phase B", "Phase A"}
	if len(flavors) != len(want) {
		t.Fatalf("flavors: got %v, want %v", flavors, want)
	}
	for i := range want {
		if flavors[i]["session_flavor"] != want[i] {
			t.Errorf("flavor[%d] = %v, want %q", i, flavors[i]["session_flavor"], want[i])
		}
	}
}

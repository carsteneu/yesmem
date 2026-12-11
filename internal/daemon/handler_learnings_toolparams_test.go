package daemon

import (
	"encoding/json"
	"testing"

	"github.com/carsteneu/yesmem/internal/models"
)

// A learning stored by extraction carries the annotated content and a hash over
// it. remember() then has to recognise the same text: the exact hash matches only
// if remember compares the annotated form, otherwise the shorter raw text fails
// the Phase-1 size guard and a duplicate row is written.
func TestHandleRememberDeduplicatesAgainstAnnotatedLearning(t *testing.T) {
	h, s := mustHandler(t)

	const raw = "old_string fehlte"
	if _, err := s.InsertLearning(&models.Learning{
		Category: "gotcha",
		Content:  raw,
		Project:  "yesmem",
		Source:   "test",
	}); err != nil {
		t.Fatalf("seed learning: %v", err)
	}

	resp := h.Handle(Request{
		Method: "remember",
		Params: map[string]any{
			"text":     raw,
			"category": "gotcha",
			"project":  "yesmem",
		},
	})
	if resp.Error != "" {
		t.Fatalf("unexpected error: %s", resp.Error)
	}

	var result map[string]any
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if deduped, _ := result["deduplicated"].(bool); !deduped {
		t.Fatalf("response = %v, want the text recognised as already stored", result)
	}

	active, err := s.GetActiveLearnings("gotcha", "yesmem", "", "", 0)
	if err != nil {
		t.Fatalf("GetActiveLearnings: %v", err)
	}
	if len(active) != 1 {
		t.Errorf("active learnings = %d, want 1 (no duplicate row)", len(active))
	}
}

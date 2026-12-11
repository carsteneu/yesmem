package extraction

import (
	"testing"

	"github.com/carsteneu/yesmem/internal/models"
)

// The stored row carries the annotated content and a hash over it. The incoming
// text is raw, so the exact-hash gate only hits if the comparison runs on the
// stored form — otherwise it falls through to the fuzzy phases, which is both
// slower and weaker than the gate it replaces.
func TestCheckPreAdmission_ExactDuplicateOfAnnotatedLearning(t *testing.T) {
	store := mustOpenStore(t)
	insertTestLearningFTS(store, "old_string fehlte", "gotcha")

	result := CheckPreAdmission(store, &models.Learning{
		Content:  "old_string fehlte",
		Category: "gotcha", Project: "testproj",
	})
	if result.Action != PreAdmissionSkip {
		t.Fatalf("expected Skip, got %v", result.Action)
	}
	if result.Reason != "exact duplicate" {
		t.Errorf("reason = %q, want %q (the exact-hash gate must hit)", result.Reason, "exact duplicate")
	}
}

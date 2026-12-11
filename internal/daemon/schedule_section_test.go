package daemon

import (
	"encoding/json"
	"testing"
)

// The scheduler API has to accept the section at creation and hand it back:
// it is set once, from the caller that knows which scratchpad section the job
// feeds, and never derived from the prompt text afterwards.
func TestScheduleCreate_KeepsTheSection(t *testing.T) {
	h, _ := mustHandler(t)
	h.scheduler = newScheduler(nil, func(_ ScheduledJob) {})

	resp := h.handleSchedule(map[string]any{
		"action": "create", "name": "section-job", "prompt": "continue",
		"interval_seconds": float64(900), "mode": "agent", "section": "sched-wake-pulse",
	})
	if resp.Error != "" {
		t.Fatalf("create: %s", resp.Error)
	}

	list := h.handleSchedule(map[string]any{"action": "list"})
	if list.Error != "" {
		t.Fatalf("list: %s", list.Error)
	}
	var out struct {
		Jobs []map[string]any `json:"jobs"`
	}
	if err := json.Unmarshal([]byte(list.Result), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	jobs := out.Jobs
	if len(jobs) != 1 {
		t.Fatalf("want 1 job, got %d", len(jobs))
	}
	if got, _ := jobs[0]["section"].(string); got != "sched-wake-pulse" {
		t.Fatalf("section = %q, want %q", got, "sched-wake-pulse")
	}
}

package proxy

import (
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
)

func TestArchiv137214RequestBudgetIncludesSkillsAndRules(t *testing.T) {
	t.Run("classic", func(t *testing.T) { checkArchiveRequestBudget(t, false, 1500) })
	t.Run("sawtooth", func(t *testing.T) { checkArchiveRequestBudget(t, true, 1500) })
	t.Run("classic-large", func(t *testing.T) { checkArchiveRequestBudget(t, false, 4500) })
	t.Run("sawtooth-large", func(t *testing.T) { checkArchiveRequestBudget(t, true, 4500) })
}

func checkArchiveRequestBudget(t *testing.T, sawtooth bool, repeats int) {
	const thread = "synthetic-thread"
	const overhead = 2000
	var skillCalls, ruleCalls atomic.Int32
	s := fakeDaemon(t, func(method string, params map[string]any) string {
		switch method {
		case "get_skill_content":
			skillCalls.Add(1)
			return `{"content":"skill-marker ` + strings.Repeat("skill ", repeats) + `"}`
		case "get_rules_block":
			ruleCalls.Add(1)
			return `{"exists":true,"content":"rule-marker ` + strings.Repeat("rule ", repeats) + `"}`
		}
		return `[]`
	})
	s.cfg.TokenThreshold = archivFloor + 10000
	s.cfg.TokenMinimumThreshold = archivFloor
	s.cfg.FeatureDefaults = los33Gates("rules_reminder", true)
	s.cfg.SawtoothEnabled = sawtooth
	s.skillTracker = newSkillHintTracker()
	s.observeSkillRound([]any{archivUser("start"), archivAnthropicSkillMsg("first", "archiv-alpha")}, thread)
	msgs := archivBuildHistory(5000)
	req := map[string]any{"model": "synthetic", "messages": msgs}
	s.runStubCycle(msgs, req, 1, 1, "test", t.TempDir(), thread, overhead, s.countMessageTokens(msgs)+overhead, "", false)
	out := req["messages"].([]any)
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	for _, marker := range []string{"[Archiv:", "skill-marker", "rule-marker"} {
		if got := strings.Count(string(raw), marker); got != 1 {
			t.Errorf("%s count=%d, want 1", marker, got)
		}
	}
	if skillCalls.Load() != 1 || ruleCalls.Load() != 1 {
		t.Errorf("skill calls=%d, rule calls=%d, want one each", skillCalls.Load(), ruleCalls.Load())
	}
	total := s.countMessageTokens(out) + overhead
	t.Logf("messages=%d bytes=%d proxy=%d stage=%d", len(out), len(raw), total, archivTotalTokens(out)+overhead)
	if total > archivFloor {
		t.Errorf("outgoing estimate=%d including overhead, target=%d", total, archivFloor)
	}
}

func TestArchiv137214SessionRunsSurviveProjectOverlap(t *testing.T) {
	const thread = "synthetic-thread"
	s := fakeDaemon(t, func(method string, params map[string]any) string {
		switch method {
		case "get_session_flavors_since":
			return `[{"session_id":"synthetic-thread","session_flavor":"phase-alpha","created_at":"2026-03-01T10:00:00Z"},{"session_id":"other","session_flavor":"foreign-phase","created_at":"2026-03-01T10:01:00Z"}]`
		case "get_session_flavors_for_session":
			return `[{"session_id":"synthetic-thread","session_flavor":"phase-alpha","created_at":"2026-03-01T10:00:00Z"},{"session_id":"synthetic-thread","session_flavor":"phase-beta","created_at":"2026-03-01T10:01:00Z"},{"session_id":"synthetic-thread","session_flavor":"phase-alpha","created_at":"2026-03-01T10:02:00Z"}]`
		}
		return `[]`
	})
	s.cfg.TokenThreshold = archivStubThreshold
	s.cfg.TokenMinimumThreshold = archivFloor
	msgs := archivBuildHistory(5000)
	req := map[string]any{"model": "synthetic", "messages": msgs}
	s.runStubCycle(msgs, req, 1, 1, "test", t.TempDir(), thread, 0, archivTotalTokens(msgs), "", false)
	raw, err := json.Marshal(req["messages"])
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if !strings.Contains(text, "[Archiv:") {
		t.Fatal("no collapse")
	}
	a, b := strings.Count(text, "phase-alpha"), strings.Count(text, "phase-beta")
	if a != 2 || b != 1 || strings.Index(text, "phase-alpha") > strings.Index(text, "phase-beta") || strings.LastIndex(text, "phase-alpha") < strings.Index(text, "phase-beta") || strings.Contains(text, "foreign-phase") {
		t.Fatalf("want A–B–A only; A=%d B=%d foreign=%t", a, b, strings.Contains(text, "foreign-phase"))
	}
}

// Review finding 1: opencode sends tool_calls with function name "skill" and
// arguments {"name": ...}; translateOpenAIToAnthropic turns that into a
// tool_use block with name "skill" and input {"name": ...}. The activation
// must count on that translated shape too, or every opencode skill is
// invisible before the collapse.
func TestArchiv137214TranslatedOpenAISkillCallCounts(t *testing.T) {
	msgs := []any{
		map[string]any{"role": "user", "content": "go"},
		map[string]any{"role": "assistant", "content": []any{
			map[string]any{"type": "tool_use", "id": "x", "name": "skill", "input": map[string]any{"name": "test-driven-development"}},
		}},
	}
	acts, _ := deriveSkillActivations(msgs)
	if len(acts) != 1 || acts[0].Name != "test-driven-development" {
		t.Fatalf("translated opencode skill call not derived: %+v", acts)
	}
}

// Review finding 2: storage returns the stored session_id verbatim, so a
// flavor may be stored as the bare ses_ id while the thread id carries the
// agent prefix (opencode:ses_...). The session filter must match both forms.
func TestArchiv137214SessionFlavorsMatchStoredBareID(t *testing.T) {
	flavors := []ArchiveSessionFlavor{
		{Flavor: "phase-a", SessionID: "ses_archiv137214forms"},
		{Flavor: "phase-b", SessionID: "opencode:ses_archiv137214forms"},
		{Flavor: "foreign", SessionID: "ses_other"},
	}
	got := selectCurrentSessionFlavors(flavors, []string{"opencode:ses_archiv137214forms"})
	if len(got) != 2 {
		t.Fatalf("want both stored forms of the session, got %d: %+v", len(got), got)
	}
}

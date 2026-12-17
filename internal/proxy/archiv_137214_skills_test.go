package proxy

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
)

// A3 (#137214) — GREEN contract. One stable seam does the observing:
//
//	s.observeSkillRound(messages []any, threadID string)
//
// Rounds are positions in the full history: the Nth user message starts
// round N, tool-result rounds included. An explicit Skill activation at
// position p carries round = user-messages-before-p. Identical retry /
// rescan derives the same position and therefore neither advances nor
// refreshes; nothing is remembered per call id, so nothing resurrects
// after pruning. Selection: top-3 by derived activation round (name
// ascending on ties) inside the last 100 rounds, before any RPC, deduped
// against blocks already present. The later syncSkillActivations reuses
// the same derivation idempotently (loads only newly active names, no
// re-counting, no re-injection on reactivation).

// --- fixtures (shared with archiv_137214_skills_age_test.go) ---

func archivSkillsServer(t *testing.T, calls *int64) *Server {
	t.Helper()
	s := fakeDaemon(t, func(method string, params map[string]any) string {
		if method != "get_skill_content" {
			return "null"
		}
		atomic.AddInt64(calls, 1)
		name, _ := params["name"].(string)
		body, _ := json.Marshal(map[string]string{"content": "# " + name + "\nbody of " + name})
		return string(body)
	})
	s.skillTracker = newSkillHintTracker()
	return s
}

func archivAnthropicSkillMsg(callID, skill string) map[string]any {
	return map[string]any{
		"role": "assistant",
		"content": []any{
			map[string]any{"type": "tool_use", "id": callID, "name": "Skill",
				"input": map[string]any{"skill": skill}},
		},
	}
}

func archivOpenAISkillMsg(callID, skill string) map[string]any {
	return map[string]any{
		"role":    "assistant",
		"content": nil,
		"tool_calls": []any{
			map[string]any{"id": callID, "type": "function",
				"function": map[string]any{"name": "skill",
					"arguments": fmt.Sprintf(`{"name":%q}`, skill)}},
		},
	}
}

func archivBlockNames(blocks []skillBlock) []string {
	names := make([]string, len(blocks))
	for i, b := range blocks {
		names[i] = b.Name
	}
	return names
}

func archivNameSet(names []string) map[string]bool {
	set := make(map[string]bool, len(names))
	for _, n := range names {
		set[n] = true
	}
	return set
}

// archivUser is one user message (a round boundary), text or tool_result.
func archivUser(text string) map[string]any {
	return map[string]any{"role": "user", "content": text}
}

func archivToolResult(callID string) map[string]any {
	return map[string]any{"role": "user", "content": []any{
		map[string]any{"type": "tool_result", "tool_use_id": callID, "content": "ok"},
	}}
}

func archivAssistant(text string) map[string]any {
	return map[string]any{"role": "assistant", "content": text}
}

// archivHist appends one ordinary round (user -> assistant tool call ->
// tool_result) with a fresh read id; returns the extended history.
func archivHist(hist []any, n int) []any {
	return append(hist, archivAssistant(fmt.Sprintf("read %d", n)), archivToolResult(fmt.Sprintf("read_%d", n)))
}

// Five explicit activations in five distinct rounds (oldest alpha ->
// newest epsilon), each observed through the single seam. Selection must
// be the newest three, newest first, identical on every call, exactly
// 3 daemon RPCs per call.
func TestArchiv137214_TopThreeDeterministicBeforeRPC(t *testing.T) {
	var calls int64
	s := archivSkillsServer(t, &calls)
	const threadID = "ses_archiv137214_green_top3"
	proj := "/home/tester/memory/yesmem"

	var hist []any
	for i, name := range []string{"archiv-alpha", "archiv-beta", "archiv-gamma", "archiv-delta", "archiv-epsilon"} {
		hist = append(hist, archivUser("start "+name), archivAnthropicSkillMsg(fmt.Sprintf("tu_top3_%d", i), name))
		s.observeSkillRound(hist, threadID)
	}

	want := []string{"archiv-epsilon", "archiv-delta", "archiv-gamma"}
	for round := 0; round < 60; round++ {
		atomic.StoreInt64(&calls, 0)
		got := archivBlockNames(s.buildSkillBlocksForThread(proj, threadID))
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("round %d: selection = %v, want %v", round, got, want)
		}
		if n := atomic.LoadInt64(&calls); n != 3 {
			t.Fatalf("round %d: get_skill_content RPCs = %d, want 3", round, n)
		}
	}
}

// Equal derived round -> name ascending (both wire shapes in one round).
func TestArchiv137214_TieBreakByNameAcrossProviderShapes(t *testing.T) {
	var calls int64
	s := archivSkillsServer(t, &calls)
	const threadID = "ses_archiv137214_green_tie"
	proj := "/home/tester/memory/yesmem"

	hist := []any{
		archivUser("go"),
		archivOpenAISkillMsg("call_tie_b", "archiv-beta"),
		archivAnthropicSkillMsg("tu_tie_a", "archiv-alpha"),
		archivOpenAISkillMsg("call_tie_c", "archiv-gamma"),
	}
	s.observeSkillRound(hist, threadID)

	want := []string{"archiv-alpha", "archiv-beta", "archiv-gamma"}
	got := archivBlockNames(s.buildSkillBlocksForThread(proj, threadID))
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("selection = %v, want %v (same round -> name ascending)", got, want)
	}
}

// Dedupe before RPC: a skill whose block is already present in the kept
// tail is excluded from selection AND loading; injected text holds it once.
func TestArchiv137214_DedupeBeforeRPC(t *testing.T) {
	var calls int64
	s := archivSkillsServer(t, &calls)
	const threadID = "ses_archiv137214_green_dedupe"
	proj := "/home/tester/memory/yesmem"

	hist := []any{
		archivUser("one"), archivAnthropicSkillMsg("tu_dedupe_1", "archiv-alpha"),
		archivUser("two"), archivAnthropicSkillMsg("tu_dedupe_2", "archiv-beta"),
	}
	s.observeSkillRound(hist, threadID)

	present := buildSkillInjectionBlock("archiv-beta", "# archiv-beta\nbody of archiv-beta")
	msgs := []any{
		map[string]any{"role": "system", "content": "system prompt"},
		map[string]any{"role": "user", "content": "[Archiv: Messages 1-50 (50 msgs)]"},
		map[string]any{"role": "user", "content": present},
		map[string]any{"role": "assistant", "content": "Skills loaded."},
		map[string]any{"role": "user", "content": "next task"},
	}

	atomic.StoreInt64(&calls, 0)
	blocks := s.buildSkillBlocksForThreadEx(proj, threadID, s.skillTracker.skillTurn(threadID), detectExistingSkillBlocks(msgs))
	if n := atomic.LoadInt64(&calls); n != 1 {
		t.Fatalf("get_skill_content RPCs = %d, want 1 (beta deduped before loading)", n)
	}
	if got := archivBlockNames(blocks); fmt.Sprint(got) != "[archiv-alpha]" {
		t.Fatalf("blocks = %v, want [archiv-alpha]", got)
	}

	result := injectSkillsAfterArchive(msgs, blocks)
	text := ""
	for _, m := range result {
		if msg, ok := m.(map[string]any); ok {
			if c, ok := msg["content"].(string); ok {
				text += c
			}
		}
	}
	if n := strings.Count(text, "[skill:archiv-beta]"); n != 1 {
		t.Errorf("[skill:archiv-beta] openings = %d, want 1", n)
	}
}

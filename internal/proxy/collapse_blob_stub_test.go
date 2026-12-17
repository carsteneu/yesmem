package proxy

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"strings"
	"testing"
	"time"
)

const (
	blobTestBudget    = 50000
	blobTestKeep      = 10
	blobTestGiantIdx  = 160
	blobTestGiantRune = 400000
)

// blobEstimate mirrors the proxy's cheap estimator: 4 bytes per token.
func blobEstimate(text string) int { return len(text) / 4 }

// blobNormalMessage is one plain, unremarkable history message of ~480 tokens.
// The index marker makes it findable in the collapsed payload.
func blobNormalMessage(i int) any {
	role := "user"
	if i%2 == 1 {
		role = "assistant"
	}
	return map[string]any{
		"role":    role,
		"content": fmt.Sprintf("index-marker-%04d ", i) + strings.Repeat("p", 1900),
	}
}

// buildBlobHistory builds the reported live shape: a long history with exactly
// one block that alone exceeds the whole content budget, sitting in the younger
// third of the messages.
func buildBlobHistory() []any {
	const n = 200
	msgs := make([]any, n)
	msgs[0] = map[string]any{"role": "user", "content": "start"}
	for i := 1; i < n; i++ {
		msgs[i] = blobNormalMessage(i)
	}
	msgs[blobTestGiantIdx-1] = map[string]any{
		"role": "assistant",
		"content": []any{
			map[string]any{"type": "tool_use", "id": "toolu_blob", "name": "Bash",
				"input": map[string]any{"command": "cat huge.log"}},
		},
	}
	msgs[blobTestGiantIdx] = map[string]any{
		"role": "user",
		"content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": "toolu_blob",
				"content": strings.Repeat("x", blobTestGiantRune)},
		},
	}
	return msgs
}

// blobCollapse runs the production seam: the budget-based cutoff (which owns the
// oversized-block decision) followed by the collapse that builds the payload.
func blobCollapse(t *testing.T, msgs []any, threadID string) []any {
	t.Helper()
	s := &Server{
		cfg:    Config{KeepRecent: blobTestKeep, SawtoothEnabled: threadID != ""},
		logger: log.New(io.Discard, "", 0),
	}
	if threadID != "" {
		s.collapseBoundaries = newCollapseBoundaries()
	}
	cutoff, _ := s.collapseCutoffFor(threadID, msgs, blobTestBudget, blobEstimate)
	if cutoff <= 0 {
		t.Fatalf("expected a collapse cutoff, got %d", cutoff)
	}
	return CollapseOldMessages(msgs, msgs, cutoff, time.Time{}, time.Time{}, nil, nil)
}

func blobPayloadText(t *testing.T, msgs []any) string {
	t.Helper()
	data, err := json.Marshal(msgs)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	return string(data)
}

// TestBlobStub_OversizedBlockBecomesStubInPlace pins the fix for the deep cut:
// a single block larger than the whole content budget is replaced by the same
// stub form stubify uses, instead of being collapsed together with everything
// before it.
func TestBlobStub_OversizedBlockBecomesStubInPlace(t *testing.T) {
	msgs := buildBlobHistory()
	out := blobCollapse(t, msgs, "")

	payload := blobPayloadText(t, out)
	if strings.Contains(payload, strings.Repeat("x", 1000)) {
		t.Fatalf("the 400k-char tool_result reached the payload verbatim; want it stubbed")
	}

	giant, _ := msgs[blobTestGiantIdx].(map[string]any)
	blocks, _ := giant["content"].([]any)
	if len(blocks) == 0 {
		t.Fatalf("message %d has no content blocks after the stub", blobTestGiantIdx)
	}
	block, _ := blocks[0].(map[string]any)
	text, _ := block["text"].(string)
	if !strings.HasPrefix(text, "[tool result archived") {
		t.Fatalf("message %d content = %q, want the archived tool_result stub", blobTestGiantIdx, text)
	}
	if !strings.Contains(text, "deep_search(") {
		t.Fatalf("stub %q carries no deep_search hint", text)
	}

	// The tool_use half is stubbed with it: leaving it naked would make
	// validateToolPairs invent a tool_result on every request.
	partner, _ := msgs[blobTestGiantIdx-1].(map[string]any)
	partnerBlocks, _ := partner["content"].([]any)
	pb, _ := partnerBlocks[0].(map[string]any)
	partnerText, _ := pb["text"].(string)
	if !strings.HasPrefix(partnerText, "[→] Bash") {
		t.Fatalf("tool_use half = %q, want the tool_use stub", partnerText)
	}

	if repaired, n := validateToolPairs(out, nil); n != 0 {
		t.Fatalf("validateToolPairs repaired %d tool pair(s) after the stub; want 0", n)
	} else if strings.Contains(blobPayloadText(t, repaired), "synthesized tool_result") {
		t.Fatal("payload carries a synthesized tool_result; the stash should have kept the pair intact")
	}
}

// TestBlobStub_GiantToolUseStubsItsResult covers the other half of a pair: when
// the huge payload is the tool_use input itself, the result that follows it is
// stubbed with it so no orphan tool_result is left behind.
func TestBlobStub_GiantToolUseStubsItsResult(t *testing.T) {
	msgs := buildBlobHistory()
	msgs[blobTestGiantIdx-1] = map[string]any{
		"role": "assistant",
		"content": []any{
			map[string]any{"type": "tool_use", "id": "toolu_blob", "name": "Write",
				"input": map[string]any{"file_path": "/tmp/huge.txt",
					"content": strings.Repeat("y", blobTestGiantRune)}},
		},
	}
	msgs[blobTestGiantIdx] = map[string]any{
		"role": "user",
		"content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": "toolu_blob", "content": "written"},
		},
	}

	out := blobCollapse(t, msgs, "")
	payload := blobPayloadText(t, out)
	if strings.Contains(payload, strings.Repeat("y", 1000)) {
		t.Fatal("the 400k-char tool_use input reached the payload verbatim; want it stubbed")
	}

	result, _ := msgs[blobTestGiantIdx].(map[string]any)
	blocks, _ := result["content"].([]any)
	block, _ := blocks[0].(map[string]any)
	text, _ := block["text"].(string)
	if !strings.HasPrefix(text, "[tool result archived") {
		t.Fatalf("tool_result half = %q, want the archived stub", text)
	}

	if _, n := validateToolPairs(out, nil); n != 0 {
		t.Fatalf("validateToolPairs repaired %d tool pair(s); want the pair stubbed intact", n)
	}
}

// TestBlobStub_KeepsOlderHistoryUntilBudget pins the consequence of the stub:
// the budget is what decides the boundary, so the history before the oversized
// block survives instead of being archived wholesale.
func TestBlobStub_KeepsOlderHistoryUntilBudget(t *testing.T) {
	msgs := buildBlobHistory()
	out := blobCollapse(t, msgs, "")

	// Layout: protected entry (first order) + archive + kept messages.
	// The cutoff reserves entry-guide + archive-cap (#137214 A4), so the
	// kept tail is budget-minus-reserve by construction; the pinned
	// consequence is that history before the oversized block survives
	// (index-marker-0150 below), not a fixed kept count.
	kept := len(out) - ProtectedEntryEnd(out) - 1
	if kept < 80 {
		t.Fatalf("kept %d of 200 messages; want the budget (~%d tokens minus A4 reserve) to decide, not the oversized block",
			kept, blobTestBudget)
	}

	payload := blobPayloadText(t, out)
	if !strings.Contains(payload, "index-marker-0150") {
		t.Fatal("history from before the oversized block was archived away; want it kept up to the budget")
	}

	total := estimateTokensFromMessages(out, blobEstimate)
	if total > blobTestBudget*12/10 {
		t.Fatalf("collapsed payload = %d tokens, want at most 120%% of the %d-token budget", total, blobTestBudget)
	}
}

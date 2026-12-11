package proxy

import (
	"io"
	"log"
	"strings"
	"testing"
)

// TestBlobStub_StubThatStaysAboveBudgetIsNotApplied pins what protects the path:
// the stub embeds the deep_search hint, and the hint comes from the tool input, so
// a huge tool argument makes the stub as large as the block. Such a stub is never
// written — the message keeps the bytes the client sent, so the oversized rule
// still sees an oversized block and the archive keeps its record of it.
func TestBlobStub_StubThatStaysAboveBudgetIsNotApplied(t *testing.T) {
	msgs := buildBlobHistory()
	msgs[blobTestGiantIdx-1] = map[string]any{
		"role": "assistant",
		"content": []any{
			map[string]any{"type": "tool_use", "id": "toolu_blob", "name": "Read",
				"input": map[string]any{"file_path": "/tmp/" + strings.Repeat("p", blobTestGiantRune)}},
		},
	}
	before := blobPayloadText(t, msgs)

	if stubbed := stubOversizedBlocks(msgs, blobTestKeep, blobTestBudget, blobEstimate); stubbed != 0 {
		t.Fatalf("stubbed %d message(s), want 0: no stub here lands below the %d budget", stubbed, blobTestBudget)
	}
	if after := blobPayloadText(t, msgs); after != before {
		t.Fatal("a stub that cannot reach the budget still changed the payload; the oversized rule must see the original block")
	}
}

// TestBlobStub_ThinkingOnlyBlockKeepsContentNonEmpty pins the security finding
// that a thinking-only message loses every block to the stub: the API rejects an
// empty content array, so the stub has to leave a marker behind.
func TestBlobStub_ThinkingOnlyBlockKeepsContentNonEmpty(t *testing.T) {
	msgs := buildBlobHistory()
	msgs[blobTestGiantIdx-1] = map[string]any{
		"role": "assistant",
		"content": []any{
			map[string]any{"type": "thinking", "thinking": strings.Repeat("t", blobTestGiantRune)},
		},
	}
	msgs[blobTestGiantIdx] = blobNormalMessage(blobTestGiantIdx)

	stubOversizedBlocks(msgs, blobTestKeep, blobTestBudget, blobEstimate)

	msg, _ := msgs[blobTestGiantIdx-1].(map[string]any)
	if blocks, _ := msg["content"].([]any); len(blocks) == 0 {
		t.Fatal("stubbed message carries an empty content array; the API rejects it (400)")
	}
}

// TestBlobStub_StubOverridesHeldBoundary pins the cold review's finding: the hold
// only ever moves forward (it errs toward more collapse), so a boundary taken
// while the block was still exempt came back on the next request and the stub
// never reached the payload. A stub rewrites bytes in the region the hold exists
// to keep stable, which means its argument is gone with the bytes.
func TestBlobStub_StubOverridesHeldBoundary(t *testing.T) {
	s := &Server{
		cfg:                Config{KeepRecent: blobTestKeep, SawtoothEnabled: true},
		logger:             log.New(io.Discard, "", 0),
		collapseBoundaries: newCollapseBoundaries(),
	}

	// Request 1: the block is the current turn, so it is exempt from the stub and
	// counts in full. The boundary lands behind it and is held.
	first := buildBlobHistory()
	const giantAsTurn = 199
	first[giantAsTurn] = map[string]any{"role": "user", "content": strings.Repeat("q", blobTestGiantRune)}
	first[giantAsTurn-1] = blobNormalMessage(giantAsTurn - 1)
	held, isHeld := s.collapseCutoffFor("tid-blob-hold", first, blobTestBudget, blobEstimate)
	if held <= 0 || isHeld {
		t.Fatalf("first request = (%d, %v), want a fresh non-zero decision", held, isHeld)
	}

	// Request 2: the same thread, the same block, now history — the turn moved on.
	second := append([]any(nil), first...)
	second[giantAsTurn] = map[string]any{
		"role": "user",
		"content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": "toolu_blob",
				"content": strings.Repeat("x", blobTestGiantRune)},
		},
	}
	second[giantAsTurn-1] = map[string]any{
		"role": "assistant",
		"content": []any{
			map[string]any{"type": "tool_use", "id": "toolu_blob", "name": "Bash",
				"input": map[string]any{"command": "cat huge.log"}},
		},
	}
	second = append(second, map[string]any{"role": "assistant", "content": "working"},
		map[string]any{"role": "user", "content": "next"})

	got, _ := s.collapseCutoffFor("tid-blob-hold", second, blobTestBudget, blobEstimate)
	if got >= held {
		t.Fatalf("second request returned cutoff %d (held was %d): the held boundary outlived the stub, so the block is still cut away together with the history before it", got, held)
	}
}

// TestBlobStub_DecisionSurvivesBudgetDrift pins the consequence review's finding
// that the decision used to be taken before the walk: the budget is not content
// (it divides by the per-thread estimate factor, which spans 0.5–2.0), so a
// decision taken against it alone flipped between "stub and keep the history" and
// "discard everything before the block" for one and the same history. In the walk
// the block is stubbed whenever the budget keeps it, whatever the budget is —
// as long as it stays oversized, which is the threshold the rule names.
func TestBlobStub_DecisionSurvivesBudgetDrift(t *testing.T) {
	for _, budget := range []int{blobTestBudget, blobTestBudget * 7 / 5, blobTestBudget * 9 / 5} {
		msgs := buildBlobHistory()
		if stubbed := stubOversizedBlocks(msgs, blobTestKeep, budget, blobEstimate); stubbed == 0 {
			t.Fatalf("budget %d: the block was not stubbed, so the history before it is discarded instead of kept", budget)
		}
		msg, _ := msgs[blobTestGiantIdx].(map[string]any)
		blocks, _ := msg["content"].([]any)
		if block, _ := blocks[0].(map[string]any); block["type"] == "tool_result" {
			t.Fatalf("budget %d: the oversized block still carries its tool_result", budget)
		}
	}
}

// TestBlobStub_OldOversizedBlockStaysForTheArchive pins the consequence review's
// finding: CollapseOldMessages reads its stats from the same array it collapses,
// so a block rewritten before the boundary walk loses its record (Tools:,
// Commits:) in the archive. A block older than the boundary is therefore left
// exactly as the client sent it — which is also the only case where stubbing it
// would have changed nothing on the wire.
func TestBlobStub_OldOversizedBlockStaysForTheArchive(t *testing.T) {
	const oldGiantIdx = 20
	msgs := buildBlobHistory()
	// Reset the mid-history giant: this test is about a block the boundary leaves
	// behind, and it must be the only oversized block in the history.
	msgs[blobTestGiantIdx-1] = blobNormalMessage(blobTestGiantIdx - 1)
	msgs[blobTestGiantIdx] = blobNormalMessage(blobTestGiantIdx)
	msgs[oldGiantIdx-1] = map[string]any{
		"role": "assistant",
		"content": []any{
			map[string]any{"type": "tool_use", "id": "toolu_old", "name": "Bash",
				"input": map[string]any{"command": "git commit -m 'feat: the archived feature'"}},
		},
	}
	msgs[oldGiantIdx] = map[string]any{
		"role": "user",
		"content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": "toolu_old",
				"content": strings.Repeat("z", blobTestGiantRune)},
		},
	}
	before := blobPayloadText(t, msgs)

	if stubbed := stubOversizedBlocks(msgs, blobTestKeep, blobTestBudget, blobEstimate); stubbed != 0 {
		t.Fatalf("stubbed %d message(s), want 0: the block at %d is archived, and rewriting it strips the archive of its tool record", stubbed, oldGiantIdx)
	}
	if after := blobPayloadText(t, msgs); after != before {
		t.Fatal("a block below the boundary was rewritten; the archive stats lose it")
	}
}

// TestBlobStub_TwoIdenticalRequestsProduceIdenticalBytes pins the cache rule:
// the stub lands in the frozen prefix, so identical input may not produce
// different prompt bytes (#52206). A second pass over the same history must also
// find nothing left to stub — otherwise every request re-collapses.
func TestBlobStub_TwoIdenticalRequestsProduceIdenticalBytes(t *testing.T) {
	first := blobPayloadText(t, blobCollapse(t, buildBlobHistory(), "tid-blob"))
	second := blobPayloadText(t, blobCollapse(t, buildBlobHistory(), "tid-blob"))
	if first != second {
		t.Fatal("two identical requests produced different payload bytes; the frozen prefix would drift")
	}

	msgs := buildBlobHistory()
	blobCollapse(t, msgs, "tid-blob")
	if again := stubOversizedBlocks(msgs, blobTestKeep, blobTestBudget, blobEstimate); again != 0 {
		t.Fatalf("second stub pass stubbed %d message(s) again, want 0", again)
	}
}

// TestBlobStub_CurrentTurnPromptIsNotStubbed pins the exemption that survives the
// change: the user message the model is answering right now is not history, even
// when it alone exceeds the budget.
func TestBlobStub_CurrentTurnPromptIsNotStubbed(t *testing.T) {
	const n = 20
	msgs := make([]any, n)
	msgs[0] = map[string]any{"role": "user", "content": "start"}
	for i := 1; i < n-2; i++ {
		msgs[i] = blobNormalMessage(i)
	}
	promptIdx := n - 2
	msgs[promptIdx] = map[string]any{"role": "user", "content": strings.Repeat("q", blobTestGiantRune)}
	msgs[n-1] = map[string]any{"role": "assistant", "content": "working"}

	if got := stubOversizedBlocks(msgs, blobTestKeep, blobTestBudget, blobEstimate); got != 0 {
		t.Fatalf("stubbed %d message(s), want 0: the current turn's prompt was rewritten", got)
	}
	msg, _ := msgs[promptIdx].(map[string]any)
	text, _ := msg["content"].(string)
	if len(text) != blobTestGiantRune {
		t.Fatalf("current turn prompt length = %d, want it untouched at %d", len(text), blobTestGiantRune)
	}
}

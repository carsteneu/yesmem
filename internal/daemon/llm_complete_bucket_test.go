package daemon

import (
	"testing"

	"github.com/carsteneu/yesmem/internal/extraction"
)

// A chat reply must not share a budget with background work. Sharing extraction
// refused it once the extract day was spent (2026-12-07); sharing quality refused
// it again the next morning, after the narrative and profile runs had drawn the
// quality day down to $0.41. The chat bucket keeps its own money.
func TestLLMCompleteOpts_UsesTheChatBucketWhenItHasOne(t *testing.T) {
	extract := extraction.NewBudgetTracker(20)
	quality := extraction.NewBudgetTracker(10)
	chat := extraction.NewBudgetTracker(5)
	env := llmClientEnv{tracker: extract}

	o := llmCompleteOpts(env, "some/model", quality, chat)

	if o.gateBucket != "chat" {
		t.Fatalf("gate bucket = %q, want chat", o.gateBucket)
	}
	if o.tracker != chat {
		t.Fatal("the reply does not meter against the chat tracker")
	}
}

// Without a chat budget the quality bucket is the next best home, and the
// extraction tracker stays the last resort: an unmetered client is worse.
func TestLLMCompleteOpts_FallsBackToQualityThenExtraction(t *testing.T) {
	extract := extraction.NewBudgetTracker(20)
	quality := extraction.NewBudgetTracker(10)
	env := llmClientEnv{tracker: extract}

	withQuality := llmCompleteOpts(env, "some/model", quality, nil)
	if withQuality.gateBucket != "quality" || withQuality.tracker != quality {
		t.Fatalf("want the quality bucket, got %q with the wrong tracker", withQuality.gateBucket)
	}

	withoutQuality := llmCompleteOpts(env, "some/model", nil, nil)
	if withoutQuality.gateBucket != "extract" || withoutQuality.tracker != extract {
		t.Fatalf("want the extract fallback, got %q", withoutQuality.gateBucket)
	}
}

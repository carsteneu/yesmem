package proxy

import (
	"strings"
	"testing"
)

func TestGeminiParser_StreamUsageAccountsForCache(t *testing.T) {
	var p geminiParser
	usage := &UsageTracker{}

	p.ParseUsage(usage, []byte(`{"index":0,"event_type":"step.delta","delta":{"type":"text","text":"hi"}}`))
	if usage.Complete {
		t.Fatal("a text delta must not complete the interaction")
	}

	p.ParseUsage(usage, []byte(`{"event_type":"interaction.completed","interaction":{"id":"v1","status":"completed",`+
		`"usage":{"total_input_tokens":100,"total_output_tokens":20,"total_cached_tokens":80}}}`))

	if !usage.Complete {
		t.Error("interaction.completed must mark the usage complete")
	}
	if got := usage.TotalInputTokens(); got != 100 {
		t.Errorf("TotalInputTokens = %d, want 100 (cache counted once)", got)
	}
	if usage.CacheReadInputTokens != 80 {
		t.Errorf("CacheReadInputTokens = %d, want 80", usage.CacheReadInputTokens)
	}
	if usage.InputTokens != 20 {
		t.Errorf("InputTokens = %d, want 20 (uncached part)", usage.InputTokens)
	}
	if usage.OutputTokens != 20 {
		t.Errorf("OutputTokens = %d, want 20", usage.OutputTokens)
	}
}

func TestGeminiParser_NonStreamUsage(t *testing.T) {
	var p geminiParser
	usage := &UsageTracker{}
	p.ParseNonStreamUsage(usage, []byte(`{"id":"v1","status":"completed","usage":{"total_input_tokens":50,"total_output_tokens":7,"total_cached_tokens":0}}`))

	if !usage.Complete {
		t.Error("usage should be complete")
	}
	if usage.TotalInputTokens() != 50 || usage.OutputTokens != 7 {
		t.Errorf("usage = %+v", usage)
	}
}

func TestGeminiParser_AnnotationAccumulatesTextOnly(t *testing.T) {
	var p geminiParser
	var accum strings.Builder
	done := false

	p.ParseAnnotation([]byte(`{"event_type":"step.delta","delta":{"type":"text","text":"Hallo "}}`), &accum, &done, 120)
	p.ParseAnnotation([]byte(`{"event_type":"step.delta","delta":{"type":"thought_summary","content":{"type":"text","text":"secret"}}}`), &accum, &done, 120)
	p.ParseAnnotation([]byte(`{"event_type":"step.delta","delta":{"type":"text","text":"Welt"}}`), &accum, &done, 120)

	if accum.String() != "Hallo Welt" {
		t.Errorf("annotation = %q, want %q", accum.String(), "Hallo Welt")
	}
}

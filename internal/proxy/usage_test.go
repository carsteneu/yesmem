package proxy

import (
	"strings"
	"testing"
)

func TestParseSSEUsage_MessageStart(t *testing.T) {
	data := []byte(`{"type":"message_start","message":{"usage":{"input_tokens":85234}}}`)
	u := &UsageTracker{}
	u.ParseSSEEvent(data)

	if u.InputTokens != 85234 {
		t.Errorf("expected input_tokens=85234, got %d", u.InputTokens)
	}
	if u.TotalInputTokens() != 85234 {
		t.Errorf("expected total=85234, got %d", u.TotalInputTokens())
	}
}

func TestParseSSEUsage_MessageDelta(t *testing.T) {
	data := []byte(`{"type":"message_delta","usage":{"output_tokens":1523}}`)
	u := &UsageTracker{}
	u.ParseSSEEvent(data)

	if u.OutputTokens != 1523 {
		t.Errorf("expected output_tokens=1523, got %d", u.OutputTokens)
	}
}

func TestParseSSEUsage_WithCacheTokens(t *testing.T) {
	data := []byte(`{"type":"message_start","message":{"usage":{"input_tokens":3,"cache_creation_input_tokens":15000,"cache_read_input_tokens":20000}}}`)
	u := &UsageTracker{}
	u.ParseSSEEvent(data)

	if u.InputTokens != 3 {
		t.Errorf("expected input_tokens=3 (uncached only), got %d", u.InputTokens)
	}
	if u.CacheCreationInputTokens != 15000 {
		t.Errorf("expected cache_creation=15000, got %d", u.CacheCreationInputTokens)
	}
	if u.CacheReadInputTokens != 20000 {
		t.Errorf("expected cache_read=20000, got %d", u.CacheReadInputTokens)
	}
	if u.TotalInputTokens() != 35003 {
		t.Errorf("expected total=35003, got %d", u.TotalInputTokens())
	}
}

func TestParseSSEUsage_FullSequence(t *testing.T) {
	u := &UsageTracker{}
	u.ParseSSEEvent([]byte(`{"type":"message_start","message":{"usage":{"input_tokens":5000,"cache_read_input_tokens":45000}}}`))
	u.ParseSSEEvent([]byte(`{"type":"content_block_delta","delta":{"type":"text_delta","text":"hi"}}`))
	u.ParseSSEEvent([]byte(`{"type":"message_delta","usage":{"output_tokens":800}}`))
	u.ParseSSEEvent([]byte(`{"type":"message_stop"}`))

	if u.InputTokens != 5000 {
		t.Errorf("input_tokens: expected 5000, got %d", u.InputTokens)
	}
	if u.CacheReadInputTokens != 45000 {
		t.Errorf("cache_read: expected 45000, got %d", u.CacheReadInputTokens)
	}
	if u.TotalInputTokens() != 50000 {
		t.Errorf("total: expected 50000, got %d", u.TotalInputTokens())
	}
	if u.OutputTokens != 800 {
		t.Errorf("output_tokens: expected 800, got %d", u.OutputTokens)
	}
	if !u.Complete {
		t.Error("expected Complete=true after message_stop")
	}
	if u.CacheHitRate() != 90.0 {
		t.Errorf("expected 90%% cache hit rate, got %.1f%%", u.CacheHitRate())
	}
}

func TestParseSSEUsage_IgnoresGarbage(t *testing.T) {
	u := &UsageTracker{}
	u.ParseSSEEvent([]byte(`not json`))
	u.ParseSSEEvent([]byte(``))
	u.ParseSSEEvent([]byte(`{"type":"ping"}`))

	if u.InputTokens != 0 || u.OutputTokens != 0 {
		t.Error("garbage should not affect token counts")
	}
}

func TestUsageLogLine_WithCache(t *testing.T) {
	u := &UsageTracker{
		InputTokens:              5000,
		CacheCreationInputTokens: 15000,
		CacheReadInputTokens:     65000,
		OutputTokens:             1523,
		Complete:                 true,
	}
	line := u.LogLine(5, 23, 65000, "test-thread-123")
	if line == "" {
		t.Error("log line should not be empty")
	}
	if !strings.Contains(line, "in=85000") {
		t.Errorf("log line missing total input: %q", line)
	}
	if !strings.Contains(line, "cache:") {
		t.Errorf("log line missing cache breakdown: %q", line)
	}
	if !strings.Contains(line, "hit") {
		t.Errorf("log line missing hit rate: %q", line)
	}
	if !strings.Contains(line, "stubbed: 23") {
		t.Errorf("log line missing stub count: %q", line)
	}
}

func TestUsageLogLine_NoCache(t *testing.T) {
	u := &UsageTracker{
		InputTokens:  85234,
		OutputTokens: 1523,
		Complete:     true,
	}
	line := u.LogLine(5, 0, 0, "")
	if strings.Contains(line, "cache:") {
		t.Errorf("log line should not show cache when no caching: %q", line)
	}
}

func TestCacheHitRate(t *testing.T) {
	u := &UsageTracker{InputTokens: 0, CacheReadInputTokens: 0}
	if u.CacheHitRate() != 0 {
		t.Errorf("expected 0%% for empty, got %.1f%%", u.CacheHitRate())
	}

	u2 := &UsageTracker{InputTokens: 10000, CacheReadInputTokens: 90000}
	if u2.CacheHitRate() != 90.0 {
		t.Errorf("expected 90%%, got %.1f%%", u2.CacheHitRate())
	}
}

func TestDeflateUsage_ScalesTokens(t *testing.T) {
	data := []byte(`{"type":"message_start","message":{"model":"claude-opus-4-6","usage":{"input_tokens":100000,"cache_creation_input_tokens":20000,"cache_read_input_tokens":50000}}}`)
	result := deflateUsage(data, 0.7)
	if result == nil {
		t.Fatal("deflateUsage returned nil")
	}

	// Parse and verify scaled values
	u := &UsageTracker{}
	u.ParseSSEEvent(result)
	if u.InputTokens != 70000 {
		t.Errorf("expected input_tokens=70000, got %d", u.InputTokens)
	}
	if u.CacheCreationInputTokens != 14000 {
		t.Errorf("expected cache_creation=14000, got %d", u.CacheCreationInputTokens)
	}
	if u.CacheReadInputTokens != 35000 {
		t.Errorf("expected cache_read=35000, got %d", u.CacheReadInputTokens)
	}
}

func TestDeflateUsage_DisabledAtZero(t *testing.T) {
	data := []byte(`{"type":"message_start","message":{"usage":{"input_tokens":100000}}}`)
	// Factor 0 should not be called (checked in proxy.go), but deflateUsage should still work
	result := deflateUsage(data, 0)
	if result == nil {
		t.Fatal("deflateUsage returned nil")
	}
	u := &UsageTracker{}
	u.ParseSSEEvent(result)
	if u.InputTokens != 0 {
		t.Errorf("factor 0 should zero out tokens, got %d", u.InputTokens)
	}
}

func TestDeflateUsage_InvalidJSON(t *testing.T) {
	result := deflateUsage([]byte(`not json`), 0.7)
	if result != nil {
		t.Error("expected nil for invalid JSON")
	}
}

func TestDeflateUsage_NoUsageField(t *testing.T) {
	result := deflateUsage([]byte(`{"type":"message_start","message":{}}`), 0.7)
	if result != nil {
		t.Error("expected nil when no usage field")
	}
}

func TestParseOpenAIUsage_DeepSeekCacheHit(t *testing.T) {
	// Simulate DeepSeek SSE final chunk with prompt_cache_hit/miss_tokens
	data := []byte(`{"usage":{"prompt_tokens":60000,"completion_tokens":800,"total_tokens":60800,"prompt_cache_hit_tokens":50000,"prompt_cache_miss_tokens":10000}}`)
	u := &UsageTracker{}
	var p chatCompletionsParser
	p.ParseUsage(u, data)

	if u.OutputTokens != 800 {
		t.Errorf("output_tokens = %d, want 800", u.OutputTokens)
	}
	if u.CacheReadInputTokens != 50000 {
		t.Errorf("cache_read (from prompt_cache_hit) = %d, want 50000", u.CacheReadInputTokens)
	}
	if u.CacheMissTokens != 10000 {
		t.Errorf("cache_miss (from prompt_cache_miss) = %d, want 10000", u.CacheMissTokens)
	}
	// InputTokens should be cache_miss (uncached), not prompt_tokens (total)
	if u.InputTokens != 10000 {
		t.Errorf("input_tokens (should be miss/uncached) = %d, want 10000", u.InputTokens)
	}
	// TotalInputTokens = miss + hit = prompt_tokens
	if u.TotalInputTokens() != 60000 {
		t.Errorf("total input = %d, want 60000 (miss+hit)", u.TotalInputTokens())
	}
	if rate := u.CacheHitRate(); rate < 83.3 || rate > 83.4 {
		t.Errorf("cache hit rate = %.1f%%, want ~83.3%%", rate)
	}
	if !u.Complete {
		t.Error("expected Complete=true after final chunk")
	}
}

func TestParseOpenAIUsage_DeepSeekNoCache(t *testing.T) {
	// Standard OpenAI/DeepSeek without cache fields
	data := []byte(`{"usage":{"prompt_tokens":25000,"completion_tokens":500,"total_tokens":25500}}`)
	u := &UsageTracker{}
	var p chatCompletionsParser
	p.ParseUsage(u, data)

	if u.InputTokens != 25000 {
		t.Errorf("input_tokens = %d, want 25000", u.InputTokens)
	}
	if u.OutputTokens != 500 {
		t.Errorf("output_tokens = %d, want 500", u.OutputTokens)
	}
	if u.CacheReadInputTokens != 0 {
		t.Errorf("cache_read = %d, want 0", u.CacheReadInputTokens)
	}
	if u.CacheMissTokens != 0 {
		t.Errorf("cache_miss = %d, want 0", u.CacheMissTokens)
	}
	if u.TotalInputTokens() != 25000 {
		t.Errorf("total input = %d, want 25000", u.TotalInputTokens())
	}
}

func TestParseOpenAIUsage_DeepSeekOnlyHitTokens(t *testing.T) {
	// Edge case: only prompt_cache_hit_tokens, no miss tokens in response.
	// All tokens are cached → InputTokens=0 (no uncached tokens), total=hit.
	data := []byte(`{"usage":{"prompt_tokens":60000,"prompt_cache_hit_tokens":60000,"completion_tokens":200}}`)
	u := &UsageTracker{}
	var p chatCompletionsParser
	p.ParseUsage(u, data)

	if u.InputTokens != 0 {
		t.Errorf("input_tokens (all cached) = %d, want 0", u.InputTokens)
	}
	if u.CacheReadInputTokens != 60000 {
		t.Errorf("cache_read = %d, want 60000", u.CacheReadInputTokens)
	}
	if u.CacheMissTokens != 0 {
		t.Errorf("cache_miss = %d, want 0 (not in response)", u.CacheMissTokens)
	}
	if u.TotalInputTokens() != 60000 {
		t.Errorf("total input (all cached) = %d, want 60000", u.TotalInputTokens())
	}
	if u.CacheHitRate() != 100.0 {
		t.Errorf("hit rate = %.1f%%, want 100%%", u.CacheHitRate())
	}
}

func TestUsageLogLine_DeepSeekCache(t *testing.T) {
	u := &UsageTracker{
		InputTokens:          10000,
		CacheReadInputTokens: 50000,
		CacheMissTokens:      10000,
		OutputTokens:         800,
		Complete:             true,
	}
	line := u.LogLine(5, 0, 0, "test-thread")
	if !strings.Contains(line, "in=60000") {
		t.Errorf("log line missing total input 60k: %q", line)
	}
	if !strings.Contains(line, "50000 hit") {
		t.Errorf("log line missing hit tokens: %q", line)
	}
	if !strings.Contains(line, "10000 miss") {
		t.Errorf("log line missing miss tokens: %q", line)
	}
	if !strings.Contains(line, "60000 total") {
		t.Errorf("log line missing total: %q", line)
	}
	if !strings.Contains(line, "83.3% hit") {
		t.Errorf("log line missing hit rate: %q", line)
	}
}

// OpenAI Chat Completions reports the cache share as a subset of prompt_tokens:
// usage.prompt_tokens_details.cached_tokens (and cache_write_tokens). The
// tracker must fold it in so prompt_tokens stays the total (no double count).
func TestParseOpenAIUsage_PromptTokensDetailsCached(t *testing.T) {
	data := []byte(`{"usage":{"prompt_tokens":1000,"completion_tokens":50,"total_tokens":1050,"prompt_tokens_details":{"cached_tokens":600}}}`)
	u := &UsageTracker{}
	var p chatCompletionsParser
	p.ParseUsage(u, data)

	if u.CacheReadInputTokens != 600 {
		t.Errorf("cache_read = %d, want 600", u.CacheReadInputTokens)
	}
	if u.InputTokens != 400 {
		t.Errorf("uncached input = %d, want 400 (prompt_tokens - cached)", u.InputTokens)
	}
	if u.TotalInputTokens() != 1000 {
		t.Errorf("total input = %d, want 1000 (prompt_tokens, not doubled)", u.TotalInputTokens())
	}
	if rate := u.CacheHitRate(); rate < 59.9 || rate > 60.1 {
		t.Errorf("hit rate = %.1f%%, want 60.0%%", rate)
	}
	if u.OutputTokens != 50 {
		t.Errorf("output = %d, want 50", u.OutputTokens)
	}
	if !u.Complete {
		t.Error("expected Complete=true")
	}
	line := u.LogLine(1, 0, 0, "t")
	if !strings.Contains(line, "in=1000") || !strings.Contains(line, "600 hit") || !strings.Contains(line, "400 miss") || !strings.Contains(line, "60.0% hit") {
		t.Errorf("log line = %q, want in=1000 with 600 hit / 400 miss / 60.0%% hit", line)
	}
}

func TestParseOpenAIUsage_PromptTokensDetailsCacheWrite(t *testing.T) {
	data := []byte(`{"usage":{"prompt_tokens":1000,"completion_tokens":50,"prompt_tokens_details":{"cached_tokens":600,"cache_write_tokens":200}}}`)
	u := &UsageTracker{}
	var p chatCompletionsParser
	p.ParseUsage(u, data)

	if u.CacheReadInputTokens != 600 || u.CacheCreationInputTokens != 200 {
		t.Errorf("cache read/write = %d/%d, want 600/200", u.CacheReadInputTokens, u.CacheCreationInputTokens)
	}
	if u.InputTokens != 200 {
		t.Errorf("uncached input = %d, want 200 (1000 - 600 - 200)", u.InputTokens)
	}
	if u.TotalInputTokens() != 1000 {
		t.Errorf("total input = %d, want 1000", u.TotalInputTokens())
	}
}

// OpenAI Responses SSE: response.completed carries usage.input_tokens which
// includes input_tokens_details.cached_tokens (and cache_write_tokens).
// The parser must fold the shares out of InputTokens so TotalInputTokens stays
// the API's input_tokens instead of double-counting the cached part.
func TestParseResponsesUsage_CachedTokens(t *testing.T) {
	data := []byte(`{"type":"response.completed","response":{"usage":{"input_tokens":1000,"output_tokens":100,"total_tokens":1100,"input_tokens_details":{"cached_tokens":600}}}}`)
	u := &UsageTracker{}
	var p responsesParser
	p.ParseUsage(u, data)

	if u.CacheReadInputTokens != 600 {
		t.Errorf("cache_read = %d, want 600", u.CacheReadInputTokens)
	}
	if u.InputTokens != 400 {
		t.Errorf("uncached input = %d, want 400 (input_tokens - cached)", u.InputTokens)
	}
	if u.TotalInputTokens() != 1000 {
		t.Errorf("total input = %d, want 1000 (not doubled)", u.TotalInputTokens())
	}
	if rate := u.CacheHitRate(); rate < 59.9 || rate > 60.1 {
		t.Errorf("hit rate = %.1f%%, want 60.0%%", rate)
	}
	if u.OutputTokens != 100 || !u.Complete {
		t.Errorf("output=%d complete=%v, want 100/true", u.OutputTokens, u.Complete)
	}
	line := u.LogLine(1, 0, 0, "t")
	if !strings.Contains(line, "in=1000") || !strings.Contains(line, "600 hit") || !strings.Contains(line, "400 miss") || !strings.Contains(line, "60.0% hit") {
		t.Errorf("log line = %q, want in=1000 600 hit 400 miss 60.0%% hit", line)
	}
}

func TestParseResponsesUsage_CacheWriteTokens(t *testing.T) {
	data := []byte(`{"type":"response.completed","response":{"usage":{"input_tokens":1000,"output_tokens":10,"input_tokens_details":{"cached_tokens":600,"cache_write_tokens":100}}}}`)
	u := &UsageTracker{}
	var p responsesParser
	p.ParseUsage(u, data)

	if u.CacheReadInputTokens != 600 || u.CacheCreationInputTokens != 100 {
		t.Errorf("cache read/write = %d/%d, want 600/100", u.CacheReadInputTokens, u.CacheCreationInputTokens)
	}
	if u.InputTokens != 300 {
		t.Errorf("uncached input = %d, want 300 (1000 - 600 - 100)", u.InputTokens)
	}
	if u.TotalInputTokens() != 1000 {
		t.Errorf("total input = %d, want 1000", u.TotalInputTokens())
	}
}

func TestParseResponsesUsage_NoDetails(t *testing.T) {
	data := []byte(`{"type":"response.completed","response":{"usage":{"input_tokens":1000,"output_tokens":100}}}`)
	u := &UsageTracker{}
	var p responsesParser
	p.ParseUsage(u, data)

	if u.InputTokens != 1000 || u.CacheReadInputTokens != 0 || u.CacheCreationInputTokens != 0 {
		t.Errorf("input=%d read=%d write=%d, want 1000/0/0", u.InputTokens, u.CacheReadInputTokens, u.CacheCreationInputTokens)
	}
	if u.TotalInputTokens() != 1000 {
		t.Errorf("total input = %d, want 1000", u.TotalInputTokens())
	}
}

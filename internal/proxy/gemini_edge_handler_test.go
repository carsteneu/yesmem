package proxy

// Handler-level edge cases from the review: a self-referential upstream, the
// path-carrying target, and cumulative usage that a later partial event must not
// overwrite.

import (
	"testing"

	"github.com/carsteneu/yesmem/internal/config"
)

func TestResolveGeminiTarget_RefusesSelfLoop(t *testing.T) {
	s := &Server{
		cfg: Config{
			ListenAddr:      ":9099",
			ProviderTargets: map[string]string{"google": "http://127.0.0.1:9099/v1beta"},
		},
	}
	if got := s.resolveGeminiTarget("gemini-3.8-flash"); got == "http://127.0.0.1:9099/v1beta" {
		t.Fatalf("target points back at the proxy (%s) — a request would re-enter the pipeline until the sockets run out", got)
	}
	if got := s.resolveGeminiTarget("gemini-3.8-flash"); got != defaultGeminiTarget {
		t.Errorf("target = %q, want the Google default %q", got, defaultGeminiTarget)
	}
}

func TestResolveGeminiTarget_KeepsExternalTarget(t *testing.T) {
	s := &Server{
		cfg: Config{
			ListenAddr:      ":9099",
			ProviderTargets: map[string]string{"google": "https://gemini-gateway.internal/v1beta"},
		},
	}
	if got := s.resolveGeminiTarget("gemini-3.8-flash"); got != "https://gemini-gateway.internal/v1beta" {
		t.Errorf("target = %q, want the configured one", got)
	}
}

func TestTrimAPIVersionPrefix(t *testing.T) {
	cases := []struct {
		target, uri, want string
	}{
		// Gemini: the target carries the version, so the request's version goes away.
		{"https://host/v1beta", "/v1beta/interactions", "/interactions"},
		{"https://host/v1", "/v1/interactions", "/interactions"},
		// OpenAI shape, unchanged behaviour.
		{"https://api.z.ai/api/paas/v4", "/v1/chat/completions", "/chat/completions"},
		// Host-only targets keep their path.
		{"https://api.deepseek.com", "/v1/chat/completions", "/v1/chat/completions"},
		{"https://api.deepseek.com", "/v1beta/interactions", "/v1beta/interactions"},
	}
	for _, c := range cases {
		if got := trimAPIVersionPrefix(c.uri, c.target); got != c.want {
			t.Errorf("trimAPIVersionPrefix(%q, %q) = %q, want %q", c.uri, c.target, got, c.want)
		}
	}
}

func TestGeminiParser_LaterPartialUsageDoesNotShrinkTotals(t *testing.T) {
	var p geminiParser
	usage := &UsageTracker{}

	p.ParseUsage(usage, []byte(`{"event_type":"interaction.completed","interaction":{"status":"completed",`+
		`"usage":{"total_input_tokens":120,"total_output_tokens":40,"total_cached_tokens":100}}}`))
	// A per-step running total that arrives afterwards for the same turn.
	p.ParseUsage(usage, []byte(`{"event_type":"step.stop","index":1,"usage":{"total_input_tokens":5,"total_output_tokens":2}}`))

	if got := usage.TotalInputTokens(); got != 120 {
		t.Errorf("TotalInputTokens = %d, want 120 (the cumulative total must win)", got)
	}
	if usage.OutputTokens != 40 {
		t.Errorf("OutputTokens = %d, want 40", usage.OutputTokens)
	}
}

// TestGeminiRoundTrip_UnmodeledShapes is the invariant the "nothing is dropped
// silently" claim rests on, for the shapes the first fixture did not carry.
func TestGeminiRoundTrip_UnmodeledShapes(t *testing.T) {
	system := map[string]any{"parts": []any{map[string]any{"text": "Working directory: /home/tester/proj"}}}
	first := map[string]any{
		"model":              "gemini-3.8-flash",
		"system_instruction": system,
		"input": []any{
			map[string]any{"type": "user_input", "content": []any{map[string]any{"type": "text", "text": "hi"}}},
			map[string]any{"type": "thought", "signature": "sig-1", "content": []any{map[string]any{"type": "text", "text": "thinking"}}},
			map[string]any{"type": "model_output", "content": []any{
				map[string]any{"type": "text", "text": "look"},
				map[string]any{"type": "image", "data": "QUJD", "mime_type": "image/png"},
			}},
			map[string]any{"type": "google_search_call", "id": "gs1", "arguments": map[string]any{"queries": []any{"x"}}},
		},
	}

	internal, err := translateGeminiInteractionsToAnthropic(first)
	if err != nil {
		t.Fatalf("translate in: %v", err)
	}
	out, err := translateAnthropicToGeminiInteractions(first, internal)
	if err != nil {
		t.Fatalf("translate out: %v", err)
	}
	again, err := translateGeminiInteractionsToAnthropic(out)
	if err != nil {
		t.Fatalf("translate in again: %v", err)
	}
	assertSameJSON(t, "internal request after round trip", internal, again)

	// The object form is modeled now, so it is normalized to the single string the
	// wire requires — but the text itself must survive.
	if got := out["system_instruction"]; got != "Working directory: /home/tester/proj" {
		t.Errorf("client system instruction = %v, want its text preserved", got)
	}
	assertSameJSON(t, "client system text", "Working directory: /home/tester/proj", out["system_instruction"])

	steps, _ := out["input"].([]any)
	var sawThought, sawSearchCall, sawImage bool
	for _, item := range steps {
		step, _ := item.(map[string]any)
		switch step["type"] {
		case "thought":
			sawThought = step["signature"] == "sig-1"
		case "google_search_call":
			sawSearchCall = true
		case "model_output":
			content, _ := step["content"].([]any)
			for _, part := range content {
				if p, _ := part.(map[string]any); p["type"] == "image" {
					sawImage = true
				}
			}
		}
	}
	if !sawThought || !sawSearchCall || !sawImage {
		t.Errorf("round trip lost a shape: thought=%v searchCall=%v image=%v\nsteps=%v", sawThought, sawSearchCall, sawImage, steps)
	}
}

var _ = config.FeatureGates{}

package proxy

// Handler-level edge cases from the review: a self-referential upstream, the
// path-carrying target, and cumulative usage that a later partial event must not
// overwrite.

import (
	"net/http/httptest"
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
	if got := s.resolveGeminiTarget("gemini-3.8-flash", nil); got == "http://127.0.0.1:9099/v1beta" {
		t.Fatalf("target points back at the proxy (%s) — a request would re-enter the pipeline until the sockets run out", got)
	}
	if got := s.resolveGeminiTarget("gemini-3.8-flash", nil); got != defaultGeminiTarget {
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
	if got := s.resolveGeminiTarget("gemini-3.8-flash", nil); got != "https://gemini-gateway.internal/v1beta" {
		t.Errorf("target = %q, want the configured one", got)
	}
}

// The google-ai-plan OAuth provider is a separate provider id carrying the
// same models; an explicit provider_targets entry under that id must win the
// same way "google" does, and a self-referential one must be refused the
// same way.
func TestResolveGeminiTarget_GoogleAIPlanKey(t *testing.T) {
	s := &Server{
		cfg: Config{
			ListenAddr:      ":9099",
			ProviderTargets: map[string]string{"google-ai-plan": "https://aiplan-gateway.internal/v1beta"},
		},
	}
	if got := s.resolveGeminiTarget("gemini-4-carbon", nil); got != "https://aiplan-gateway.internal/v1beta" {
		t.Errorf("target = %q, want the google-ai-plan configured one", got)
	}

	self := &Server{
		cfg: Config{
			ListenAddr:      ":9099",
			ProviderTargets: map[string]string{"google-ai-plan": "http://127.0.0.1:9099/v1beta"},
		},
	}
	if got := self.resolveGeminiTarget("gemini-4-carbon", nil); got != defaultGeminiTarget {
		t.Errorf("self target = %q, want the Google default %q", got, defaultGeminiTarget)
	}
}

// The same model names exist under "google" (API key) and "google-ai-plan"
// (OAuth Bearer). Target resolution must key off the caller's credential
// scheme, not model matching, so an OAuth caller is not sent through the
// API-key gateway and vice versa.
func TestResolveGeminiTarget_PicksKeyByCredentialScheme(t *testing.T) {
	s := &Server{
		cfg: Config{
			ListenAddr: ":9099",
			ProviderTargets: map[string]string{
				"google":         "https://google-gateway.internal/v1beta",
				"google-ai-plan": "https://aiplan-gateway.internal/v1beta",
			},
		},
	}
	oauth := httptest.NewRequest("POST", "/v1beta/interactions:createPerUserQuota", nil)
	oauth.Header.Set("Authorization", "Bearer oauth-token")
	if got := s.resolveGeminiTarget("gemini-4-carbon", oauth); got != "https://aiplan-gateway.internal/v1beta" {
		t.Errorf("Bearer request target = %q, want the google-ai-plan gateway", got)
	}
	apiKey := httptest.NewRequest("POST", "/v1beta/interactions", nil)
	apiKey.Header.Set("x-goog-api-key", "AQ.key")
	if got := s.resolveGeminiTarget("gemini-3.8-flash", apiKey); got != "https://google-gateway.internal/v1beta" {
		t.Errorf("API-key request target = %q, want the google gateway", got)
	}
	// No credential header at all: the google entry keeps its precedence.
	anon := httptest.NewRequest("POST", "/v1beta/interactions", nil)
	if got := s.resolveGeminiTarget("gemini-3.8-flash", anon); got != "https://google-gateway.internal/v1beta" {
		t.Errorf("headerless request target = %q, want the google gateway", got)
	}
	// The scheme token is case-insensitive (RFC 9110) and may be separated
	// by any whitespace; a bare scheme without credentials is no OAuth wire.
	lower := httptest.NewRequest("POST", "/v1beta/interactions", nil)
	lower.Header.Set("Authorization", "bearer oauth-token")
	if got := s.resolveGeminiTarget("gemini-4-carbon", lower); got != "https://aiplan-gateway.internal/v1beta" {
		t.Errorf("lowercase bearer target = %q, want the google-ai-plan gateway", got)
	}
	tab := httptest.NewRequest("POST", "/v1beta/interactions", nil)
	tab.Header.Set("Authorization", "Bearer\toauth-token")
	if got := s.resolveGeminiTarget("gemini-4-carbon", tab); got != "https://aiplan-gateway.internal/v1beta" {
		t.Errorf("tab-separated bearer target = %q, want the google-ai-plan gateway", got)
	}
	bare := httptest.NewRequest("POST", "/v1beta/interactions", nil)
	bare.Header.Set("Authorization", "Bearer ")
	if got := s.resolveGeminiTarget("gemini-3.8-flash", bare); got != "https://google-gateway.internal/v1beta" {
		t.Errorf("credential-less bearer target = %q, want the google gateway", got)
	}
}

// A gateway mounted under a non-version path prefix must keep the request's
// version segment; forwardWithRoute strips "/v1beta" from the request URI
// whenever the target carries a path, so the target has to carry it.
func TestResolveGeminiTarget_NormalizesBarePrefixTarget(t *testing.T) {
	s := &Server{
		cfg: Config{
			ListenAddr:      ":9099",
			ProviderTargets: map[string]string{"google": "https://gw.internal/api"},
		},
	}
	r := httptest.NewRequest("POST", "/v1beta/interactions:createPerUserQuota", nil)
	if got := s.resolveGeminiTarget("gemini-4-carbon", r); got != "https://gw.internal/api/v1beta" {
		t.Errorf("target = %q, want the version segment appended", got)
	}
	r1 := httptest.NewRequest("POST", "/v1/interactions", nil)
	if got := s.resolveGeminiTarget("gemini-4-carbon", r1); got != "https://gw.internal/api/v1" {
		t.Errorf("target = %q, want the /v1 version segment appended", got)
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

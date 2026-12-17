package proxy

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/carsteneu/yesmem/internal/config"
)

func TestIsGeminiInteractionsPath(t *testing.T) {
	cases := []struct {
		method, path string
		want         bool
	}{
		{"POST", "/v1beta/interactions", true},
		{"POST", "/v1beta/interactions/", true},
		{"POST", "/v1/interactions", true},
		// google-ai-plan OAuth rewrites the URI to a custom method on the
		// Interactions resource; the handler must still claim the request.
		{"POST", "/v1beta/interactions:createPerUserQuota", true},
		{"POST", "/v1/interactions:createPerUserQuota", true},
		{"POST", "/v1beta/interactions:", false},
		{"POST", "/v1beta/interactions:createPerUserQuota/extra", false},
		// Anchored: a lookalike resource deeper in the tree, or a doubled
		// colon, is not the Interactions endpoint.
		{"POST", "/v1beta/foo/interactions", false},
		{"POST", "/v1beta/interactions:a:b", false},
		{"POST", "/interactions", false},
		{"POST", "/v1beta/interactions:9abc", false},
		{"GET", "/v1beta/interactions", false},
		{"GET", "/v1beta/interactions:createPerUserQuota", false},
		{"POST", "/v1beta/models/gemini-3.8-flash:generateContent", false},
		{"POST", "/v1beta/models/gemini-3.8-flash:streamGenerateContent", false},
		{"POST", "/v1/chat/completions", false},
		{"POST", "/v1/messages", false},
	}
	for _, c := range cases {
		r := httptest.NewRequest(c.method, c.path, nil)
		if got := isGeminiInteractionsPath(r); got != c.want {
			t.Errorf("%s %s: got %v, want %v", c.method, c.path, got, c.want)
		}
	}
}

func TestIsGeminiLegacyPath(t *testing.T) {
	cases := []struct {
		method, path string
		want         bool
	}{
		{"POST", "/v1beta/models/gemini-3.8-flash:generateContent", true},
		{"POST", "/v1beta/models/gemini-3.8-flash:streamGenerateContent", true},
		{"POST", "/v1beta/interactions", false},
		{"POST", "/v1beta/models/gemini-3.8-flash:countTokens", false},
		{"GET", "/v1beta/models/gemini-3.8-flash:generateContent", false},
	}
	for _, c := range cases {
		r := httptest.NewRequest(c.method, c.path, nil)
		if got := isGeminiLegacyPath(r); got != c.want {
			t.Errorf("%s %s: got %v, want %v", c.method, c.path, got, c.want)
		}
	}
}

// geminiTestServer wires a Server to a fake daemon that answers the briefing RPC
// and to a recording upstream, so the handler test exercises the real pipeline:
// system-prompt replacement, briefing block, reverse translation, forwarding.
func geminiTestServer(t *testing.T, upstream string) *Server {
	t.Helper()

	s := &Server{
		cfg: Config{
			ProviderTargets: map[string]string{"google": upstream},
			FeatureDefaults: &config.FeatureGates{Briefing: true},
			CustomSystemPrompt: CustomSystemPromptConfig{
				EnabledOpenCode: true,
			},
		},
		httpClient: http.DefaultClient,
		logger:     log.New(io.Discard, "", 0),
	}
	s.customSystemPrompt = []byte("IDENTITY-MARKER\n\n# Environment\nWorking directory: {{working_dir}}\n")
	wireFakeDaemon(t, s, func(method string, _ map[string]any) string {
		if method == "generate_briefing" {
			return `{"text":"BRIEFING-TEXT","code_map":"CODEMAP-TEXT"}`
		}
		return `{}`
	})
	return s
}

func geminiInteractionsBody(stream bool) string {
	return `{
	  "model": "gemini-3.8-flash",
	  "stream": ` + boolLiteral(stream) + `,
	  "store": false,
	  "system_instruction": "You are a coding agent.\n\n<env>\n  Working directory: /home/tester/memory/yesmem\n</env>",
	  "input": [{"type": "user_input", "content": [{"type": "text", "text": "check the adapter"}]}]
	}`
}

func boolLiteral(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

func TestGeminiHandler_InjectsSystemPromptAndBriefing(t *testing.T) {
	var mu sync.Mutex
	var forwarded map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		forwarded = body
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"v1_test","object":"interaction","status":"completed","model":"gemini-3.8-flash",` +
			`"steps":[{"type":"model_output","content":[{"type":"text","text":"ok from upstream"}]}],` +
			`"usage":{"total_input_tokens":11,"total_output_tokens":2,"total_cached_tokens":0}}`))
	}))
	t.Cleanup(upstream.Close)

	s := geminiTestServer(t, upstream.URL)

	req := httptest.NewRequest("POST", "/v1beta/interactions", strings.NewReader(geminiInteractionsBody(false)))
	req.Header.Set("x-opencode-session", "ses_test_1")
	w := httptest.NewRecorder()

	s.handleRequest(w, req)

	if w.Result().StatusCode != 200 {
		t.Fatalf("status = %d, body = %s", w.Result().StatusCode, w.Body.String())
	}

	mu.Lock()
	body := forwarded
	mu.Unlock()
	if body == nil {
		t.Fatal("upstream received no request")
	}

	sys, _ := body["system_instruction"].(string)
	if !strings.Contains(sys, "IDENTITY-MARKER") {
		t.Errorf("system_instruction misses the custom system prompt: %q", truncateForLog(sys))
	}
	if !strings.Contains(sys, "BRIEFING-TEXT") {
		t.Errorf("system_instruction misses the briefing: %q", truncateForLog(sys))
	}

	steps, _ := body["input"].([]any)
	if len(steps) != 1 {
		t.Fatalf("input has %d steps, want 1: %v", len(steps), steps)
	}
	first, _ := steps[0].(map[string]any)
	if first["type"] != "user_input" {
		t.Errorf("input[0].type = %v, want user_input", first["type"])
	}
	content, _ := first["content"].([]any)
	if len(content) == 0 {
		t.Fatal("input[0] carries no content")
	}
	textBlock, _ := content[0].(map[string]any)
	if !strings.Contains(asString(textBlock["text"]), "check the adapter") {
		t.Errorf("user text lost: %v", textBlock)
	}

	if body["store"] != false {
		t.Errorf("store = %v, want false (client field must survive)", body["store"])
	}
	if body["model"] != "gemini-3.8-flash" {
		t.Errorf("model = %v", body["model"])
	}
}

func TestGeminiHandler_NonInteractiveRequestSkipsInjection(t *testing.T) {
	var mu sync.Mutex
	var forwarded map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		forwarded = body
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"v1_x","status":"completed","steps":[]}`))
	}))
	t.Cleanup(upstream.Close)

	s := geminiTestServer(t, upstream.URL)

	req := httptest.NewRequest("POST", "/v1beta/interactions", strings.NewReader(geminiInteractionsBody(false)))
	w := httptest.NewRecorder()
	s.handleRequest(w, req)

	if w.Result().StatusCode != 200 {
		t.Fatalf("status = %d", w.Result().StatusCode)
	}

	mu.Lock()
	body := forwarded
	mu.Unlock()
	sys, _ := body["system_instruction"].(string)
	if strings.Contains(sys, "BRIEFING-TEXT") || strings.Contains(sys, "IDENTITY-MARKER") {
		t.Errorf("request without session header must not be enriched, got %q", truncateForLog(sys))
	}
	if !strings.Contains(sys, "Working directory: /home/tester/memory/yesmem") {
		t.Errorf("client system instruction lost: %q", truncateForLog(sys))
	}
}

func TestGeminiHandler_StreamsEventsThrough(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: interaction.created\ndata: {\"interaction\":{\"id\":\"v1_s\",\"status\":\"in_progress\"},\"event_type\":\"interaction.created\"}\n\n")
		_, _ = io.WriteString(w, "event: step.start\ndata: {\"index\":0,\"step\":{\"type\":\"model_output\"},\"event_type\":\"step.start\"}\n\n")
		_, _ = io.WriteString(w, "event: step.delta\ndata: {\"index\":0,\"delta\":{\"type\":\"text\",\"text\":\"Hallo\"},\"event_type\":\"step.delta\"}\n\n")
		_, _ = io.WriteString(w, "event: step.stop\ndata: {\"index\":0,\"event_type\":\"step.stop\"}\n\n")
		_, _ = io.WriteString(w, "event: interaction.completed\ndata: {\"interaction\":{\"id\":\"v1_s\",\"status\":\"completed\",\"usage\":{\"total_input_tokens\":5,\"total_output_tokens\":1,\"total_cached_tokens\":0}},\"event_type\":\"interaction.completed\"}\n\n")
		_, _ = io.WriteString(w, "event: done\ndata: [DONE]\n\n")
	}))
	t.Cleanup(upstream.Close)

	s := geminiTestServer(t, upstream.URL)

	req := httptest.NewRequest("POST", "/v1beta/interactions", strings.NewReader(geminiInteractionsBody(true)))
	req.Header.Set("x-opencode-session", "ses_test_stream")
	w := httptest.NewRecorder()
	s.handleRequest(w, req)

	out := w.Body.String()
	for _, want := range []string{"interaction.created", "\"text\":\"Hallo\"", "interaction.completed", "[DONE]"} {
		if !strings.Contains(out, want) {
			t.Errorf("stream output misses %q:\n%s", want, out)
		}
	}
}

func TestGeminiHandler_UnparsableBodyForwardsUnchanged(t *testing.T) {
	var mu sync.Mutex
	var raw string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		raw = string(b)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"v1_raw","status":"completed","steps":[]}`))
	}))
	t.Cleanup(upstream.Close)

	s := geminiTestServer(t, upstream.URL)

	body := `{"model":"gemini-3.8-flash","agent":"deep-research-preview-04-2026"}`
	req := httptest.NewRequest("POST", "/v1beta/interactions", strings.NewReader(body))
	req.Header.Set("x-opencode-session", "ses_test_raw")
	w := httptest.NewRecorder()
	s.handleRequest(w, req)

	if w.Result().StatusCode != 200 {
		t.Fatalf("status = %d", w.Result().StatusCode)
	}
	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(raw, "deep-research-preview-04-2026") {
		t.Errorf("fallback must forward the client body unchanged, got %q", raw)
	}
	if strings.Contains(raw, "BRIEFING-TEXT") {
		t.Error("fallback must not inject")
	}
}

// TestGeminiHandler_GoogleAIPlanCustomMethod is the google-ai-plan wire shape:
// OpenCode's http.request hook rewrites the path to
// /v1beta/interactions:createPerUserQuota and swaps x-goog-api-key for an
// Authorization Bearer OAuth header. The request must run the full pipeline
// (custom system prompt + briefing) and reach the upstream with the exact
// custom-method URI and the Bearer header intact.
func TestGeminiHandler_GoogleAIPlanCustomMethod(t *testing.T) {
	var mu sync.Mutex
	var forwarded map[string]any
	var gotURI, gotAuth string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		forwarded = body
		gotURI = r.URL.RequestURI()
		gotAuth = r.Header.Get("Authorization")
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"v1_test","object":"interaction","status":"completed","model":"gemini-4-carbon",` +
			`"steps":[{"type":"model_output","content":[{"type":"text","text":"ok from upstream"}]}],` +
			`"usage":{"total_input_tokens":11,"total_output_tokens":2,"total_cached_tokens":0}}`))
	}))
	t.Cleanup(upstream.Close)

	s := geminiTestServer(t, upstream.URL)

	body := strings.Replace(geminiInteractionsBody(false), "gemini-3.8-flash", "gemini-4-carbon", 1)
	req := httptest.NewRequest("POST", "/v1beta/interactions:createPerUserQuota", strings.NewReader(body))
	req.Header.Set("x-opencode-session", "ses_test_aiplan")
	req.Header.Set("Authorization", "Bearer oauth-token-123")
	w := httptest.NewRecorder()

	s.handleRequest(w, req)

	if w.Result().StatusCode != 200 {
		t.Fatalf("status = %d, body = %s", w.Result().StatusCode, w.Body.String())
	}

	mu.Lock()
	fwd, uri, auth := forwarded, gotURI, gotAuth
	mu.Unlock()
	if fwd == nil {
		t.Fatal("upstream received no request")
	}
	if uri != "/v1beta/interactions:createPerUserQuota" {
		t.Errorf("upstream URI = %q, want the exact custom-method path", uri)
	}
	if auth != "Bearer oauth-token-123" {
		t.Errorf("upstream Authorization = %q, want the OAuth Bearer header forwarded", auth)
	}
	sys, _ := fwd["system_instruction"].(string)
	if !strings.Contains(sys, "IDENTITY-MARKER") {
		t.Errorf("system_instruction misses the custom system prompt: %q", truncateForLog(sys))
	}
	if !strings.Contains(sys, "BRIEFING-TEXT") {
		t.Errorf("system_instruction misses the briefing: %q", truncateForLog(sys))
	}
}

// TestGeminiHandler_GatewayPrefixKeepsVersion pins the composed forwarding
// URI for a path-carrying gateway target without a version segment: the
// target is normalized to <prefix>/v1beta and forwardWithRoute's prefix
// trim then yields <prefix>/v1beta/interactions:createPerUserQuota.
func TestGeminiHandler_GatewayPrefixKeepsVersion(t *testing.T) {
	var mu sync.Mutex
	var gotURI string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotURI = r.URL.RequestURI()
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"v1_test","object":"interaction","status":"completed","model":"gemini-4-carbon",` +
			`"steps":[{"type":"model_output","content":[{"type":"text","text":"ok"}]}],` +
			`"usage":{"total_input_tokens":11,"total_output_tokens":2,"total_cached_tokens":0}}`))
	}))
	t.Cleanup(upstream.Close)

	s := geminiTestServer(t, upstream.URL+"/internal")

	body := strings.Replace(geminiInteractionsBody(false), "gemini-3.8-flash", "gemini-4-carbon", 1)
	req := httptest.NewRequest("POST", "/v1beta/interactions:createPerUserQuota", strings.NewReader(body))
	req.Header.Set("x-opencode-session", "ses_test_gw_prefix")
	req.Header.Set("Authorization", "Bearer oauth-token-123")
	w := httptest.NewRecorder()

	s.handleRequest(w, req)

	if w.Result().StatusCode != 200 {
		t.Fatalf("status = %d, body = %s", w.Result().StatusCode, w.Body.String())
	}
	mu.Lock()
	uri := gotURI
	mu.Unlock()
	if uri != "/internal/v1beta/interactions:createPerUserQuota" {
		t.Errorf("upstream URI = %q, want /internal/v1beta/interactions:createPerUserQuota", uri)
	}
}

func truncateForLog(s string) string {
	if len(s) > 400 {
		return s[:400] + "…"
	}
	return s
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}

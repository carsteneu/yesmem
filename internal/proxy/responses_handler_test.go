package proxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/carsteneu/yesmem/internal/config"
)

func TestResponsesHandler_AssociativeContextWithoutTimestamps(t *testing.T) {
	url, forwarded := recordingUpstream(t)
	s := los26aHandlerServer(t, url)
	s.cfg.OpenAITargetURL = url
	s.cfg.FeatureDefaults = &config.FeatureGates{AssocContext: true}
	los33GateDaemon(t, s)

	send := func(session, input string) string {
		t.Helper()
		body := `{"model":"gpt-5.4","input":` + input + `}`
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
		req.Header.Set("x-opencode-session", session)
		w := httptest.NewRecorder()
		s.handleResponses(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", w.Code, w.Body)
		}
		var upstream struct {
			Input []struct{ Content string }
		}
		if err := json.Unmarshal([]byte(forwarded()), &upstream); err != nil || len(upstream.Input) == 0 {
			t.Fatalf("invalid upstream input: %s", forwarded())
		}
		return upstream.Input[0].Content
	}

	const session = "ses_assoc"
	first := `{"role":"user","content":"` + strings.Repeat("context ", 30) + `check the prompt profile routing"}`
	initial := `[` + first + `]`
	followUp := `[` + first + `,{"role":"assistant","content":"done"},{"role":"user","content":"ok"}]`
	got := send(session, initial)
	if strings.Count(got, "LOS33-ASSOC") != 1 || !strings.HasPrefix(got, "[assoc-context] ") || !strings.HasSuffix(got, "check the prompt profile routing") {
		t.Errorf("want one associative hit without timestamps before the original query: %q", got)
	}

	if replay := send(session, followUp); replay != got || strings.Count(forwarded(), "LOS33-ASSOC") != 1 {
		t.Errorf("expected one unchanged association on replay: %s", forwarded())
	}
	if other := send("ses_other", followUp); strings.Contains(other, "LOS33-ASSOC") {
		t.Errorf("another session received the original hit: %q", other)
	}
	if edited := send(session, strings.Replace(followUp, "routing", "settings", 1)); strings.Contains(edited, "LOS33-ASSOC") {
		t.Errorf("edited history received a stale hit: %q", edited)
	}

	original := send("ses_retry", initial)
	if retry := send("ses_retry", initial); retry != original || !strings.Contains(retry, "LOS33-ASSOC") {
		t.Errorf("identical retry lost the original hit: %q", retry)
	}
	if replay := send("ses_retry", followUp); replay != original {
		t.Errorf("retry changed the stored hit: %q", replay)
	}
	annotated, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if echoed := send(session, `[{"role":"user","content":`+string(annotated)+`}]`); echoed != got {
		t.Errorf("already annotated message changed: %q", echoed)
	}
	if replay := send(session, followUp); replay != got {
		t.Errorf("echoed message changed the stored hit: %q", replay)
	}
	send("ses_edit", initial)
	if edited := send("ses_edit", strings.Replace(initial, "routing", "settings", 1)); strings.Contains(edited, "LOS33-ASSOC") {
		t.Errorf("edited query received a stale hit: %q", edited)
	}

	s.channelLoader = func(string, string) dialogResult { return dialogResult{Extra: "CHANNEL-NOTICE"} }
	mixed := send("ses_mixed", initial)
	s.channelLoader = nil
	if !strings.Contains(mixed, "CHANNEL-NOTICE") || !strings.Contains(mixed, "LOS33-ASSOC") || strings.Contains(mixed, "[msg:") {
		t.Errorf("expected both hints without timestamps: %q", mixed)
	}
	if retry := send("ses_mixed", initial); retry != mixed {
		t.Errorf("combined hints changed on retry: %q", retry)
	}
	if replay := send("ses_mixed", followUp); replay != mixed {
		t.Errorf("combined hints changed on replay: %q", replay)
	}

	s.cfg.FeatureDefaults.AssocContext = false
	send(session, followUp)
	if strings.Contains(forwarded(), "LOS33-ASSOC") {
		t.Errorf("disabled associative context reached upstream: %s", forwarded())
	}
}

func TestResponsesHandler_NonStreaming(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/responses" {
			t.Errorf("upstream path = %q, want /v1/responses", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer sk-test-123" {
			t.Errorf("Authorization = %q", r.Header.Get("Authorization"))
		}
		if r.Header.Get("x-api-key") != "" {
			t.Error("x-api-key should not be set")
		}

		var req map[string]any
		json.NewDecoder(r.Body).Decode(&req)
		if req["input"] == nil {
			t.Error("no input in upstream request")
		}

		resp := ResponsesResponse{
			ID:     "resp_123",
			Object: "response",
			Model:  "gpt-5.4",
			Status: "completed",
			Output: []ResponsesOutputItem{{
				Type: "message",
				Role: "assistant",
				Content: []ResponsesContent{{
					Type: "output_text",
					Text: "Hello from Responses API!",
				}},
			}},
			Usage: &ResponsesUsage{InputTokens: 50, OutputTokens: 10, TotalTokens: 60},
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(resp)
	}))
	defer upstream.Close()

	s := &Server{
		cfg:        Config{TargetURL: upstream.URL, OpenAITargetURL: upstream.URL},
		httpClient: http.DefaultClient,
		logger:     log.Default(),
	}

	reqBody, _ := json.Marshal(map[string]any{
		"model":             "gpt-5.4",
		"instructions":      "Be helpful",
		"input":             "Hello",
		"max_output_tokens": 1024,
	})

	req := httptest.NewRequest("POST", "/v1/responses", bytes.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer sk-test-123")
	w := httptest.NewRecorder()

	s.handleResponses(w, req)

	if w.Code != 200 {
		t.Fatalf("status = %d", w.Code)
	}

	var resp ResponsesResponse
	json.NewDecoder(w.Body).Decode(&resp)
	if resp.ID != "resp_123" {
		t.Errorf("id = %q", resp.ID)
	}
	if len(resp.Output) == 0 {
		t.Fatal("no output")
	}
	if resp.Output[0].Type != "message" {
		t.Errorf("output type = %q", resp.Output[0].Type)
	}
}

func TestResponsesHandler_Streaming(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)

		events := []string{
			`{"type":"response.created","response":{"id":"resp_1","object":"response","model":"gpt-5.4","status":"in_progress"}}`,
			`{"type":"response.output_item.added","item":{"type":"message","role":"assistant"}}`,
			`{"type":"response.content_part.delta","delta":{"type":"text_delta","text":"Hello"}}`,
			`{"type":"response.content_part.delta","delta":{"type":"text_delta","text":" World"}}`,
			`{"type":"response.completed","response":{"id":"resp_1","status":"completed"}}`,
		}
		for _, e := range events {
			fmt.Fprintf(w, "data: %s\n\n", e)
			flusher.Flush()
		}
	}))
	defer upstream.Close()

	s := &Server{
		cfg:        Config{TargetURL: upstream.URL, OpenAITargetURL: upstream.URL},
		httpClient: http.DefaultClient,
		logger:     log.Default(),
	}

	reqBody, _ := json.Marshal(map[string]any{
		"model":  "gpt-5.4",
		"input":  "Hello",
		"stream": true,
	})

	req := httptest.NewRequest("POST", "/v1/responses", bytes.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer sk-test-123")
	w := httptest.NewRecorder()

	s.handleResponses(w, req)

	if w.Code != 200 {
		t.Fatalf("status = %d", w.Code)
	}

	body := w.Body.String()
	if !bytes.Contains([]byte(body), []byte("response.created")) {
		t.Error("no response.created event")
	}
	if !bytes.Contains([]byte(body), []byte("Hello")) {
		t.Error("no content in stream")
	}
}

func TestResponsesHandler_RoutingDetection(t *testing.T) {
	req1 := httptest.NewRequest("POST", "/v1/responses", nil)
	if !isResponsesPath(req1) {
		t.Error("expected Responses path detection for /v1/responses")
	}

	req2 := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	if isResponsesPath(req2) {
		t.Error("Chat Completions misdetected as Responses")
	}

	req3 := httptest.NewRequest("POST", "/v1/messages", nil)
	if isResponsesPath(req3) {
		t.Error("Anthropic misdetected as Responses")
	}

	req4 := httptest.NewRequest("GET", "/v1/responses", nil)
	if isResponsesPath(req4) {
		t.Error("GET should not match Responses path")
	}
}

func TestResponsesHandler_PreservesPassthroughFields(t *testing.T) {
	var receivedReq map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&receivedReq)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(ResponsesResponse{ID: "resp_1", Object: "response"})
	}))
	defer upstream.Close()

	s := &Server{
		cfg:        Config{TargetURL: upstream.URL, OpenAITargetURL: upstream.URL},
		httpClient: http.DefaultClient,
		logger:     log.Default(),
	}

	reqBody, _ := json.Marshal(map[string]any{
		"model":                "gpt-5.4",
		"input":                "Hello",
		"store":                false,
		"previous_response_id": "resp_prev_1",
		"reasoning": map[string]any{
			"effort": "high",
		},
	})

	req := httptest.NewRequest("POST", "/v1/responses", bytes.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	s.handleResponses(w, req)

	if receivedReq["store"] != false {
		t.Errorf("store = %v, want false", receivedReq["store"])
	}
	if receivedReq["previous_response_id"] != "resp_prev_1" {
		t.Errorf("previous_response_id = %v", receivedReq["previous_response_id"])
	}
	reasoning, ok := receivedReq["reasoning"].(map[string]any)
	if !ok || reasoning["effort"] != "high" {
		t.Errorf("reasoning = %#v", receivedReq["reasoning"])
	}
}

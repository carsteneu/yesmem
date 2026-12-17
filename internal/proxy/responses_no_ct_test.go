package proxy

import (
	"bytes"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The OpenAI ABO gateway streams the Responses body without a Content-Type
// header. forwardWithRoute used to fall into the non-stream branch on that:
// it read the whole SSE text, failed to JSON-parse it and never saw
// response.completed — usage and cache were lost for every astra request.
func TestResponsesUsageWithEmptyContentType(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Deliberately no Content-Type: the ABO gateway sends none.
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("event: response.created\ndata: {\"type\":\"response.created\"}\n\n"))
		_, _ = w.Write([]byte("event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":1000,\"output_tokens\":10,\"input_tokens_details\":{\"cached_tokens\":600}}}}\n\n"))
	}))
	defer upstream.Close()

	var logged bytes.Buffer
	s := &Server{
		cfg:        Config{OpenAITargetURL: upstream.URL},
		httpClient: http.DefaultClient,
		logger:     log.New(&logged, "", 0),
		forkState:  NewForkState(0, 0, 3, 10),
	}
	body := []byte(`{"model":"gpt-6.3-astra","input":"hi","stream":true}`)
	req := httptest.NewRequest("POST", "/v1/responses", bytes.NewReader(body))
	w := httptest.NewRecorder()

	s.forwardOpenAIWithTracking(w, req, body, 1, nil, "yesmem", "", 0, 1, false, false, responsesParser{})

	out := logged.String()
	if !strings.Contains(out, "in=1000") || !strings.Contains(out, "600 hit") || !strings.Contains(out, "400 miss") {
		t.Fatalf("usage line with cache missing for empty-Content-Type SSE, journal was:\n%s", out)
	}
	if w.Code != http.StatusOK {
		t.Errorf("client status = %d, want 200", w.Code)
	}
	if !strings.Contains(w.Body.String(), "response.completed") {
		t.Errorf("client body lost the stream: %q", w.Body.String())
	}
}

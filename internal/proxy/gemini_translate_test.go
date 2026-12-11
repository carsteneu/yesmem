package proxy

// Wire fixtures for the Gemini Interactions adapter. The shapes below are the
// ones opencode's google provider actually sends (captured from a live request)
// and the ones the Interactions API documents for its responses.

import (
	"encoding/json"
	"testing"
)

// geminiDoc is one captured request body, reduced to the fields the adapter
// reads. The system instruction keeps the opencode "Working directory" marker
// because the pipeline derives project and cwd from it.
const geminiDoc = `{
  "model": "gemini-3.8-flash",
  "stream": true,
  "store": false,
  "system_instruction": "You are a coding agent.\n\n<env>\n  Working directory: /home/tester/memory/yesmem\n</env>",
  "input": [
    {"type": "user_input", "content": [{"type": "text", "text": "check the adapter"}]}
  ],
  "tools": [
    {"type": "function", "name": "read", "description": "Read a file",
     "parameters": {"type": "object", "properties": {"path": {"type": "string"}}}}
  ],
  "generation_config": {"max_output_tokens": 65536, "thinking_level": "high"}
}`

func decodeJSONMap(t *testing.T, raw string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatalf("bad fixture JSON: %v", err)
	}
	return m
}

// assertSameJSON compares two JSON-able values by their canonical encoding
// (encoding/json sorts map keys, so the comparison is order-insensitive).
func assertSameJSON(t *testing.T, label string, want, got any) {
	t.Helper()
	wb, err := json.Marshal(want)
	if err != nil {
		t.Fatalf("%s: marshal want: %v", label, err)
	}
	gb, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("%s: marshal got: %v", label, err)
	}
	if string(wb) != string(gb) {
		t.Fatalf("%s mismatch\n want: %s\n got:  %s", label, wb, gb)
	}
}

func TestTranslateGeminiToAnthropic_CapturedRequest(t *testing.T) {
	body := decodeJSONMap(t, geminiDoc)

	got, err := translateGeminiInteractionsToAnthropic(body)
	if err != nil {
		t.Fatalf("translate: %v", err)
	}

	want := decodeJSONMap(t, `{
	  "model": "gemini-3.8-flash",
	  "stream": true,
	  "system": [{"type": "text", "text": "You are a coding agent.\n\n<env>\n  Working directory: /home/tester/memory/yesmem\n</env>"}],
	  "messages": [{"role": "user", "content": [{"type": "text", "text": "check the adapter"}]}],
	  "tools": [{"name": "read", "description": "Read a file", "input_schema": {"type": "object", "properties": {"path": {"type": "string"}}}}],
	  "max_tokens": 65536
	}`)
	assertSameJSON(t, "anthropic request", want, got)
}

func TestTranslateGeminiToAnthropic_StringInput(t *testing.T) {
	body := map[string]any{"model": "gemini-3.8-flash", "input": "hello"}

	got, err := translateGeminiInteractionsToAnthropic(body)
	if err != nil {
		t.Fatalf("translate: %v", err)
	}

	want := decodeJSONMap(t, `{
	  "model": "gemini-3.8-flash",
	  "messages": [{"role": "user", "content": [{"type": "text", "text": "hello"}]}]
	}`)
	assertSameJSON(t, "anthropic request", want, got)
}

func TestTranslateGeminiToAnthropic_ContentListInput(t *testing.T) {
	body := decodeJSONMap(t, `{
	  "model": "gemini-3.8-flash",
	  "input": [
	    {"type": "text", "text": "what is this?"},
	    {"type": "image", "data": "QUJD", "mime_type": "image/png"}
	  ]
	}`)

	got, err := translateGeminiInteractionsToAnthropic(body)
	if err != nil {
		t.Fatalf("translate: %v", err)
	}

	want := decodeJSONMap(t, `{
	  "model": "gemini-3.8-flash",
	  "messages": [{"role": "user", "content": [
	    {"type": "text", "text": "what is this?"},
	    {"type": "image", "source": {"type": "base64", "media_type": "image/png", "data": "QUJD"}}
	  ]}]
	}`)
	assertSameJSON(t, "anthropic request", want, got)
}

func TestTranslateGeminiToAnthropic_ToolSteps(t *testing.T) {
	body := decodeJSONMap(t, `{
	  "model": "gemini-3.8-flash",
	  "input": [
	    {"type": "user_input", "content": [{"type": "text", "text": "weather in Paris?"}]},
	    {"type": "thought", "content": [{"type": "text", "text": "internal reasoning"}]},
	    {"type": "model_output", "content": [{"type": "text", "text": "checking"}]},
	    {"type": "function_call", "id": "call_1", "name": "get_weather", "arguments": {"location": "Paris"}},
	    {"type": "function_result", "name": "get_weather", "call_id": "call_1",
	     "result": {"content": [{"type": "text", "text": "sunny"}]}}
	  ]
	}`)

	got, err := translateGeminiInteractionsToAnthropic(body)
	if err != nil {
		t.Fatalf("translate: %v", err)
	}

	want := decodeJSONMap(t, `{
	  "model": "gemini-3.8-flash",
	  "messages": [
	    {"role": "user", "content": [{"type": "text", "text": "weather in Paris?"}]},
	    {"role": "assistant", "content": [
	      {"type": "_gemini_step", "raw": {"type": "thought", "content": [{"type": "text", "text": "internal reasoning"}]}},
	      {"type": "text", "text": "checking"},
	      {"type": "tool_use", "id": "call_1", "name": "get_weather", "input": {"location": "Paris"}}
	    ]},
	    {"role": "user", "content": [
	      {"type": "tool_result", "tool_use_id": "call_1", "content": "sunny", "_gemini_name": "get_weather"}
	    ]}
	  ]
	}`)
	assertSameJSON(t, "anthropic request", want, got)
}

func TestTranslateGeminiToAnthropic_NoInput(t *testing.T) {
	if _, err := translateGeminiInteractionsToAnthropic(map[string]any{"model": "gemini-3.8-flash"}); err == nil {
		t.Fatal("expected an error for a request without input")
	}
}

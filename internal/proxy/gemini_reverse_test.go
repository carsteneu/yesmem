package proxy

import (
	"testing"
)

func TestTranslateAnthropicToGemini_SystemMessagesTools(t *testing.T) {
	orig := decodeJSONMap(t, `{
	  "model": "gemini-3.8-flash",
	  "stream": true,
	  "store": false,
	  "previous_interaction_id": "v1_abc",
	  "response_format": {"type": "text", "mime_type": "application/json"},
	  "safety_settings": [{"type": "hate_speech", "threshold": "block_only_high"}],
	  "generation_config": {"thinking_level": "high"}
	}`)
	anth := decodeJSONMap(t, `{
	  "model": "gemini-3.8-flash",
	  "system": [
	    {"type": "text", "text": "identity block"},
	    {"type": "text", "text": "[yesmem-briefing]\nbriefing body\n\n"}
	  ],
	  "messages": [
	    {"role": "user", "content": [{"type": "text", "text": "check the adapter"}]},
	    {"role": "assistant", "content": [
	      {"type": "text", "text": "reading"},
	      {"type": "tool_use", "id": "call_1", "name": "read", "input": {"path": "a.go"}}
	    ]},
	    {"role": "user", "content": [
	      {"type": "tool_result", "tool_use_id": "call_1", "content": "package a", "_gemini_name": "read"}
	    ]}
	  ],
	  "tools": [{"name": "read", "description": "Read a file", "input_schema": {"type": "object"}}],
	  "max_tokens": 4096,
	  "temperature": 0.3
	}`)

	got, err := translateAnthropicToGeminiInteractions(orig, anth)
	if err != nil {
		t.Fatalf("translate: %v", err)
	}

	want := decodeJSONMap(t, `{
	  "model": "gemini-3.8-flash",
	  "stream": true,
	  "store": false,
	  "previous_interaction_id": "v1_abc",
	  "response_format": {"type": "text", "mime_type": "application/json"},
	  "safety_settings": [{"type": "hate_speech", "threshold": "block_only_high"}],
	  "system_instruction": "identity block\n\n[yesmem-briefing]\nbriefing body\n\n",
	  "generation_config": {"thinking_level": "high", "max_output_tokens": 4096, "temperature": 0.3},
	  "input": [
	    {"type": "user_input", "content": [{"type": "text", "text": "check the adapter"}]},
	    {"type": "model_output", "content": [{"type": "text", "text": "reading"}]},
	    {"type": "function_call", "id": "call_1", "name": "read", "arguments": {"path": "a.go"}},
	    {"type": "function_result", "name": "read", "call_id": "call_1",
	     "result": {"content": [{"type": "text", "text": "package a"}]}}
	  ],
	  "tools": [{"type": "function", "name": "read", "description": "Read a file", "parameters": {"type": "object"}}]
	}`)
	assertSameJSON(t, "gemini request", want, got)
}

func TestTranslateAnthropicToGemini_KeepsNonFunctionTools(t *testing.T) {
	orig := decodeJSONMap(t, `{
	  "model": "gemini-3.8-flash",
	  "tools": [{"type": "google_search"}, {"type": "function", "name": "stale", "parameters": {}}]
	}`)
	anth := decodeJSONMap(t, `{
	  "model": "gemini-3.8-flash",
	  "messages": [{"role": "user", "content": [{"type": "text", "text": "hi"}]}]
	}`)

	got, err := translateAnthropicToGeminiInteractions(orig, anth)
	if err != nil {
		t.Fatalf("translate: %v", err)
	}

	want := decodeJSONMap(t, `{
	  "model": "gemini-3.8-flash",
	  "input": [{"type": "user_input", "content": [{"type": "text", "text": "hi"}]}],
	  "tools": [{"type": "google_search"}, {"type": "function", "name": "stale", "parameters": {}}]
	}`)
	assertSameJSON(t, "gemini request", want, got)
}

func TestTranslateAnthropicToGemini_NoSystemKeepsClientInstruction(t *testing.T) {
	// Nothing internal means the adapter does not own the field: whatever the
	// client sent must survive. An absent field stays absent.
	orig := decodeJSONMap(t, `{"model": "gemini-3.8-flash", "system_instruction": "client prompt"}`)
	anth := decodeJSONMap(t, `{
	  "model": "gemini-3.8-flash",
	  "messages": [{"role": "user", "content": [{"type": "text", "text": "hi"}]}]
	}`)

	got, err := translateAnthropicToGeminiInteractions(orig, anth)
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	if got["system_instruction"] != "client prompt" {
		t.Errorf("system_instruction = %v, want the client's own value kept", got["system_instruction"])
	}

	empty := decodeJSONMap(t, `{"model": "gemini-3.8-flash"}`)
	got, err = translateAnthropicToGeminiInteractions(empty, anth)
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	if _, has := got["system_instruction"]; has {
		t.Fatalf("system_instruction invented although neither side has one: %v", got["system_instruction"])
	}
	if _, has := got["generation_config"]; has {
		t.Fatalf("generation_config should be omitted when empty, got %v", got["generation_config"])
	}
}

func TestTranslateAnthropicToGemini_DropsEmptyMessages(t *testing.T) {
	orig := decodeJSONMap(t, `{"model": "gemini-3.8-flash"}`)
	anth := decodeJSONMap(t, `{
	  "model": "gemini-3.8-flash",
	  "messages": [
	    {"role": "user", "content": [{"type": "text", "text": "hi"}]},
	    {"role": "assistant", "content": []},
	    {"role": "user", "content": []}
	  ]
	}`)

	got, err := translateAnthropicToGeminiInteractions(orig, anth)
	if err != nil {
		t.Fatalf("translate: %v", err)
	}

	want := decodeJSONMap(t, `{
	  "model": "gemini-3.8-flash",
	  "input": [{"type": "user_input", "content": [{"type": "text", "text": "hi"}]}]
	}`)
	assertSameJSON(t, "gemini request", want, got)
}

// TestGeminiRoundTrip_Stable is the invariant the pipeline relies on: what the
// adapter sends upstream parses back into the same internal request, so a
// second turn that replays the history keeps its shape.
func TestGeminiRoundTrip_Stable(t *testing.T) {
	first := decodeJSONMap(t, `{
	  "model": "gemini-3.8-flash",
	  "stream": false,
	  "system_instruction": "Working directory: /home/tester/proj",
	  "input": [
	    {"type": "user_input", "content": [{"type": "text", "text": "weather?"}]},
	    {"type": "model_output", "content": [{"type": "text", "text": "checking"}]},
	    {"type": "function_call", "id": "c1", "name": "get_weather", "arguments": {"location": "Paris"}},
	    {"type": "function_result", "name": "get_weather", "call_id": "c1",
	     "result": {"content": [{"type": "text", "text": "sunny"}]}},
	    {"type": "user_input", "content": [{"type": "text", "text": "and tomorrow?"}]}
	  ]
	}`)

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
}

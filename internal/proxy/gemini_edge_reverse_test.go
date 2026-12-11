package proxy

// Reverse-direction cases from the review: the client's own system instruction
// must not vanish, empty text parts must not reach the wire, a tool result that
// carries media must keep it, and a function tool the adapter cannot model must
// not be dropped because another one survived.

import "testing"

func TestTranslateAnthropicToGemini_KeepsClientSystemInstruction(t *testing.T) {
	// Shape the translator does not model: the reverse must leave it alone
	// instead of deleting the client's whole system prompt.
	orig := decodeJSONMap(t, `{
	  "model": "gemini-3.8-flash",
	  "system_instruction": {"parts": [{"text": "Working directory: /home/tester/proj"}]}
	}`)
	anth := decodeJSONMap(t, `{
	  "model": "gemini-3.8-flash",
	  "messages": [{"role": "user", "content": [{"type": "text", "text": "hi"}]}]
	}`)

	got, err := translateAnthropicToGeminiInteractions(orig, anth)
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	if got["system_instruction"] == nil {
		t.Fatal("client system_instruction was deleted although the adapter produced none")
	}
}

func TestTranslateAnthropicToGemini_SkipsEmptyText(t *testing.T) {
	orig := decodeJSONMap(t, `{"model": "gemini-3.8-flash"}`)
	anth := decodeJSONMap(t, `{
	  "model": "gemini-3.8-flash",
	  "messages": [
	    {"role": "user", "content": [{"type": "text", "text": ""}, {"type": "text", "text": "real"}]},
	    {"role": "assistant", "content": [{"type": "text", "text": ""}]}
	  ]
	}`)

	got, err := translateAnthropicToGeminiInteractions(orig, anth)
	if err != nil {
		t.Fatalf("translate: %v", err)
	}

	steps, _ := got["input"].([]any)
	if len(steps) != 1 {
		t.Fatalf("input has %d steps, want 1 (the empty assistant turn must vanish): %v", len(steps), steps)
	}
	step, _ := steps[0].(map[string]any)
	content, _ := step["content"].([]any)
	if len(content) != 1 {
		t.Fatalf("content has %d parts, want only the non-empty text: %v", len(content), content)
	}
}

func TestTranslateAnthropicToGemini_ResultKeepsMediaAndError(t *testing.T) {
	orig := decodeJSONMap(t, `{"model": "gemini-3.8-flash"}`)
	anth := decodeJSONMap(t, `{
	  "model": "gemini-3.8-flash",
	  "messages": [
	    {"role": "assistant", "content": [
	      {"type": "tool_use", "id": "c1", "name": "read", "input": {}}
	    ]},
	    {"role": "user", "content": [
	      {"type": "tool_result", "tool_use_id": "c1", "is_error": true, "content": [
	        {"type": "text", "text": "partial"},
	        {"type": "image", "source": {"type": "base64", "media_type": "image/png", "data": "QUJD"}}
	      ]}
	    ]}
	  ]
	}`)

	got, err := translateAnthropicToGeminiInteractions(orig, anth)
	if err != nil {
		t.Fatalf("translate: %v", err)
	}

	steps, _ := got["input"].([]any)
	if len(steps) != 2 {
		t.Fatalf("input = %v", steps)
	}
	resultStep, _ := steps[1].(map[string]any)
	if resultStep["is_error"] != true {
		t.Errorf("is_error lost: %v", resultStep)
	}
	result, _ := resultStep["result"].(map[string]any)
	content, _ := result["content"].([]any)
	if len(content) != 2 {
		t.Fatalf("result content = %v, want text + image", content)
	}
	if image, _ := content[1].(map[string]any); image["type"] != "image" || image["data"] != "QUJD" {
		t.Errorf("image part lost: %v", content[1])
	}
}

func TestTranslateAnthropicToGemini_KeepsUnmatchedOriginalFunctionTools(t *testing.T) {
	// A nameless function tool cannot be modeled, so it never reaches anthReq.
	// It must still be forwarded, on its own name, next to the modeled tool.
	orig := decodeJSONMap(t, `{
	  "model": "gemini-3.8-flash",
	  "tools": [
	    {"type": "function", "parameters": {"type": "object"}},
	    {"type": "function", "name": "read", "parameters": {"type": "object"}},
	    {"type": "google_search"}
	  ]
	}`)
	anth := decodeJSONMap(t, `{
	  "model": "gemini-3.8-flash",
	  "messages": [{"role": "user", "content": [{"type": "text", "text": "hi"}]}],
	  "tools": [{"name": "read", "input_schema": {"type": "object"}}]
	}`)

	got, err := translateAnthropicToGeminiInteractions(orig, anth)
	if err != nil {
		t.Fatalf("translate: %v", err)
	}

	tools, _ := got["tools"].([]any)
	names := map[string]bool{}
	for _, item := range tools {
		tool, _ := item.(map[string]any)
		if name, _ := tool["name"].(string); name != "" {
			names[name] = true
		}
	}
	if !names["read"] {
		t.Errorf("modeled tool lost: %v", tools)
	}
	if len(tools) != 3 {
		t.Errorf("tools = %v, want the nameless function, google_search and read", tools)
	}
}

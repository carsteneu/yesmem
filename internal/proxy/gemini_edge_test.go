package proxy

// Shapes the first version of the adapter got wrong. Each case here came out of
// the review: a function_result without a call id, a result that carries more
// than text, and a system instruction in the object form.

import "testing"

func TestTranslateGeminiToAnthropic_FunctionResultWithoutCallID(t *testing.T) {
	body := decodeJSONMap(t, `{
	  "model": "gemini-3.8-flash",
	  "input": [
	    {"type": "user_input", "content": [{"type": "text", "text": "weather?"}]},
	    {"type": "function_call", "name": "get_weather", "arguments": {"location": "Paris"}},
	    {"type": "function_result", "name": "get_weather",
	     "result": {"content": [{"type": "text", "text": "sunny"}]}}
	  ]
	}`)

	got, err := translateGeminiInteractionsToAnthropic(body)
	if err != nil {
		t.Fatalf("translate: %v", err)
	}

	messages, _ := got["messages"].([]any)
	assistant, _ := messages[1].(map[string]any)
	blocks, _ := assistant["content"].([]any)
	call, _ := blocks[len(blocks)-1].(map[string]any)
	callID, _ := call["id"].(string)
	if callID == "" {
		t.Fatal("function_call without an id got no synthesized id")
	}

	user, _ := messages[2].(map[string]any)
	userBlocks, _ := user["content"].([]any)
	result, _ := userBlocks[0].(map[string]any)
	if got := result["tool_use_id"]; got != callID {
		t.Errorf("tool_use_id = %v, want %q: an id-less result must be paired with its call, "+
			"otherwise validateToolPairs drops it", got, callID)
	}
}

func TestTranslateGeminiToAnthropic_KeepsResultErrorAndImages(t *testing.T) {
	body := decodeJSONMap(t, `{
	  "model": "gemini-3.8-flash",
	  "input": [
	    {"type": "user_input", "content": [{"type": "text", "text": "read that"}]},
	    {"type": "function_call", "id": "c1", "name": "read", "arguments": {}},
	    {"type": "function_result", "name": "read", "call_id": "c1", "is_error": true,
	     "result": {"content": [
	       {"type": "text", "text": "partial"},
	       {"type": "image", "data": "QUJD", "mime_type": "image/png"}
	     ]}}
	  ]
	}`)

	got, err := translateGeminiInteractionsToAnthropic(body)
	if err != nil {
		t.Fatalf("translate: %v", err)
	}

	messages, _ := got["messages"].([]any)
	user, _ := messages[2].(map[string]any)
	blocks, _ := user["content"].([]any)
	result, _ := blocks[0].(map[string]any)

	if result["is_error"] != true {
		t.Errorf("is_error flag lost: %+v", result)
	}
	content, ok := result["content"].([]any)
	if !ok {
		t.Fatalf("non-text result content must be kept as blocks, got %T: %v", result["content"], result["content"])
	}
	if len(content) != 2 {
		t.Fatalf("content has %d blocks, want 2: %v", len(content), content)
	}
	if b, _ := content[1].(map[string]any); b["type"] != "image" {
		t.Errorf("image part lost: %v", content[1])
	}
}

func TestTranslateGeminiToAnthropic_SystemInstructionObject(t *testing.T) {
	body := decodeJSONMap(t, `{
	  "model": "gemini-3.8-flash",
	  "system_instruction": {"parts": [{"text": "first"}, {"text": "second"}]},
	  "input": "hi"
	}`)

	got, err := translateGeminiInteractionsToAnthropic(body)
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	system, _ := got["system"].([]any)
	if len(system) != 1 {
		t.Fatalf("system = %v", got["system"])
	}
	block, _ := system[0].(map[string]any)
	if block["text"] != "first\nsecond" {
		t.Errorf("system text = %v, want the parts joined", block["text"])
	}
}

func TestTranslateGeminiToAnthropic_SystemInputStaysOpaque(t *testing.T) {
	body := decodeJSONMap(t, `{
	  "model": "gemini-3.8-flash",
	  "input": [
	    {"type": "user_input", "content": [{"type": "text", "text": "hi"}]},
	    {"type": "system_input", "content": [{"type": "text", "text": "mid-conversation rule"}]}
	  ]
	}`)

	got, err := translateGeminiInteractionsToAnthropic(body)
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	messages, _ := got["messages"].([]any)
	last, _ := messages[len(messages)-1].(map[string]any)
	blocks, _ := last["content"].([]any)
	// The step shares its role with the user turn before it, so it sits at the end
	// of that turn's block list rather than in a message of its own.
	block, _ := blocks[len(blocks)-1].(map[string]any)
	if block["type"] != geminiBlockStep {
		t.Fatalf("system_input must survive as an opaque step, got %v", block)
	}
	raw, _ := block["raw"].(map[string]any)
	if raw["type"] != "system_input" {
		t.Errorf("opaque step lost its type: %v", raw)
	}
}

package proxy

// Adapter for the Gemini Interactions API (/v1beta/interactions), the wire
// format opencode's google provider speaks. The proxy pipeline works on the
// Anthropic message shape internally, so this file translates the request in
// and gemini_reverse.go translates it back out.
//
// Nothing is dropped silently: steps the adapter does not model (thought steps
// with their signatures, server-side tool steps) travel through the pipeline as
// opaque "_gemini_step" blocks and are re-emitted verbatim, and unknown content
// parts do the same as "_gemini_content".

import (
	"encoding/json"
	"fmt"
	"strings"
)

const (
	geminiBlockStep    = "_gemini_step"
	geminiBlockContent = "_gemini_content"
)

// geminiStepType maps a step's "type" to the role it occupies in the internal
// conversation: user turns carry user_input and tool results, model turns carry
// model_output, tool calls and reasoning.
func geminiStepType(m map[string]any) (typ string, role string, ok bool) {
	typ, _ = m["type"].(string)
	switch {
	case typ == "":
		return "", "", false
	case typ == "user_input":
		return typ, "user", true
	case typ == "system_input":
		// A mid-conversation instruction has no internal equivalent: it keeps its
		// place in the conversation but travels as an opaque step (see below), so
		// its wire meaning survives the hop instead of becoming a user turn.
		return typ, "user", true
	case typ == "model_output", typ == "thought", typ == "function_call":
		return typ, "assistant", true
	case typ == "function_result":
		return typ, "user", true
	case strings.HasSuffix(typ, "_result"):
		return typ, "user", true
	case strings.HasSuffix(typ, "_call"):
		return typ, "assistant", true
	}
	return "", "", false
}

// looksLikeStepList reports whether the input array is a conversation (a list of
// steps) rather than the content of a single user turn.
func looksLikeStepList(arr []any) bool {
	if len(arr) == 0 {
		return false
	}
	for _, item := range arr {
		m, ok := item.(map[string]any)
		if !ok {
			return false
		}
		if _, _, isStep := geminiStepType(m); !isStep {
			return false
		}
	}
	return true
}

func translateGeminiInteractionsToAnthropic(body map[string]any) (map[string]any, error) {
	req := map[string]any{}

	if model, _ := body["model"].(string); model != "" {
		req["model"] = model
	}
	if stream, _ := body["stream"].(bool); stream {
		req["stream"] = true
	}
	if sys := geminiSystemText(body["system_instruction"]); strings.TrimSpace(sys) != "" {
		req["system"] = []any{map[string]any{"type": "text", "text": sys}}
	}
	if gen, ok := body["generation_config"].(map[string]any); ok {
		applyGeminiGenerationConfig(req, gen)
	}
	if tools := geminiToolsToAnthropic(body["tools"]); len(tools) > 0 {
		req["tools"] = tools
	}

	messages, err := geminiInputToMessages(body["input"])
	if err != nil {
		return nil, err
	}
	req["messages"] = messages
	return req, nil
}

// geminiSystemText reads the system instruction in the documented string form and
// in the object form ({"parts":[{"text":…}]}), so a shape the adapter does not
// model cannot silently cost the client its system prompt.
func geminiSystemText(v any) string {
	switch s := v.(type) {
	case string:
		return s
	case map[string]any:
		for _, key := range []string{"parts", "content"} {
			parts, ok := s[key].([]any)
			if !ok {
				continue
			}
			var texts []string
			for _, item := range parts {
				part, ok := item.(map[string]any)
				if !ok {
					continue
				}
				if text, _ := part["text"].(string); text != "" {
					texts = append(texts, text)
				}
			}
			if len(texts) > 0 {
				return strings.Join(texts, "\n")
			}
		}
	}
	return ""
}

func applyGeminiGenerationConfig(req, gen map[string]any) {
	if v, ok := gen["max_output_tokens"]; ok {
		req["max_tokens"] = v
	}
	if v, ok := gen["temperature"]; ok {
		req["temperature"] = v
	}
	if v, ok := gen["top_p"]; ok {
		req["top_p"] = v
	}
	if v, ok := gen["stop_sequences"]; ok {
		req["stop_sequences"] = v
	}
}

func geminiInputToMessages(input any) ([]any, error) {
	switch v := input.(type) {
	case string:
		if strings.TrimSpace(v) == "" {
			return nil, fmt.Errorf("gemini adapter: empty input")
		}
		return []any{map[string]any{
			"role":    "user",
			"content": []any{map[string]any{"type": "text", "text": v}},
		}}, nil

	case []any:
		if len(v) == 0 {
			return nil, fmt.Errorf("gemini adapter: empty input")
		}
		if looksLikeStepList(v) {
			return geminiStepsToMessages(v)
		}
		blocks := geminiContentToBlocks(v)
		if len(blocks) == 0 {
			return nil, fmt.Errorf("gemini adapter: input carries no content")
		}
		return []any{map[string]any{"role": "user", "content": blocks}}, nil

	case nil:
		return nil, fmt.Errorf("gemini adapter: no input")
	}
	return nil, fmt.Errorf("gemini adapter: unsupported input shape %T", input)
}

// geminiStepsToMessages walks the step list and buffers blocks per role, so a
// model_output step followed by a function_call step becomes one assistant turn
// with a text block and a tool_use block — the shape the pipeline (and Anthropic
// pair validation) expects.
func geminiStepsToMessages(steps []any) ([]any, error) {
	// Calls and results are paired by id. The wire allows a call without one, and
	// validateToolPairs drops a result whose id has no matching tool_use — taking
	// the tool output with it. So the ids are settled first: a call without an id
	// gets a synthesized one, and a result without a call_id inherits the id of
	// the most recent call with the same function name.
	stepIDs := geminiStepIDs(steps)

	var messages []any
	var curRole string
	var curBlocks []any

	flush := func() {
		if len(curBlocks) == 0 {
			return
		}
		messages = append(messages, map[string]any{"role": curRole, "content": curBlocks})
		curBlocks = nil
	}

	for i, item := range steps {
		step, _ := item.(map[string]any)
		typ, role, ok := geminiStepType(step)
		if !ok {
			continue
		}
		if role != curRole {
			flush()
			curRole = role
		}

		switch typ {
		case "user_input", "model_output":
			curBlocks = append(curBlocks, geminiContentToBlocks(step["content"])...)

		case "function_call":
			name, _ := step["name"].(string)
			input, _ := step["arguments"].(map[string]any)
			if input == nil {
				input = map[string]any{}
			}
			curBlocks = append(curBlocks, map[string]any{
				"type": "tool_use", "id": stepIDs[i], "name": name, "input": input,
			})

		case "function_result":
			name, _ := step["name"].(string)
			block := map[string]any{
				"type":        "tool_result",
				"tool_use_id": stepIDs[i],
				"content":     geminiResultContent(step["result"]),
			}
			if name != "" {
				block[geminiBlockName] = name
			}
			if geminiResultIsError(step) {
				block["is_error"] = true
			}
			curBlocks = append(curBlocks, block)

		default:
			// Thought steps (with their signatures), system_input and server-side
			// tool steps are preserved as they arrived: rewriting them would lose
			// the reasoning or the meaning the model needs to continue its turn.
			curBlocks = append(curBlocks, map[string]any{"type": geminiBlockStep, "raw": step})
		}
	}
	flush()

	if len(messages) == 0 {
		return nil, fmt.Errorf("gemini adapter: no usable steps in input")
	}
	return messages, nil
}

// geminiStepIDs settles the call id of every function step before the walk.
// Index i holds the id used for steps[i] (empty for other step types).
func geminiStepIDs(steps []any) map[int]string {
	ids := make(map[int]string, len(steps))
	lastByName := map[string]string{}
	for i, item := range steps {
		step, ok := item.(map[string]any)
		if !ok {
			continue
		}
		typ, _ := step["type"].(string)
		switch typ {
		case "function_call":
			id, _ := step["id"].(string)
			if id == "" {
				id = fmt.Sprintf("gemini_call_%d", i)
			}
			ids[i] = id
			if name, _ := step["name"].(string); name != "" {
				lastByName[name] = id
			}
		case "function_result":
			if id, _ := step["call_id"].(string); id != "" {
				ids[i] = id
				continue
			}
			if name, _ := step["name"].(string); name != "" {
				ids[i] = lastByName[name]
			}
		}
	}
	return ids
}

// geminiResultIsError reports a failed call. The flag sits on the step in the
// documented result shape and inside the result object in some builds; both are
// read, because dropping it makes a failure look like an empty success.
func geminiResultIsError(step map[string]any) bool {
	if v, _ := step["is_error"].(bool); v {
		return true
	}
	if result, ok := step["result"].(map[string]any); ok {
		if v, _ := result["is_error"].(bool); v {
			return true
		}
	}
	return false
}

// geminiBlockName carries the function name on a tool_result block: the
// Interactions API needs the name on the way back, and Anthropic's tool_result
// keeps only the call id.
const geminiBlockName = "_gemini_name"

// geminiContentToBlocks converts Interactions content parts to Anthropic blocks.
func geminiContentToBlocks(content any) []any {
	switch v := content.(type) {
	case string:
		if v == "" {
			return nil
		}
		return []any{map[string]any{"type": "text", "text": v}}

	case []any:
		var blocks []any
		for _, item := range v {
			part, ok := item.(map[string]any)
			if !ok {
				continue
			}
			switch typ, _ := part["type"].(string); typ {
			case "text":
				text, _ := part["text"].(string)
				blocks = append(blocks, map[string]any{"type": "text", "text": text})
			case "image":
				data, _ := part["data"].(string)
				mime, _ := part["mime_type"].(string)
				blocks = append(blocks, map[string]any{
					"type": "image",
					"source": map[string]any{
						"type": "base64", "media_type": mime, "data": data,
					},
				})
			default:
				blocks = append(blocks, map[string]any{"type": geminiBlockContent, "raw": part})
			}
		}
		return blocks
	}
	return nil
}

// geminiResultContent turns a function_result payload into the internal
// tool_result content: text stays a plain string, anything else (images, unknown
// parts) is kept as blocks so it survives the round trip, and a payload without
// the documented content list is encoded as JSON rather than dropped.
func geminiResultContent(result any) any {
	m, ok := result.(map[string]any)
	if !ok {
		if result == nil {
			return ""
		}
		encoded, err := json.Marshal(result)
		if err != nil {
			return ""
		}
		return string(encoded)
	}

	raw, has := m["content"]
	if !has {
		encoded, err := json.Marshal(m)
		if err != nil {
			return ""
		}
		return string(encoded)
	}

	blocks := geminiContentToBlocks(raw)
	allText := len(blocks) > 0
	var parts []string
	for _, block := range blocks {
		bm, ok := block.(map[string]any)
		if !ok || bm["type"] != "text" {
			allText = false
			break
		}
		if text, _ := bm["text"].(string); text != "" {
			parts = append(parts, text)
		}
	}
	if allText {
		return strings.Join(parts, "\n")
	}
	if len(blocks) > 0 {
		return blocks
	}
	return ""
}

// geminiToolsToAnthropic converts function tools to the internal tool shape.
// Non-function tools (google_search, code_execution, …) have no internal
// equivalent and are left out here; gemini_reverse.go re-emits the originals.
func geminiToolsToAnthropic(v any) []any {
	list, ok := v.([]any)
	if !ok {
		return nil
	}
	var tools []any
	for _, item := range list {
		tool, ok := item.(map[string]any)
		if !ok {
			continue
		}
		typ, _ := tool["type"].(string)
		if typ != "function" {
			continue
		}
		name, _ := tool["name"].(string)
		if name == "" {
			continue
		}
		entry := map[string]any{"name": name}
		if desc, ok := tool["description"].(string); ok && desc != "" {
			entry["description"] = desc
		}
		if params, ok := tool["parameters"]; ok {
			entry["input_schema"] = params
		}
		tools = append(tools, entry)
	}
	return tools
}

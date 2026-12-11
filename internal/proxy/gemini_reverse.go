package proxy

// Reverse of gemini_translate.go: internal Anthropic-shaped request back to the
// Gemini Interactions wire. The client's original body is the base, so every
// field the adapter does not model (store, previous_interaction_id,
// response_format, safety_settings, non-function tools, video_config, …)
// survives untouched.

import (
	"encoding/json"
	"strings"
)

func translateAnthropicToGeminiInteractions(orig, anthReq map[string]any) (map[string]any, error) {
	out := make(map[string]any, len(orig)+4)
	for k, v := range orig {
		out[k] = v
	}

	if model, _ := anthReq["model"].(string); model != "" {
		out["model"] = model
	}

	if sys := geminiSystemInstruction(anthReq); sys != "" {
		out["system_instruction"] = sys
	} else if _, had := orig["system_instruction"]; !had {
		delete(out, "system_instruction")
	}

	out["input"] = geminiStepsFromMessages(anthReq)

	if tools, ok := geminiToolsFromAnthropic(orig, anthReq); ok {
		out["tools"] = tools
	} else {
		delete(out, "tools")
	}

	if gen, ok := geminiGenerationConfigFrom(orig, anthReq); ok {
		out["generation_config"] = gen
	} else {
		delete(out, "generation_config")
	}

	// Streaming is the client's choice and the pipeline never changes it: only a
	// value the internal request actually carries is written back.
	if stream, _ := anthReq["stream"].(bool); stream {
		out["stream"] = true
	} else if _, had := orig["stream"]; !had {
		delete(out, "stream")
	}
	return out, nil
}

// geminiSystemInstruction joins the system blocks — the client prompt the
// pipeline replaced, the injected briefing, the codemap — into the single string
// the Interactions API accepts.
func geminiSystemInstruction(anthReq map[string]any) string {
	blocks, _ := anthReq["system"].([]any)
	var parts []string
	for _, block := range blocks {
		bm, ok := block.(map[string]any)
		if !ok {
			continue
		}
		if typ, _ := bm["type"].(string); typ != "text" {
			continue
		}
		if text, _ := bm["text"].(string); text != "" {
			parts = append(parts, text)
		}
	}
	return strings.Join(parts, "\n\n")
}

// geminiStepsFromMessages rebuilds the step list. Within one turn, text becomes a
// user_input/model_output step and tool blocks become dedicated function_call and
// function_result steps, in the order the blocks appear.
func geminiStepsFromMessages(anthReq map[string]any) []any {
	messages, _ := anthReq["messages"].([]any)

	callNames := make(map[string]string)
	for _, msg := range messages {
		m, ok := msg.(map[string]any)
		if !ok {
			continue
		}
		if role, _ := m["role"].(string); role != "assistant" {
			continue
		}
		for _, block := range blocksOf(m) {
			bm, ok := block.(map[string]any)
			if !ok {
				continue
			}
			if typ, _ := bm["type"].(string); typ != "tool_use" {
				continue
			}
			id, _ := bm["id"].(string)
			name, _ := bm["name"].(string)
			if id != "" && name != "" {
				callNames[id] = name
			}
		}
	}

	var steps []any
	for _, msg := range messages {
		m, ok := msg.(map[string]any)
		if !ok {
			continue
		}
		role, _ := m["role"].(string)
		if role != "assistant" && role != "user" {
			continue
		}

		stepType := "user_input"
		if role == "assistant" {
			stepType = "model_output"
		}

		var pending []any
		flush := func() {
			if len(pending) == 0 {
				return
			}
			steps = append(steps, map[string]any{"type": stepType, "content": pending})
			pending = nil
		}

		for _, block := range blocksOf(m) {
			bm, ok := block.(map[string]any)
			if !ok {
				continue
			}
			typ, _ := bm["type"].(string)

			switch typ {
			case "text":
				text, _ := bm["text"].(string)
				if text == "" {
					continue
				}
				pending = append(pending, map[string]any{"type": "text", "text": text})

			case "image":
				part := map[string]any{"type": "image"}
				if source, ok := bm["source"].(map[string]any); ok {
					part["data"] = source["data"]
					part["mime_type"] = source["media_type"]
				}
				pending = append(pending, part)

			case "tool_use":
				flush()
				id, _ := bm["id"].(string)
				name, _ := bm["name"].(string)
				input, _ := bm["input"].(map[string]any)
				if input == nil {
					input = map[string]any{}
				}
				steps = append(steps, map[string]any{
					"type": "function_call", "id": id, "name": name, "arguments": input,
				})

			case "tool_result":
				flush()
				callID, _ := bm["tool_use_id"].(string)
				name, _ := bm[geminiBlockName].(string)
				if name == "" {
					name = callNames[callID]
				}
				step := map[string]any{
					"type":    "function_result",
					"name":    name,
					"call_id": callID,
					"result": map[string]any{
						"content": geminiResultWireContent(bm["content"]),
					},
				}
				if isError, _ := bm["is_error"].(bool); isError {
					step["is_error"] = true
				}
				steps = append(steps, step)

			case geminiBlockContent:
				if raw, ok := bm["raw"]; ok {
					pending = append(pending, raw)
				}

			case geminiBlockStep:
				flush()
				if raw, ok := bm["raw"]; ok {
					steps = append(steps, raw)
				}
			}
		}
		flush()
	}
	return steps
}

func blocksOf(m map[string]any) []any {
	switch c := m["content"].(type) {
	case string:
		if c == "" {
			return nil
		}
		return []any{map[string]any{"type": "text", "text": c}}
	case []any:
		return c
	}
	return nil
}

// geminiResultWireContent renders internal tool_result content as the Interactions
// content list. Text and images survive; anything else is encoded as text so the
// model still sees it.
func geminiResultWireContent(content any) []any {
	switch c := content.(type) {
	case string:
		return []any{map[string]any{"type": "text", "text": c}}
	case []any:
		var parts []any
		for _, block := range c {
			bm, ok := block.(map[string]any)
			if !ok {
				continue
			}
			switch typ, _ := bm["type"].(string); typ {
			case "text":
				text, _ := bm["text"].(string)
				if text == "" {
					continue
				}
				parts = append(parts, map[string]any{"type": "text", "text": text})
			case "image":
				source, _ := bm["source"].(map[string]any)
				part := map[string]any{"type": "image"}
				if source != nil {
					part["data"] = source["data"]
					part["mime_type"] = source["media_type"]
				}
				parts = append(parts, part)
			case geminiBlockContent:
				if raw, ok := bm["raw"]; ok {
					parts = append(parts, raw)
				}
			default:
				if encoded, err := json.Marshal(bm); err == nil {
					parts = append(parts, map[string]any{"type": "text", "text": string(encoded)})
				}
			}
		}
		if len(parts) == 0 {
			parts = append(parts, map[string]any{"type": "text", "text": ""})
		}
		return parts
	case nil:
		return []any{map[string]any{"type": "text", "text": ""}}
	}
	if encoded, err := json.Marshal(content); err == nil {
		return []any{map[string]any{"type": "text", "text": string(encoded)}}
	}
	return []any{map[string]any{"type": "text", "text": ""}}
}

// geminiToolsFromAnthropic rebuilds the tool list: non-function tools come from
// the client's body unchanged, function tools from the (possibly rewritten)
// internal list. An original function tool without a modeled counterpart — no
// name, or a name the pipeline no longer carries — is forwarded as it arrived,
// so a tool the adapter cannot model is never dropped because another one
// survived. The second return value is false when no tool remains.
func geminiToolsFromAnthropic(orig, anthReq map[string]any) ([]any, bool) {
	origTools, _ := orig["tools"].([]any)

	var tools []any
	for _, item := range origTools {
		tool, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if typ, _ := tool["type"].(string); typ != "function" {
			tools = append(tools, tool)
		}
	}

	modeled := map[string]bool{}
	if list, ok := anthReq["tools"].([]any); ok {
		for _, item := range list {
			tool, ok := item.(map[string]any)
			if !ok {
				continue
			}
			name, _ := tool["name"].(string)
			if name == "" {
				continue
			}
			entry := map[string]any{"type": "function", "name": name}
			if desc, ok := tool["description"].(string); ok && desc != "" {
				entry["description"] = desc
			}
			if schema, ok := tool["input_schema"]; ok {
				entry["parameters"] = schema
			}
			modeled[name] = true
			tools = append(tools, entry)
		}
	}

	for _, item := range origTools {
		tool, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if typ, _ := tool["type"].(string); typ != "function" {
			continue
		}
		name, _ := tool["name"].(string)
		if name != "" && modeled[name] {
			continue
		}
		tools = append(tools, tool)
	}

	if len(tools) == 0 {
		return nil, false
	}
	return tools, true
}

// geminiGenerationConfigFrom keeps the client's generation config (thinking
// level, response modalities, …) and applies the values the pipeline may have
// changed on the internal request.
func geminiGenerationConfigFrom(orig, anthReq map[string]any) (map[string]any, bool) {
	gen := map[string]any{}
	if existing, ok := orig["generation_config"].(map[string]any); ok {
		for k, v := range existing {
			gen[k] = v
		}
	}
	if v, ok := anthReq["max_tokens"]; ok {
		gen["max_output_tokens"] = v
	}
	if v, ok := anthReq["temperature"]; ok {
		gen["temperature"] = v
	}
	if v, ok := anthReq["top_p"]; ok {
		gen["top_p"] = v
	}
	if v, ok := anthReq["stop_sequences"]; ok {
		gen["stop_sequences"] = v
	}
	if len(gen) == 0 {
		return nil, false
	}
	return gen, true
}

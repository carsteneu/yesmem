package proxy

import (
	"encoding/json"
	"fmt"
	"strings"
)

// translateResponsesToAnthropic converts an OpenAI Responses API request (map[string]any)
// to Anthropic internal format for the compression pipeline.
// Mapping: instructions → system[], input items → messages[],
// function_call → assistant tool_use, function_call_output → user tool_result.
//
// OpenCode on GPT-6 sends its system prompt as a leading developer message in
// input[] (top-level instructions are not prompt-cached there) and lowers
// freeform tools as custom_tool_call items. Both shapes are mapped into the
// same internal forms the chat-completions path produces, with marker fields
// (_responses_*) recording the wire shape so the reverse translation can
// reproduce it exactly. Non-message items (reasoning, compaction, …) ride
// along as passthrough markers instead of becoming fake empty user messages.
func translateResponsesToAnthropic(req map[string]any) (map[string]any, error) {
	anthReq := map[string]any{}

	// Pass through scalar params
	for _, key := range []string{"model", "stream"} {
		if v, ok := req[key]; ok {
			anthReq[key] = v
		}
	}
	if v, ok := req["max_output_tokens"]; ok {
		anthReq["max_tokens"] = v
	}
	if v, ok := req["temperature"]; ok {
		anthReq["temperature"] = v
	}
	if v, ok := req["top_p"]; ok {
		anthReq["top_p"] = v
	}
	if v, ok := req["metadata"]; ok {
		anthReq["metadata"] = v
	}

	// instructions → system[]
	hasInstructions := false
	if instructions, ok := req["instructions"].(string); ok && instructions != "" {
		anthReq["system"] = []any{
			map[string]any{"type": "text", "text": instructions},
		}
		anthReq["_responses_system_origin"] = "instructions"
		hasInstructions = true
	}

	// input → messages
	var messages []any
	switch input := req["input"].(type) {
	case string:
		messages = append(messages, map[string]any{"role": "user", "content": input})
	case []any:
		msgs, hoisted := translateResponsesInputItems(input, hasInstructions)
		messages = msgs
		if hoisted != nil {
			anthReq["system"] = hoisted
			anthReq["_responses_system_origin"] = "developer"
		}
	default:
		return nil, fmt.Errorf("unsupported input type: %T", req["input"])
	}
	anthReq["messages"] = messages

	// tools: parameters → input_schema
	if tools, ok := req["tools"].([]any); ok {
		var anthTools []any
		for _, tool := range tools {
			tm, ok := tool.(map[string]any)
			if !ok {
				continue
			}
			toolType, _ := tm["type"].(string)
			switch toolType {
			case "function":
				anthTools = append(anthTools, map[string]any{
					"name":         tm["name"],
					"description":  tm["description"],
					"input_schema": tm["parameters"],
				})
			case "custom":
				// Freeform tools (Code Mode execute, apply_patch) have no JSON
				// schema; the raw format rides along so the pipeline still sees
				// the tool name and the tool's size.
				anthTools = append(anthTools, map[string]any{
					"name":         tm["name"],
					"description":  tm["description"],
					"input_schema": map[string]any{"_responses_custom_format": tm["format"]},
				})
			default:
				// Non-function tools (code_interpreter, file_search, etc.)
				// have no name field — skip Anthropic conversion, stash for passthrough
				continue
			}
		}
		anthReq["tools"] = anthTools
		// Stash original tools for reverse translation passthrough
		anthReq["_original_tools"] = tools
	}

	return anthReq, nil
}

// responsesItemType returns the wire type of one input item, "" for plain
// role-only messages ({role, content} without a type field).
func responsesItemType(im map[string]any) string {
	t, _ := im["type"].(string)
	return t
}

// isResponsesPassthroughType reports whether an input item is a non-message
// wire item that must survive the round-trip verbatim and in place: reasoning
// and compaction state, mid-conversation tool updates, and hosted tool calls.
func isResponsesPassthroughType(itemType string) bool {
	switch itemType {
	case "reasoning", "compaction", "configuration_update", "additional_tools",
		"web_search_call", "file_search_call", "code_interpreter_call", "mcp_call",
		"computer_call", "web_search_preview_call", "image_generation_call",
		"local_shell_call", "shell_call", "apply_patch_call",
		"mcp_list_tools", "mcp_approval_request", "mcp_approval_response":
		return true
	}
	return false
}

// translateResponsesInputItems converts Responses API input items to Anthropic
// messages. It returns the messages plus, when a leading system/developer
// prompt was hoisted into system blocks, those blocks (nil otherwise).
//
// Hoisting applies only to the leading run, before the first user/assistant/
// tool item (a leading additional_tools item may precede the prompt). A
// developer message later in the conversation is a tool-update notice and
// stays in place. When top-level instructions were already supplied, nothing
// is hoisted: instructions win, exactly as before.
func translateResponsesInputItems(items []any, hasInstructions bool) ([]any, []any) {
	var messages []any
	var hoisted []any
	// call id → tool name, filled from the function_call items. The output item
	// names no tool, so the shell test (and with it the failure notice) needs the
	// name of the call it answers.
	toolNames := make(map[string]string)
	leading := !hasInstructions

	for i := 0; i < len(items); i++ {
		im, ok := items[i].(map[string]any)
		if !ok {
			continue
		}

		itemType := responsesItemType(im)
		role, _ := im["role"].(string)

		switch {
		case itemType == "function_call" || itemType == "custom_tool_call":
			leading = false
			// Consecutive calls of either kind form one assistant turn.
			var toolUses []any
			for i < len(items) {
				call, ok := items[i].(map[string]any)
				if !ok {
					break
				}
				callType := responsesItemType(call)
				if callType != "function_call" && callType != "custom_tool_call" {
					break
				}
				callID, _ := call["call_id"].(string)
				name, _ := call["name"].(string)
				if callID != "" && name != "" {
					toolNames[callID] = name
				}
				block := responsesCallToToolUse(call)
				toolUses = append(toolUses, block)
				i++
			}
			messages = append(messages, map[string]any{
				"role":    "assistant",
				"content": toolUses,
			})
			i--

		case itemType == "function_call_output" || itemType == "custom_tool_call_output":
			leading = false
			var toolResults []any
			for i < len(items) {
				call, ok := items[i].(map[string]any)
				if !ok {
					break
				}
				callType := responsesItemType(call)
				if callType != "function_call_output" && callType != "custom_tool_call_output" {
					break
				}
				result := responsesOutputToToolResult(call, toolNames)
				toolResults = append(toolResults, result)
				i++
			}
			messages = append(messages, map[string]any{
				"role":    "user",
				"content": toolResults,
			})
			i--

		case isResponsesPassthroughType(itemType):
			// Reasoning/compaction/tool-update/hosted items: preserved verbatim
			// in place. additional_tools before the prompt does not end the
			// leading run; every other passthrough item does.
			if itemType != "additional_tools" {
				leading = false
			}
			messages = append(messages, map[string]any{
				"_responses_passthrough": im,
			})

		case itemType == "message" || itemType == "" || role != "":
			if leading && (role == "system" || role == "developer") {
				// The client's system prompt (OpenCode on GPT-6 sends it as a
				// leading developer message so it prompt-caches). Hoist it
				// into system[] like instructions, recording the developer
				// role the way the chat-completions path records it.
				block := map[string]any{
					"type": "text",
					"text": responsesMessageText(im["content"]),
				}
				if role == "developer" {
					block["_openai_role"] = "developer"
				}
				hoisted = append(hoisted, block)
				continue
			}
			leading = false

			if role == "" {
				role = "user"
			}
			msg := map[string]any{"role": role}
			if meta := responsesMessageMeta(im); len(meta) > 0 {
				msg["_responses_msg"] = meta
			}
			msg["content"] = responsesContentToAnthropic(im["content"])
			messages = append(messages, msg)

		default:
			// Unknown item shape: keep it verbatim rather than inventing an
			// empty user turn. A future wire item then degrades to a no-op
			// passthrough instead of corrupting the history.
			leading = false
			messages = append(messages, map[string]any{
				"_responses_passthrough": im,
			})
		}
	}

	return messages, hoisted
}

// responsesCallToToolUse maps one function_call / custom_tool_call item to an
// Anthropic tool_use block. For a function call the JSON arguments become the
// input object, as before. For a custom call the raw string is preserved
// exactly under _responses_input; the pipeline input carries it as input.code
// when the raw text parses as a JSON object (a Code Mode script the detectors
// read under "code"), and as input._raw otherwise — either way the block
// counts its tokens and pairs by call_id.
func responsesCallToToolUse(call map[string]any) map[string]any {
	callID, _ := call["call_id"].(string)
	name, _ := call["name"].(string)

	block := map[string]any{
		"type": "tool_use",
		"id":   callID,
		"name": name,
	}
	// Optional wire fields ride along so the reverse translation restores them.
	for _, key := range []string{"id", "namespace", "status"} {
		if v, ok := call[key]; ok {
			block["_responses_"+key] = v
		}
	}

	if responsesItemType(call) == "custom_tool_call" {
		raw, _ := call["input"].(string)
		block["_responses_custom"] = true
		block["_responses_input"] = raw
		var parsed any
		if strings.TrimSpace(raw) != "" && json.Unmarshal([]byte(raw), &parsed) == nil {
			if obj, ok := parsed.(map[string]any); ok {
				block["input"] = obj
				return block
			}
		}
		block["input"] = map[string]any{"code": raw, "_raw": raw}
		return block
	}

	argsStr, _ := call["arguments"].(string)
	var argsObj any
	if json.Unmarshal([]byte(argsStr), &argsObj) != nil {
		argsObj = map[string]any{}
	}
	block["input"] = argsObj
	return block
}

// responsesOutputToToolResult maps one function_call_output /
// custom_tool_call_output item to an Anthropic tool_result block. A string
// output stays a string; an array output (input_text / input_image /
// input_file parts) keeps its structure — text parts become text blocks the
// pipeline reads, media parts ride along verbatim — and the original array is
// stashed so an untouched result goes back out byte-identical.
func responsesOutputToToolResult(call map[string]any, toolNames map[string]string) map[string]any {
	callID, _ := call["call_id"].(string)
	output := call["output"]

	result := map[string]any{
		"type":        "tool_result",
		"tool_use_id": callID,
	}
	if responsesItemType(call) == "custom_tool_call_output" {
		result["_responses_custom"] = true
	}

	var text string
	switch out := output.(type) {
	case string:
		result["content"] = out
		text = out
	case []any:
		var blocks []any
		var texts []string
		for _, part := range out {
			pm, ok := part.(map[string]any)
			if !ok {
				continue
			}
			if t, _ := pm["type"].(string); t == "input_text" || t == "output_text" {
				txt, _ := pm["text"].(string)
				texts = append(texts, txt)
				blocks = append(blocks, map[string]any{"type": "text", "text": txt})
			} else {
				blocks = append(blocks, part)
			}
		}
		if len(blocks) == 0 {
			result["content"] = ""
		} else {
			result["content"] = blocks
		}
		result["_responses_output"] = out
		text = strings.Join(texts, "\n")
	default:
		result["content"] = ""
	}

	// The Responses format has no error field on an output: a failed
	// shell call is only visible in the notice the client appends. Read
	// it here, or every error-driven signal (loop detection, fixation,
	// associatives) stays blind on this path.
	isShell := classifyLoopTool(toolNames[callID]) == loopToolShell
	explicit, _ := call["is_error"].(bool)
	markToolResultError(result, explicit || (isShell && openAIToolResultIsError(text)))
	return result
}

// responsesMessageText flattens a system/developer message's content (a plain
// string on this wire, defensively also an input_text array) to text.
func responsesMessageText(content any) string {
	switch c := content.(type) {
	case string:
		return c
	case []any:
		var parts []string
		for _, part := range c {
			if pm, ok := part.(map[string]any); ok {
				if txt, ok := pm["text"].(string); ok {
					parts = append(parts, txt)
				}
			}
		}
		return strings.Join(parts, "\n")
	default:
		return ""
	}
}

// responsesContentToAnthropic normalizes a message item's content for the
// pipeline: a plain string stays a string; input_text/output_text parts become
// text blocks; media parts (input_image/input_file/input_video) ride along
// verbatim. Unknown shapes are returned untouched.
func responsesContentToAnthropic(content any) any {
	switch c := content.(type) {
	case nil:
		return ""
	case string:
		return c
	case []any:
		var blocks []any
		for _, part := range c {
			pm, ok := part.(map[string]any)
			if !ok {
				blocks = append(blocks, part)
				continue
			}
			switch pm["type"] {
			case "input_text", "output_text", "text":
				txt, _ := pm["text"].(string)
				blocks = append(blocks, map[string]any{"type": "text", "text": txt})
			default:
				blocks = append(blocks, part)
			}
		}
		if len(blocks) == 0 {
			return ""
		}
		return blocks
	default:
		return content
	}
}

// responsesMessageMeta extracts the message attributes the Responses wire
// carries (id, status, phase, explicit type) so the reverse translation can
// restore them. Empty when the item carried none.
func responsesMessageMeta(im map[string]any) map[string]any {
	meta := map[string]any{}
	for _, key := range []string{"id", "status", "phase"} {
		if v, ok := im[key]; ok {
			meta[key] = v
		}
	}
	if t, _ := im["type"].(string); t == "message" {
		meta["type"] = "message"
	}
	return meta
}

// translateAnthropicToResponses converts Anthropic internal format back to
// OpenAI Responses API format for forwarding to OpenAI upstream.
// Reverse of translateResponsesToAnthropic.
//
// The system prompt goes back where it came from: a request that delivered it
// as a leading developer message (origin "developer") gets it back as a
// leading developer message in input[] — after a leading additional_tools
// item, matching the client's own layout — because GPT-6 does not prompt-cache
// top-level instructions. An instructions-origin request keeps instructions.
func translateAnthropicToResponses(anthReq map[string]any) (map[string]any, error) {
	resp := map[string]any{}

	// Pass through scalar params
	for _, key := range []string{"model", "stream"} {
		if v, ok := anthReq[key]; ok {
			resp[key] = v
		}
	}
	if v, ok := anthReq["max_tokens"]; ok {
		resp["max_output_tokens"] = v
	}
	if v, ok := anthReq["temperature"]; ok {
		resp["temperature"] = v
	}
	if v, ok := anthReq["top_p"]; ok {
		resp["top_p"] = v
	}
	if v, ok := anthReq["metadata"]; ok {
		resp["metadata"] = v
	}

	developerOrigin := anthReq["_responses_system_origin"] == "developer"

	messages, _ := anthReq["messages"].([]any)

	// Call-id → wire call kind, so an output's type follows the call it
	// answers. The reverse must never emit the mismatched pairings OpenAI
	// rejects (custom_tool_call + function_call_output or vice versa), even
	// when a client declared the tool custom but sent a function call.
	callKinds := responsesCallKinds(anthReq, messages)

	// messages → input items (system handling below decides instructions vs
	// leading developer message).
	var input []any
	toolCustom := responsesCustomToolNames(anthReq)

	for _, msg := range messages {
		m, ok := msg.(map[string]any)
		if !ok {
			continue
		}
		if raw, ok := m["_responses_passthrough"]; ok {
			input = append(input, raw)
			continue
		}
		role, _ := m["role"].(string)
		content := m["content"]

		// A typed message (type/message with id/status/phase markers) reverses
		// as ONE typed item holding all its parts — text as input_text /
		// output_text, media parts verbatim — unless the pipeline put tool
		// blocks in it, which travel as their own items as below.
		if meta, ok := m["_responses_msg"].(map[string]any); ok {
			if _, typed := meta["type"].(string); typed && !responsesContentHasToolBlocks(content) {
				input = append(input, responsesTypedMessageItem(m, role, content, meta))
				continue
			}
		}

		// Check for content blocks (tool_use, tool_result)
		if blocks, ok := content.([]any); ok {
			for _, block := range blocks {
				bm, ok := block.(map[string]any)
				if !ok {
					continue
				}
				btype, _ := bm["type"].(string)

				switch btype {
				case "tool_use":
					input = append(input, toolUseToResponsesCall(bm, toolCustom))
				case "tool_result":
					input = append(input, toolResultToResponsesOutput(bm, callKinds))
				case "text":
					text, _ := bm["text"].(string)
					input = append(input, responsesMessageItem(m, role, text))
				default:
					// Media and other structured blocks ride along as message
					// parts; only a block that carries text contributes text.
					// Dropping them here would lose images/files a message
					// carries beside its tool blocks.
					if _, hasText := bm["text"]; hasText {
						text, _ := bm["text"].(string)
						input = append(input, responsesMessageItem(m, role, text))
					} else {
						input = append(input, responsesMediaMessageItem(m, role, bm))
					}
				}
			}
		} else {
			// Simple string content
			input = append(input, responsesMessageItem(m, role, content))
		}
	}

	// system[] → instructions, or a leading developer message.
	if sys, ok := anthReq["system"].([]any); ok && len(sys) > 0 {
		var parts []string
		for _, block := range sys {
			if bm, ok := block.(map[string]any); ok {
				if text, ok := bm["text"].(string); ok {
					parts = append(parts, text)
				}
			}
		}
		if len(parts) > 0 {
			joined := strings.Join(parts, "\n")
			if developerOrigin {
				dev := map[string]any{
					"type":    "message",
					"role":    "developer",
					"content": joined,
				}
				insertAt := 0
				if len(input) > 0 {
					if first, ok := input[0].(map[string]any); ok && first["type"] == "additional_tools" {
						insertAt = 1
					}
				}
				rest := make([]any, 0, len(input)+1)
				rest = append(rest, input[:insertAt]...)
				rest = append(rest, dev)
				rest = append(rest, input[insertAt:]...)
				input = rest
			} else {
				resp["instructions"] = joined
			}
		}
	}

	resp["input"] = input

	// tools: use original tools if stashed (preserves non-function tools like code_interpreter)
	if origTools, ok := anthReq["_original_tools"].([]any); ok {
		resp["tools"] = origTools
	} else if tools, ok := anthReq["tools"].([]any); ok {
		var respTools []any
		for _, tool := range tools {
			tm, ok := tool.(map[string]any)
			if !ok {
				continue
			}
			respTools = append(respTools, map[string]any{
				"type":        "function",
				"name":        tm["name"],
				"description": tm["description"],
				"parameters":  tm["input_schema"],
			})
		}
		resp["tools"] = respTools
	}

	return resp, nil
}

// responsesCustomToolNames returns the set of tool names the client declared
// as freeform (custom) tools. A tool_use for one of them must reverse as a
// custom_tool_call even when the pipeline created or rewrote the block,
// because OpenAI rejects a function_call for a custom tool (and vice versa).
func responsesCustomToolNames(anthReq map[string]any) map[string]bool {
	names := map[string]bool{}
	if orig, ok := anthReq["_original_tools"].([]any); ok {
		for _, tool := range orig {
			tm, ok := tool.(map[string]any)
			if !ok {
				continue
			}
			if tm["type"] == "custom" {
				if name, ok := tm["name"].(string); ok {
					names[name] = true
				}
			}
		}
	}
	return names
}

// toolUseToResponsesCall reverses one tool_use block to its wire call item.
func toolUseToResponsesCall(bm map[string]any, customTools map[string]bool) map[string]any {
	id, _ := bm["id"].(string)
	name, _ := bm["name"].(string)
	custom, _ := bm["_responses_custom"].(bool)
	if !custom && customTools[name] {
		custom = true
	}

	if custom {
		item := map[string]any{
			"type":    "custom_tool_call",
			"call_id": id,
			"name":    name,
		}
		if raw, ok := bm["_responses_input"].(string); ok {
			item["input"] = raw
		} else {
			item["input"] = responsesCustomRawInput(bm["input"])
		}
		for _, key := range []string{"id", "status"} {
			if v, ok := bm["_responses_"+key]; ok {
				item[key] = v
			}
		}
		return item
	}

	argsBytes, _ := json.Marshal(bm["input"])
	item := map[string]any{
		"type":      "function_call",
		"call_id":   id,
		"name":      name,
		"arguments": string(argsBytes),
	}
	for _, key := range []string{"id", "namespace", "status"} {
		if v, ok := bm["_responses_"+key]; ok {
			item[key] = v
		}
	}
	return item
}

// responsesCustomRawInput renders a pipeline-rewritten custom input back to
// its raw string: a {_raw: ...} wrapper unwraps, a {code: ...} object is the
// Code Mode script itself (the client sent it as a bare string), anything else
// is JSON.
func responsesCustomRawInput(input any) string {
	if obj, ok := input.(map[string]any); ok {
		if raw, ok := obj["_raw"].(string); ok && len(obj) == 1 {
			return raw
		}
		if code, ok := obj["code"].(string); ok {
			return code
		}
	}
	if s, ok := input.(string); ok {
		return s
	}
	data, _ := json.Marshal(input)
	return string(data)
}

// responsesCallKinds maps each call_id to its wire kind ("custom" or
// "function") as the reverse translation will emit it. The call side decides
// (marker first, then the declared tool kind); outputs follow their call.
func responsesCallKinds(anthReq map[string]any, messages []any) map[string]string {
	declared := responsesCustomToolNames(anthReq)
	kinds := map[string]string{}
	for _, msg := range messages {
		m, ok := msg.(map[string]any)
		if !ok {
			continue
		}
		blocks, ok := m["content"].([]any)
		if !ok {
			continue
		}
		for _, block := range blocks {
			bm, ok := block.(map[string]any)
			if !ok || bm["type"] != "tool_use" {
				continue
			}
			id, _ := bm["id"].(string)
			name, _ := bm["name"].(string)
			custom, _ := bm["_responses_custom"].(bool)
			if custom || declared[name] {
				kinds[id] = "custom"
			} else {
				kinds[id] = "function"
			}
		}
	}
	return kinds
}

// toolResultToResponsesOutput reverses one tool_result block to its wire
// output item. An untouched array output (stashed at forward time) goes back
// as the same array; a result the pipeline rewrote (stubbed/compressed, so the
// joined text no longer matches the stash) goes out as a plain string. The
// output type follows the call it answers (callKinds), falling back to the
// block's own marker for results whose call left the history.
func toolResultToResponsesOutput(bm map[string]any, callKinds map[string]string) map[string]any {
	toolUseID, _ := bm["tool_use_id"].(string)
	custom, _ := bm["_responses_custom"].(bool)
	if kind, ok := callKinds[toolUseID]; ok {
		custom = kind == "custom"
	}
	outType := "function_call_output"
	if custom {
		outType = "custom_tool_call_output"
	}

	item := map[string]any{
		"type":    outType,
		"call_id": toolUseID,
	}
	if orig, ok := bm["_responses_output"].([]any); ok {
		if responsesArrayOutputUntouched(bm["content"], orig) {
			item["output"] = orig
			return item
		}
	}
	item["output"] = extractToolResultContent(bm["content"])
	return item
}

// responsesArrayOutputUntouched reports whether the pipeline left an array
// tool result alone: every current text block still carries the stashed part's
// text, in order, and no part was added or dropped. Media parts have no text
// to compare; a changed text part means the pipeline rewrote the result.
func responsesArrayOutputUntouched(content any, orig []any) bool {
	blocks, ok := content.([]any)
	if !ok {
		return false
	}
	var origTexts []string
	for _, part := range orig {
		if pm, ok := part.(map[string]any); ok {
			if txt, ok := pm["text"].(string); ok {
				origTexts = append(origTexts, txt)
			}
		}
	}
	var curTexts []string
	for _, b := range blocks {
		if bm, ok := b.(map[string]any); ok && bm["type"] == "text" {
			if txt, ok := bm["text"].(string); ok {
				curTexts = append(curTexts, txt)
			}
		}
	}
	if len(curTexts) != len(origTexts) {
		return false
	}
	for i := range origTexts {
		if curTexts[i] != origTexts[i] {
			return false
		}
	}
	return true
}

// responsesContentHasToolBlocks reports whether a message content carries
// tool_use/tool_result blocks, which reverse as separate wire items.
func responsesContentHasToolBlocks(content any) bool {
	blocks, ok := content.([]any)
	if !ok {
		return false
	}
	for _, b := range blocks {
		if bm, ok := b.(map[string]any); ok {
			if bm["type"] == "tool_use" || bm["type"] == "tool_result" {
				return true
			}
		}
	}
	return false
}

// responsesTypedMessageItem builds the single wire item for a typed message:
// system/developer messages carry a plain string content on this wire; user
// and assistant messages carry a content array (input_text / output_text for
// text parts, media parts verbatim) with id/status/phase restored.
func responsesTypedMessageItem(m map[string]any, role string, content any, meta map[string]any) map[string]any {
	item := map[string]any{
		"type": "message",
		"role": role,
	}
	for _, key := range []string{"id", "status", "phase"} {
		if v, ok := meta[key]; ok {
			item[key] = v
		}
	}
	if role == "system" || role == "developer" {
		item["content"] = contentTextString(content)
		return item
	}
	partType := "input_text"
	if role == "assistant" {
		partType = "output_text"
	}
	var parts []any
	switch c := content.(type) {
	case string:
		// An empty string here is the normalized form of an empty content
		// array (forward translation): keep it an empty array on the wire
		// instead of inventing an empty text part.
		if c != "" {
			parts = append(parts, map[string]any{"type": partType, "text": c})
		}
	case []any:
		for _, b := range c {
			bm, ok := b.(map[string]any)
			if !ok {
				continue
			}
			if bm["type"] == "text" {
				txt, _ := bm["text"].(string)
				parts = append(parts, map[string]any{"type": partType, "text": txt})
			} else {
				parts = append(parts, b)
			}
		}
	default:
		parts = append(parts, map[string]any{"type": partType, "text": ""})
	}
	if parts == nil {
		parts = []any{}
	}
	item["content"] = parts
	return item
}

// responsesMessageItem reverses one Anthropic message (or one text block of it
// within the block loop) to a Responses message item. Items that arrived as
// typed messages (type/message with id/status/phase markers) come back as
// typed messages with array content — input_text for user, output_text for
// assistant — and their attributes restored. Plain role-only messages keep
// the historical {role, content} shape existing callers/tests rely on.
func responsesMessageItem(m map[string]any, role string, content any) map[string]any {
	meta, hasMeta := m["_responses_msg"].(map[string]any)
	if hasMeta {
		if _, typed := meta["type"].(string); typed {
			text := contentTextString(content)
			partType := "input_text"
			if role == "assistant" {
				partType = "output_text"
			}
			item := map[string]any{
				"type":    "message",
				"role":    role,
				"content": []any{map[string]any{"type": partType, "text": text}},
			}
			for _, key := range []string{"id", "status", "phase"} {
				if v, ok := meta[key]; ok {
					item[key] = v
				}
			}
			return item
		}
	}
	return map[string]any{
		"role":    role,
		"content": content,
	}
}

// responsesMediaMessageItem wraps one structured (media) block of a message
// in a message item. Typed messages keep their attributes; plain messages
// keep the historical {role, content} shape with the block as content.
func responsesMediaMessageItem(m map[string]any, role string, block map[string]any) map[string]any {
	if meta, ok := m["_responses_msg"].(map[string]any); ok {
		if _, typed := meta["type"].(string); typed {
			item := map[string]any{
				"type":    "message",
				"role":    role,
				"content": []any{block},
			}
			for _, key := range []string{"id", "status", "phase"} {
				if v, ok := meta[key]; ok {
					item[key] = v
				}
			}
			return item
		}
	}
	return map[string]any{
		"role":    role,
		"content": []any{block},
	}
}

// contentTextString renders a message content value (string or text-block
// slice) as plain text for a typed message part.
func contentTextString(content any) string {
	switch c := content.(type) {
	case string:
		return c
	case []any:
		var parts []string
		for _, b := range c {
			if bm, ok := b.(map[string]any); ok {
				if txt, ok := bm["text"].(string); ok {
					parts = append(parts, txt)
				}
			}
		}
		return strings.Join(parts, "")
	default:
		return ""
	}
}

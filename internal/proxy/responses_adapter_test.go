package proxy

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The Responses adapter must round-trip OpenCode/GPT-6 freeform (custom) tools
// losslessly: a custom_tool_call becomes an Anthropic tool_use the pipeline can
// see (name, pairing id, token size, and — for Code Mode — the script under
// input.code), and it must come back as a custom_tool_call with the exact raw
// input string, never as a JSON-arguments function_call.

func TestResponsesAdapter_CustomToolCallBecomesVisibleToolUse(t *testing.T) {
	const script = `const r = await tools.yesmem.search({query:"whoami"}); return r;`
	reqJSON := `{
		"model": "gpt-6.3-astra",
		"input": [
			{"role": "user", "content": "run it"},
			{"type": "custom_tool_call", "id": "fc_1", "call_id": "call_exec1", "name": "execute", "input": "` + strings.ReplaceAll(script, `"`, `\"`) + `", "status": "completed"},
			{"type": "custom_tool_call_output", "call_id": "call_exec1", "output": "found it"},
			{"role": "user", "content": "thanks"}
		],
		"tools": [{"type": "custom", "name": "execute", "description": "Run JS", "format": {"type": "grammar", "syntax": "lark", "definition": "start: "}}]
	}`
	var req map[string]any
	if err := json.Unmarshal([]byte(reqJSON), &req); err != nil {
		t.Fatalf("fixture: %v", err)
	}

	anthReq, err := translateResponsesToAnthropic(req)
	if err != nil {
		t.Fatalf("translate: %v", err)
	}

	msgs, _ := anthReq["messages"].([]any)
	if len(msgs) != 4 {
		t.Fatalf("messages = %d, want 4 (user, assistant tool_use, user tool_result, user): %#v", len(msgs), msgs)
	}

	// The call is a real tool_use: pairing id, name, and the Code Mode script
	// under input.code (what detectReplPatternSuggestion and the loop detector
	// read for execute calls).
	assist, _ := msgs[1].(map[string]any)
	if assist["role"] != "assistant" {
		t.Fatalf("msg[1].role = %v, want assistant", assist["role"])
	}
	blocks, _ := assist["content"].([]any)
	if len(blocks) != 1 {
		t.Fatalf("msg[1] blocks = %d, want 1", len(blocks))
	}
	tu, _ := blocks[0].(map[string]any)
	if tu["type"] != "tool_use" || tu["id"] != "call_exec1" || tu["name"] != "execute" {
		t.Fatalf("tool_use = %#v, want type=tool_use id=call_exec1 name=execute", tu)
	}
	input, _ := tu["input"].(map[string]any)
	if input == nil {
		t.Fatalf("tool_use input = %#v, want the pipeline to see the script", tu["input"])
	}
	// Code Mode detectors read the script under input.code (JSON form) or the
	// preserved raw text; either way the exact script must be recoverable here
	// and the reverse translation below must not rewrap it.
	if code, _ := input["code"].(string); code != "" {
		if code != script {
			t.Fatalf("tool_use input.code = %q, want exact script", code)
		}
	} else if raw, _ := input["_raw"].(string); raw != script {
		t.Fatalf("tool_use input = %#v, want exact script recoverable (code or _raw)", tu["input"])
	}

	// The output is a paired tool_result carrying its text.
	resMsg, _ := msgs[2].(map[string]any)
	rblocks, _ := resMsg["content"].([]any)
	if len(rblocks) != 1 {
		t.Fatalf("msg[2] blocks = %d, want 1", len(rblocks))
	}
	tr, _ := rblocks[0].(map[string]any)
	if tr["type"] != "tool_result" || tr["tool_use_id"] != "call_exec1" || tr["content"] != "found it" {
		t.Fatalf("tool_result = %#v, want paired result with text", tr)
	}

	// The custom tool itself is visible to the pipeline.
	tools, _ := anthReq["tools"].([]any)
	foundExecute := false
	for _, tool := range tools {
		if tm, ok := tool.(map[string]any); ok && tm["name"] == "execute" {
			foundExecute = true
		}
	}
	if !foundExecute {
		t.Fatalf("anthropic tools missing execute: %#v", anthReq["tools"])
	}

	// Reverse translation emits custom_tool_call / custom_tool_call_output with
	// the exact raw input — OpenAI rejects a mismatched pairing.
	respReq, err := translateAnthropicToResponses(anthReq)
	if err != nil {
		t.Fatalf("reverse: %v", err)
	}
	inputBack, _ := respReq["input"].([]any)
	if len(inputBack) != 4 {
		t.Fatalf("reverse input = %d, want 4: %#v", len(inputBack), inputBack)
	}
	callBack, _ := inputBack[1].(map[string]any)
	if callBack["type"] != "custom_tool_call" {
		t.Fatalf("reverse[1].type = %v, want custom_tool_call", callBack["type"])
	}
	if callBack["call_id"] != "call_exec1" || callBack["name"] != "execute" {
		t.Fatalf("reverse call identity = %#v", callBack)
	}
	if callBack["input"] != script {
		t.Fatalf("reverse input = %q, want exact raw script %q", callBack["input"], script)
	}
	if callBack["id"] != "fc_1" || callBack["status"] != "completed" {
		t.Fatalf("reverse call optional fields = %#v, want id=fc_1 status=completed", callBack)
	}
	outBack, _ := inputBack[2].(map[string]any)
	if outBack["type"] != "custom_tool_call_output" || outBack["call_id"] != "call_exec1" || outBack["output"] != "found it" {
		t.Fatalf("reverse output = %#v, want custom_tool_call_output paired", outBack)
	}
}

func TestResponsesAdapter_CustomToolCallRawInputPreservedVerbatim(t *testing.T) {
	// A freeform input that is not JSON Code Mode (apply_patch grammar text)
	// must survive byte-exact; the pipeline view wraps it without losing it.
	const raw = "*** Begin Patch\n*** Update File: x.go\n@@\n-old\n+new\n*** End Patch"
	reqJSON := `{"model":"gpt-6.3-astra","input":[
		{"role":"user","content":"patch"},
		{"type":"custom_tool_call","call_id":"call_p1","name":"apply_patch","input":` + jsonQuote(raw) + `},
		{"type":"custom_tool_call_output","call_id":"call_p1","output":"applied"}
	]}`
	var req map[string]any
	if err := json.Unmarshal([]byte(reqJSON), &req); err != nil {
		t.Fatalf("fixture: %v", err)
	}
	anthReq, err := translateResponsesToAnthropic(req)
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	respReq, err := translateAnthropicToResponses(anthReq)
	if err != nil {
		t.Fatalf("reverse: %v", err)
	}
	items, _ := respReq["input"].([]any)
	if len(items) != 3 {
		t.Fatalf("reverse input = %d, want 3", len(items))
	}
	call, _ := items[1].(map[string]any)
	if call["type"] != "custom_tool_call" || call["input"] != raw {
		t.Fatalf("reverse call = %#v, want custom_tool_call with exact raw input", call)
	}
}

func TestResponsesAdapter_TypedMessageEmptyContentNotNull(t *testing.T) {
	reqJSON := `{"model":"gpt-6.3-astra","input":[
		{"type":"message","role":"assistant","id":"msg_e1","content":[]}
	]}`
	var req map[string]any
	if err := json.Unmarshal([]byte(reqJSON), &req); err != nil {
		t.Fatalf("fixture: %v", err)
	}
	anthReq, err := translateResponsesToAnthropic(req)
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	respReq, err := translateAnthropicToResponses(anthReq)
	if err != nil {
		t.Fatalf("reverse: %v", err)
	}
	items, _ := respReq["input"].([]any)
	if len(items) != 1 {
		t.Fatalf("reverse input = %d, want 1", len(items))
	}
	it, _ := items[0].(map[string]any)
	arr, isArr := it["content"].([]any)
	if !isArr {
		t.Fatalf("content = %#v (%T), want empty array, not null", it["content"], it["content"])
	}
	if len(arr) != 0 {
		t.Fatalf("content = %#v, want empty", arr)
	}
}

func TestResponsesAdapter_PassthroughMarkerCountedInTokens(t *testing.T) {
	// A large passthrough item must not be invisible to token accounting:
	// countContentTokens charges its marshalled size beyond the overhead.
	big := strings.Repeat("x", 4000)
	msgs := []any{
		map[string]any{"_responses_passthrough": map[string]any{"type": "reasoning", "id": "rs_1", "encrypted_content": big}},
	}
	tokenize := func(s string) int { return len(s) / 4 }
	if got := countContentTokens(msgs, tokenize); got < 900 {
		t.Fatalf("countContentTokens = %d, want >=900 (4000-byte marker counted)", got)
	}
}

func TestResponsesAdapter_MarkerBetweenCallAndOutputNoSyntheticDuplicate(t *testing.T) {
	// Consequence finding 1 (HIGH): a reasoning marker between a call and its
	// output must be transparent to validateToolPairs — no synthesized
	// duplicate result beside the real one.
	reqJSON := `{"model":"gpt-6.3-astra","input":[
		{"role":"user","content":"hi"},
		{"type":"custom_tool_call","call_id":"c1","name":"execute","input":"await tools.yesmem.search({});"},
		{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"enc"},
		{"type":"custom_tool_call_output","call_id":"c1","output":"done"}
	]}`
	var req map[string]any
	if err := json.Unmarshal([]byte(reqJSON), &req); err != nil {
		t.Fatalf("fixture: %v", err)
	}
	anthReq, err := translateResponsesToAnthropic(req)
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	msgs, _ := anthReq["messages"].([]any)
	fixed, repairs := validateToolPairs(msgs, nil)
	if repairs != 0 {
		t.Fatalf("validateToolPairs repairs = %d, want 0 (marker must be transparent)", repairs)
	}
	if len(fixed) != len(msgs) {
		t.Fatalf("validateToolPairs changed message count %d -> %d", len(msgs), len(fixed))
	}
	// And the loop detector still attributes the result across the marker.
	calls := extractRecentToolCalls(fixed, 12)
	if len(calls) != 1 || calls[0].Tool != "execute" {
		t.Fatalf("extractRecentToolCalls = %#v, want the execute call across the marker", calls)
	}
}

func TestResponsesAdapter_CustomDeclaredFunctionSentPairingConsistent(t *testing.T) {
	// Consequence finding 2: a tool declared custom but sent as function_call
	// must reverse as a consistent pair (both custom or both function) —
	// never the mismatched pairing upstream rejects.
	reqJSON := `{"model":"gpt-6.3-astra","input":[
		{"role":"user","content":"hi"},
		{"type":"function_call","call_id":"c1","name":"execute","arguments":"{\"code\":\"x\"}"},
		{"type":"function_call_output","call_id":"c1","output":"done"}
	],"tools":[{"type":"custom","name":"execute","description":"run"}]}`
	var req map[string]any
	if err := json.Unmarshal([]byte(reqJSON), &req); err != nil {
		t.Fatalf("fixture: %v", err)
	}
	anthReq, err := translateResponsesToAnthropic(req)
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	respReq, err := translateAnthropicToResponses(anthReq)
	if err != nil {
		t.Fatalf("reverse: %v", err)
	}
	items, _ := respReq["input"].([]any)
	if len(items) != 3 {
		t.Fatalf("reverse input = %d, want 3", len(items))
	}
	call, _ := items[1].(map[string]any)
	out, _ := items[2].(map[string]any)
	if call["type"] == "custom_tool_call" && out["type"] != "custom_tool_call_output" {
		t.Fatalf("mismatched pair: call=%v output=%v", call["type"], out["type"])
	}
	if call["type"] == "function_call" && out["type"] != "function_call_output" {
		t.Fatalf("mismatched pair: call=%v output=%v", call["type"], out["type"])
	}
}

func jsonQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestResponsesAdapter_ArrayToolOutputNotDropped(t *testing.T) {
	reqJSON := `{
		"model": "gpt-6.3-astra",
		"input": [
			{"role": "user", "content": "look"},
			{"type": "function_call", "call_id": "call_1", "name": "read", "arguments": "{\"path\":\"/tmp/a.png\"}"},
			{"type": "function_call_output", "call_id": "call_1", "output": [{"type": "input_text", "text": "a screenshot"}, {"type": "input_image", "image_url": "data:image/png;base64,AAAA"}]}
		]
	}`
	var req map[string]any
	if err := json.Unmarshal([]byte(reqJSON), &req); err != nil {
		t.Fatalf("fixture: %v", err)
	}
	anthReq, err := translateResponsesToAnthropic(req)
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	msgs, _ := anthReq["messages"].([]any)
	if len(msgs) != 3 {
		t.Fatalf("messages = %d, want 3", len(msgs))
	}
	resMsg, _ := msgs[2].(map[string]any)
	blocks, _ := resMsg["content"].([]any)
	tr, _ := blocks[0].(map[string]any)
	if tr["type"] != "tool_result" {
		t.Fatalf("block = %#v, want tool_result", tr)
	}
	// The text part must be readable by the pipeline (error detection, stubs,
	// token counting all read it via the extracted text).
	if got := extractToolResultContent(tr["content"]); !strings.Contains(got, "a screenshot") {
		t.Fatalf("tool_result text = %q, want it to contain the input_text part", got)
	}

	// Untouched, the array goes back out as an array.
	respReq, err := translateAnthropicToResponses(anthReq)
	if err != nil {
		t.Fatalf("reverse: %v", err)
	}
	items, _ := respReq["input"].([]any)
	if len(items) != 3 {
		t.Fatalf("reverse input = %d, want 3", len(items))
	}
	outItem, _ := items[2].(map[string]any)
	arr, isArr := outItem["output"].([]any)
	if !isArr || len(arr) != 2 {
		t.Fatalf("reverse output = %#v (%T), want preserved 2-item array", outItem["output"], outItem["output"])
	}
	first, _ := arr[0].(map[string]any)
	if first["type"] != "input_text" || first["text"] != "a screenshot" {
		t.Fatalf("reverse output[0] = %#v", first)
	}
}

func TestResponsesAdapter_ArrayToolOutputShellErrorDetected(t *testing.T) {
	// A shell failure carried as an input_text array part must still flag the
	// tool_result as an error, or loop/fixation detection stays blind.
	reqJSON := `{
		"model": "gpt-6.3-astra",
		"input": [
			{"role": "user", "content": "build"},
			{"type": "function_call", "call_id": "call_s1", "name": "shell", "arguments": "{\"command\":\"make\"}"},
			{"type": "function_call_output", "call_id": "call_s1", "output": [{"type": "input_text", "text": "boom\nExited with code 2"}]}
		]
	}`
	var req map[string]any
	if err := json.Unmarshal([]byte(reqJSON), &req); err != nil {
		t.Fatalf("fixture: %v", err)
	}
	anthReq, err := translateResponsesToAnthropic(req)
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	msgs, _ := anthReq["messages"].([]any)
	resMsg, _ := msgs[2].(map[string]any)
	blocks, _ := resMsg["content"].([]any)
	tr, _ := blocks[0].(map[string]any)
	if !toolResultIsError(tr) {
		t.Fatalf("array shell failure not flagged is_error: %#v", tr)
	}
}

func TestResponsesAdapter_NonMessageItemsPreservedInOrder(t *testing.T) {
	reqJSON := `{
		"model": "gpt-6.3-astra",
		"input": [
			{"role": "user", "content": "hi"},
			{"type": "reasoning", "id": "rs_1", "summary": [{"type": "summary_text", "text": "thinking"}], "encrypted_content": "enc123"},
			{"type": "function_call", "id": "fc_9", "call_id": "call_1", "name": "read", "arguments": "{\"path\":\"/tmp\"}", "status": "completed"},
			{"type": "function_call_output", "call_id": "call_1", "output": "contents"},
			{"type": "compaction", "id": "cmp_1", "encrypted_content": "cmpenc"},
			{"type": "message", "role": "assistant", "content": "done"}
		]
	}`
	var req map[string]any
	if err := json.Unmarshal([]byte(reqJSON), &req); err != nil {
		t.Fatalf("fixture: %v", err)
	}
	anthReq, err := translateResponsesToAnthropic(req)
	if err != nil {
		t.Fatalf("translate: %v", err)
	}

	// No fake empty user messages: every Anthropic message either carries real
	// content or is an explicit passthrough marker.
	msgs, _ := anthReq["messages"].([]any)
	for i, m := range msgs {
		mm, _ := m.(map[string]any)
		if mm["role"] == "user" {
			if s, isStr := mm["content"].(string); isStr && s == "" {
				t.Fatalf("msg[%d] is a fake empty user message: %#v", i, mm)
			}
		}
	}

	respReq, err := translateAnthropicToResponses(anthReq)
	if err != nil {
		t.Fatalf("reverse: %v", err)
	}
	items, _ := respReq["input"].([]any)
	var types []string
	for _, it := range items {
		im, _ := it.(map[string]any)
		typ, _ := im["type"].(string)
		types = append(types, typ)
	}
	want := []string{"", "reasoning", "function_call", "function_call_output", "compaction", "message"}
	if strings.Join(types, ",") != strings.Join(want, ",") {
		t.Fatalf("round-trip item types = %v, want %v\nitems: %#v", types, want, items)
	}
	reasoning, _ := items[1].(map[string]any)
	if reasoning["id"] != "rs_1" || reasoning["encrypted_content"] != "enc123" {
		t.Fatalf("reasoning item = %#v, want id/encrypted_content preserved", reasoning)
	}
	fc, _ := items[2].(map[string]any)
	if fc["id"] != "fc_9" || fc["status"] != "completed" {
		t.Fatalf("function_call = %#v, want id/status preserved", fc)
	}
	comp, _ := items[4].(map[string]any)
	if comp["id"] != "cmp_1" || comp["encrypted_content"] != "cmpenc" {
		t.Fatalf("compaction item = %#v", comp)
	}
}

func TestResponsesAdapter_MessageContentTypesAndAttrs(t *testing.T) {
	reqJSON := `{
		"model": "gpt-6.3-astra",
		"input": [
			{"type": "message", "role": "user", "id": "msg_u1", "content": [{"type": "input_text", "text": "hello"}, {"type": "input_image", "image_url": "data:image/png;base64,AAAA"}]},
			{"type": "message", "role": "assistant", "id": "msg_a1", "status": "completed", "phase": "commentary", "content": [{"type": "output_text", "text": "working on it"}]}
		]
	}`
	var req map[string]any
	if err := json.Unmarshal([]byte(reqJSON), &req); err != nil {
		t.Fatalf("fixture: %v", err)
	}
	anthReq, err := translateResponsesToAnthropic(req)
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	if got := lastUserText(anthReq["messages"].([]any)); got != "hello" {
		t.Fatalf("lastUserText = %q, want hello (input_text must read as text)", got)
	}

	respReq, err := translateAnthropicToResponses(anthReq)
	if err != nil {
		t.Fatalf("reverse: %v", err)
	}
	items, _ := respReq["input"].([]any)
	if len(items) != 2 {
		t.Fatalf("reverse input = %d, want 2: %#v", len(items), items)
	}
	userItem, _ := items[0].(map[string]any)
	if userItem["type"] != "message" || userItem["role"] != "user" || userItem["id"] != "msg_u1" {
		t.Fatalf("user item = %#v, want message/user with id", userItem)
	}
	ucontent, _ := userItem["content"].([]any)
	if len(ucontent) != 2 {
		t.Fatalf("user content = %#v, want text+image parts preserved", userItem["content"])
	}
	assistItem, _ := items[1].(map[string]any)
	if assistItem["type"] != "message" || assistItem["id"] != "msg_a1" || assistItem["status"] != "completed" || assistItem["phase"] != "commentary" {
		t.Fatalf("assistant item = %#v, want message with id/status/phase", assistItem)
	}
	acontent, _ := assistItem["content"].([]any)
	if len(acontent) != 1 {
		t.Fatalf("assistant content = %#v", assistItem["content"])
	}
	part, _ := acontent[0].(map[string]any)
	if part["type"] != "output_text" || part["text"] != "working on it" {
		t.Fatalf("assistant content[0] = %#v, want output_text", part)
	}
}

func TestResponsesAdapter_LeadingDeveloperHoistedToSystem(t *testing.T) {
	const sysText = "# You are OpenCode.\n\nWorking directory: /home/tester/demo-proj\n\n# Code Mode\ntools catalog\n\n<available_skills>yesloop</available_skills>"
	reqJSON := `{
		"model": "gpt-6.3-astra",
		"input": [
			{"type": "message", "role": "developer", "content": ` + jsonQuote(sysText) + `},
			{"role": "user", "content": "hi"}
		]
	}`
	var req map[string]any
	if err := json.Unmarshal([]byte(reqJSON), &req); err != nil {
		t.Fatalf("fixture: %v", err)
	}
	anthReq, err := translateResponsesToAnthropic(req)
	if err != nil {
		t.Fatalf("translate: %v", err)
	}

	// The developer prompt is the system prompt now, so the pipeline helpers
	// (working directory, skill block, code mode block) can see it.
	if got := extractWorkingDirectory(anthReq); got != "/home/tester/demo-proj" {
		t.Fatalf("extractWorkingDirectory = %q", got)
	}
	if got := extractSkillBlock(anthReq); !strings.Contains(got, "yesloop") {
		t.Fatalf("extractSkillBlock = %q, want skills preserved", got)
	}
	if got := extractCodeModeBlock(anthReq); !strings.Contains(got, "# Code Mode") {
		t.Fatalf("extractCodeModeBlock = %q, want code mode preserved", got)
	}
	msgs, _ := anthReq["messages"].([]any)
	if len(msgs) != 1 {
		t.Fatalf("messages = %d, want 1 (system hoisted out)", len(msgs))
	}

	// Reverse: no top-level instructions (GPT-6 does not cache them); the
	// system prompt leads input[] as a developer message again.
	respReq, err := translateAnthropicToResponses(anthReq)
	if err != nil {
		t.Fatalf("reverse: %v", err)
	}
	if _, has := respReq["instructions"]; has {
		t.Fatalf("instructions present = %v, want absent for developer-origin requests", respReq["instructions"])
	}
	items, _ := respReq["input"].([]any)
	if len(items) != 2 {
		t.Fatalf("reverse input = %d, want 2: %#v", len(items), items)
	}
	dev, _ := items[0].(map[string]any)
	if dev["type"] != "message" || dev["role"] != "developer" {
		t.Fatalf("reverse[0] = %#v, want leading developer message", dev)
	}
	if dev["content"] != sysText {
		t.Fatalf("reverse[0].content mismatch:\ngot  %q\nwant %q", dev["content"], sysText)
	}
}

func TestResponsesAdapter_MidConversationDeveloperStaysInPlace(t *testing.T) {
	reqJSON := `{
		"model": "gpt-6.3-astra",
		"input": [
			{"role": "user", "content": "one"},
			{"type": "message", "role": "developer", "content": "tools updated"},
			{"role": "assistant", "content": "two"}
		]
	}`
	var req map[string]any
	if err := json.Unmarshal([]byte(reqJSON), &req); err != nil {
		t.Fatalf("fixture: %v", err)
	}
	anthReq, err := translateResponsesToAnthropic(req)
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	if _, hasSystem := anthReq["system"]; hasSystem {
		t.Fatalf("system hoisted from a mid-conversation developer message: %#v", anthReq["system"])
	}
	respReq, err := translateAnthropicToResponses(anthReq)
	if err != nil {
		t.Fatalf("reverse: %v", err)
	}
	items, _ := respReq["input"].([]any)
	if len(items) != 3 {
		t.Fatalf("reverse input = %d, want 3", len(items))
	}
	mid, _ := items[1].(map[string]any)
	if mid["role"] != "developer" || mid["content"] != "tools updated" {
		t.Fatalf("reverse[1] = %#v, want in-place developer message", mid)
	}
}

func TestResponsesAdapter_AdditionalToolsPrecedesDeveloperAfterHoist(t *testing.T) {
	reqJSON := `{
		"model": "gpt-6.3-astra",
		"input": [
			{"type": "additional_tools", "role": "developer", "tools": [{"type": "function", "name": "extra", "parameters": {"type": "object"}}]},
			{"type": "message", "role": "developer", "content": "SYS-PROMPT"},
			{"role": "user", "content": "hi"}
		]
	}`
	var req map[string]any
	if err := json.Unmarshal([]byte(reqJSON), &req); err != nil {
		t.Fatalf("fixture: %v", err)
	}
	anthReq, err := translateResponsesToAnthropic(req)
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	if extractSkillBlock(anthReq) != "" && extractWorkingDirectory(anthReq) != "" {
		// no assertion needed here; hoist itself is checked below by content
	}
	sys, _ := anthReq["system"].([]any)
	if len(sys) != 1 {
		t.Fatalf("system blocks = %d, want 1 hoisted", len(sys))
	}
	respReq, err := translateAnthropicToResponses(anthReq)
	if err != nil {
		t.Fatalf("reverse: %v", err)
	}
	items, _ := respReq["input"].([]any)
	if len(items) != 3 {
		t.Fatalf("reverse input = %d, want 3: %#v", len(items), items)
	}
	first, _ := items[0].(map[string]any)
	if first["type"] != "additional_tools" {
		t.Fatalf("reverse[0].type = %v, want additional_tools first", first["type"])
	}
	dev, _ := items[1].(map[string]any)
	if dev["type"] != "message" || dev["role"] != "developer" || dev["content"] != "SYS-PROMPT" {
		t.Fatalf("reverse[1] = %#v, want developer system after additional_tools", dev)
	}
}

func TestResponsesAdapter_InstructionsOriginKeepsInstructions(t *testing.T) {
	// Codex/direct-API shape: top-level instructions must round-trip as
	// instructions (existing behaviour, existing tests rely on it).
	anthReq := map[string]any{
		"model": "gpt-5.4",
		"system": []any{
			map[string]any{"type": "text", "text": "You are helpful."},
		},
		"messages": []any{
			map[string]any{"role": "user", "content": "Hello"},
		},
	}
	respReq, err := translateAnthropicToResponses(anthReq)
	if err != nil {
		t.Fatalf("reverse: %v", err)
	}
	if respReq["instructions"] != "You are helpful." {
		t.Fatalf("instructions = %v, want preserved", respReq["instructions"])
	}
}

func TestResponsesAdapter_HandlerAppliesOpenCodeSystemPrompt(t *testing.T) {
	var received map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&received)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(ResponsesResponse{ID: "resp_1", Object: "response"})
	}))
	defer upstream.Close()

	s := &Server{
		cfg: Config{
			TargetURL:          upstream.URL,
			OpenAITargetURL:    upstream.URL,
			CustomSystemPrompt: CustomSystemPromptConfig{EnabledOpenCode: true},
		},
		customSystemPrompt: []byte("CUSTOM-OC-PROMPT"),
		httpClient:         http.DefaultClient,
		logger:             log.Default(),
	}

	const sysText = "You are OpenCode.\n\n# Code Mode\ncatalog here\n\n<available_skills>skillx</available_skills>"
	reqBody, _ := json.Marshal(map[string]any{
		"model": "gpt-6.3-astra",
		"input": []any{
			map[string]any{"type": "message", "role": "developer", "content": sysText},
			map[string]any{"role": "user", "content": "hi"},
		},
	})

	req := httptest.NewRequest("POST", "/v1/responses", bytes.NewReader(reqBody))
	req.Header.Set("x-opencode-session-id", "ses_test123")
	req.Header.Set("User-Agent", "opencode/1.0")
	w := httptest.NewRecorder()

	s.handleResponses(w, req)

	if w.Code != 200 {
		t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
	}
	items, _ := received["input"].([]any)
	if len(items) == 0 {
		t.Fatalf("upstream input empty: %#v", received)
	}
	dev, _ := items[0].(map[string]any)
	content, _ := dev["content"].(string)
	if dev["role"] != "developer" || !strings.Contains(content, "CUSTOM-OC-PROMPT") {
		t.Fatalf("upstream[0] = %#v, want developer message carrying the custom OpenCode prompt", dev)
	}
	if !strings.Contains(content, "# Code Mode") || !strings.Contains(content, "skillx") {
		t.Fatalf("custom prompt lost preserved blocks:\n%s", content)
	}
	if _, has := received["instructions"]; has {
		t.Fatalf("instructions present upstream = %v, want absent (leading developer carries the system prompt)", received["instructions"])
	}
}

func TestResponsesAdapter_PipelineSeesCustomExecuteCall(t *testing.T) {
	// The amnesia-loop regression at the seam that matters: after translation
	// the parity pipeline's detectors must see the execute call and its result
	// (token count grows, loop detector hashes the script shape).
	const script = `await tools.yesmem.search({query:"whoami"});`
	reqJSON := `{"model":"gpt-6.3-astra","input":[
		{"role":"user","content":"search"},
		{"type":"custom_tool_call","call_id":"call_e1","name":"execute","input":` + jsonQuote(script) + `},
		{"type":"custom_tool_call_output","call_id":"call_e1","output":"result text here"}
	]}`
	var req map[string]any
	if err := json.Unmarshal([]byte(reqJSON), &req); err != nil {
		t.Fatalf("fixture: %v", err)
	}
	anthReq, err := translateResponsesToAnthropic(req)
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	msgs, _ := anthReq["messages"].([]any)

	tokenize := func(s string) int { return len(s) / 4 }
	if got := countContentTokens(msgs, tokenize); got <= 4*3 {
		t.Fatalf("countContentTokens = %d, want the execute script+result counted beyond per-message overhead", got)
	}
	if !hasRecentREPLActivity(msgs, 20) {
		t.Fatalf("hasRecentREPLActivity blind to the custom execute call")
	}
	// Loop detector: two identical execute calls hash alike, and the script
	// must reach the detector under input.code (a bare freeform script is not
	// JSON — the adapter exposes it as code alongside the preserved raw text).
	calls := extractRecentToolCalls(msgs, 12)
	if len(calls) != 1 || calls[0].Tool != "execute" {
		t.Fatalf("extractRecentToolCalls = %#v, want one execute entry", calls)
	}
	if calls[0].Command != script {
		t.Fatalf("execute Command = %q, want the bare script (input.code path)", calls[0].Command)
	}
	// hashToolCall identities an execute call by its tools.* sequence (literals
	// change every loop iteration by design): the same script hashes alike,
	// a different tool sequence must hash differently.
	sameSeq := hashToolCall("execute", map[string]any{"code": script})
	if sameSeq != hashToolCall("execute", map[string]any{"code": script}) {
		t.Fatalf("identical execute scripts must hash identical")
	}
	otherSeq := hashToolCall("execute", map[string]any{"code": `await tools.yesmem.get_plan({});`})
	if sameSeq == otherSeq {
		t.Fatalf("execute calls with different tool sequences hash identical — loop detector blind/false-positive")
	}
	// validateToolPairs must not repair (eat/synthesize) a clean custom pair.
	if _, repairs := validateToolPairs(msgs, nil); repairs != 0 {
		t.Fatalf("validateToolPairs repairs = %d, want 0 for a clean custom pair", repairs)
	}
}

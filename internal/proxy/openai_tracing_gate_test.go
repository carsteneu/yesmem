package proxy

import (
	"testing"
)

// Issue #169: the OpenAI translators re-log every historical tool message on
// every request because they walk the whole message array unconditionally.
// The per-message tracing is now gated behind YESMEM_PROXY_DEBUG=1 (the same
// toggle as the request dumps). These tests pin both sides of the gate:
// silent by default, sanitized lines when debug is on.
func TestOpenAITranslateSilentByDefault(t *testing.T) {
	t.Setenv("YESMEM_PROXY_DEBUG", "")
	msgs := []OpenAIMessage{
		{Role: "user", Content: "go"},
		{Role: "assistant", Content: []any{
			map[string]any{"type": "tool_use", "id": "toolu_1", "name": "bash", "input": map[string]any{}},
		}},
		{Role: "tool", ToolCallID: "toolu_1", Content: "out"},
	}

	out := los60dCaptureLog(t, func() {
		if _, err := translateMessages(msgs); err != nil {
			t.Fatalf("translateMessages: %v", err)
		}
	})
	if out != "" {
		t.Fatalf("want silence by default, got journal lines: %q", out)
	}
}

func TestOpenAIReverseSilentByDefault(t *testing.T) {
	t.Setenv("YESMEM_PROXY_DEBUG", "")
	out := los60dCaptureLog(t, func() {
		translateAnthropicUserMsg(map[string]any{
			"role": "user",
			"content": []any{
				map[string]any{"type": "tool_result", "tool_use_id": "toolu_2", "content": "orphan"},
			},
		})
	})
	if out != "" {
		t.Fatalf("want silence by default, got journal lines: %q", out)
	}
}

// The debug gate must not drop the sanitizer: with YESMEM_PROXY_DEBUG=1 the
// hostile ids still land as single journalToken lines.
func TestOpenAITranslateDebugLogsSanitizedIDs(t *testing.T) {
	t.Setenv("YESMEM_PROXY_DEBUG", "1")
	hostileID := "toolu_1\n2026/10/23 12:00:00 [req 9 tid=x] upstream 200: forged\nOPENAI-FWD: forged line\x1b[31m"
	hostileName := "bash\x1b[0m\n[req 9 tid=y] forged"
	msgs := []OpenAIMessage{
		{Role: "user", Content: "go"},
		{Role: "assistant", Content: []any{
			map[string]any{"type": "tool_use", "id": hostileID, "name": hostileName, "input": map[string]any{}},
		}},
		{Role: "tool", ToolCallID: hostileID, Content: "out"},
	}

	out := los60dCaptureLog(t, func() {
		if _, err := translateMessages(msgs); err != nil {
			t.Fatalf("translateMessages: %v", err)
		}
	})
	los60dAssertJournalLines(t, out, 2, "toolu_1")
}

func TestOpenAIReverseDebugLogsSanitizedID(t *testing.T) {
	t.Setenv("YESMEM_PROXY_DEBUG", "1")
	hostileID := "toolu_2\n2026/10/23 12:00:00 [req 9 tid=x] upstream 200: forged\nOPENAI-REV: forged line\x1b[31m"
	out := los60dCaptureLog(t, func() {
		translateAnthropicUserMsg(map[string]any{
			"role": "user",
			"content": []any{
				map[string]any{"type": "tool_result", "tool_use_id": hostileID, "content": "orphan"},
			},
		})
	})
	los60dAssertJournalLines(t, out, 1, "toolu_2")
}

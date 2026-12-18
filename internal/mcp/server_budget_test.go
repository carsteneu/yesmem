package mcp

import (
	"encoding/json"
	"testing"

	mcpserver "github.com/mark3labs/mcp-go/server"
)

// Token budget: 31000 chars in Anthropic wire format ≈ 8950 tokens.
// Raised from 30000 after bilingual query_en addition on search + deep_search
// (mixed-language sessions require both lanes to be described in the schema).
// Earlier raise: 27000 → 30000 for Cap-Spec v1.1 migration (save_cap scripts JSON array).
// Raised 60000 → 61000 with move_cap (75th tool, caps area): the entry costs ~450
// chars, and save_cap's scripts/requires descriptions had to become honest about
// field inheritance at the same time. The tool COUNT budget below is now at its
// ceiling, so the next capability is a consolidation question, not a budget one.
// Raised 61000 → 61050 with spawn_agent's model_override (2026-12-10): the new
// bool parameter costs ~50 chars of schema even with a terse description.
// Raised 61050 → 61150 with expand_context message_offset/message_limit
// (2026-12-14, A1 #137242): two optional number parameters cost ~100 chars of
// schema even with one-word descriptions. The tool COUNT budget is unchanged.
const maxToolDefChars = 61150

func TestToolDefinitionBudget(t *testing.T) {
	srv := &Server{}
	srv.srv = mcpserver.NewMCPServer("test", "0.0.0")
	srv.registerTools()

	tools := srv.srv.ListTools()

	totalChars := 0
	for _, st := range tools {
		anthropicTool := map[string]any{
			"name":         "mcp__yesmem__" + st.Tool.Name,
			"description":  st.Tool.Description,
			"input_schema": st.Tool.InputSchema,
		}
		data, err := json.Marshal(anthropicTool)
		if err != nil {
			t.Fatalf("marshal tool %s: %v", st.Tool.Name, err)
		}
		totalChars += len(data)
	}

	t.Logf("Total tool definition size: %d chars (%d tools), budget: %d", totalChars, len(tools), maxToolDefChars)

	if totalChars > maxToolDefChars {
		t.Errorf("Tool definitions exceed budget: %d > %d chars (over by %d)", totalChars, maxToolDefChars, totalChars-maxToolDefChars)
	}
}

func TestToolCount(t *testing.T) {
	srv := &Server{}
	srv.srv = mcpserver.NewMCPServer("test", "0.0.0")
	srv.registerTools()

	tools := srv.srv.ListTools()
	t.Logf("Tool count: %d", len(tools))

	// Cap raised 70 → 75 after adding scratchpad_append (previously implemented
	// in the daemon but missing from MCP registration). 5 slots of headroom.
	if len(tools) > 75 {
		t.Errorf("Too many tools: %d > 75 — consider consolidation", len(tools))
	}
}

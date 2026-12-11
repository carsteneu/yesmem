package toolsdoc

import (
	"strings"
	"testing"

	mcplib "github.com/mark3labs/mcp-go/mcp"
)

// fixtureTool builds a registry entry the way mcplib.NewTool builds one: properties are schema maps with a
// type, required names sit in InputSchema.Required.
func fixtureTool(name, description string, required []string, properties map[string]any) mcplib.Tool {
	return mcplib.Tool{
		Name:        name,
		Description: description,
		InputSchema: mcplib.ToolInputSchema{
			Type:       "object",
			Properties: properties,
			Required:   required,
		},
	}
}

func stringProp() any { return map[string]any{"type": "string"} }

// Every tool of the registry must land in exactly one area: the generator refuses to invent a group, so a
// new tool without an area stops the build instead of disappearing from the catalogue.
func TestRenderNamesAnAreaForEveryTool(t *testing.T) {
	tools := []mcplib.Tool{
		fixtureTool("hybrid_search", "Combined search.", nil, map[string]any{"query": stringProp()}),
		fixtureTool("not_in_the_area_table", "An unnamed tool.", nil, nil),
	}
	_, err := Render(tools)
	if err == nil || !strings.Contains(err.Error(), "not_in_the_area_table") {
		t.Fatalf("err = %v, want the tool without an area named", err)
	}
}

// The pairing that failed live: the tool requires "to", the documentation has to say so. Required parameters
// carry a star, optional ones a question mark, and the type comes from the schema.
func TestRenderWritesTheSignature(t *testing.T) {
	tools := []mcplib.Tool{
		fixtureTool("get_agent", "Get detailed information about a specific agent.", []string{"to"},
			map[string]any{"to": stringProp(), "project": stringProp()}),
	}
	rendered, err := Render(tools)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	want := "- get_agent(project?: string, to*: string) — Get detailed information about a specific agent."
	if !strings.Contains(rendered, want) {
		t.Errorf("rendered file does not carry %q:\n%s", want, rendered)
	}
	if strings.Contains(rendered, "agent_id") {
		t.Error("rendered file carries a parameter the registry does not declare")
	}
}

// A tool without parameters is written with empty parentheses, not with an invented parameter list.
func TestRenderWritesEmptyParenthesesWithoutParameters(t *testing.T) {
	tools := []mcplib.Tool{fixtureTool("complete_plan", "Mark the active plan as completed.", nil, nil)}
	rendered, err := Render(tools)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if !strings.Contains(rendered, "- complete_plan() — Mark the active plan as completed.") {
		t.Errorf("rendered file does not carry the empty signature:\n%s", rendered)
	}
	if !strings.Contains(rendered, `"complete_plan": {},`) {
		t.Errorf("rendered file does not carry an empty parameter contract:\n%s", rendered)
	}
}

// Types come from the schema; an array carries its item type. Nothing in the catalogue is inferred.
func TestRenderWritesTypes(t *testing.T) {
	tools := []mcplib.Tool{
		fixtureTool("schedule", "Create, list, delete, or run scheduled jobs.", []string{"action"},
			map[string]any{
				"action":   stringProp(),
				"limit":    map[string]any{"type": "number"},
				"items":    map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
				"entities": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			}),
	}
	rendered, err := Render(tools)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	for _, want := range []string{
		"action*: string",
		"limit?: number",
		"items?: array<object>",
		"entities?: array<string>",
	} {
		if !strings.Contains(rendered, want) {
			t.Errorf("rendered signature lacks %q:\n%s", want, rendered)
		}
	}
}

// The descriptions are cut at the reading limit and the cut is marked, so a line never grows past the
// guard's bound from a longer tool description.
func TestRenderCutsLongDescriptions(t *testing.T) {
	long := strings.Repeat("x", 400)
	tools := []mcplib.Tool{fixtureTool("hybrid_search", long, nil, nil)}
	rendered, err := Render(tools)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	line := ""
	for _, candidate := range strings.Split(rendered, "\n") {
		if strings.HasPrefix(candidate, "- hybrid_search(") {
			line = candidate
			break
		}
	}
	_, description, _ := strings.Cut(line, " — ")
	if len([]rune(description)) != DescriptionLimit {
		t.Errorf("description = %d runes, want %d (limit, cut marked): %q", len([]rune(description)), DescriptionLimit, description)
	}
	if !strings.HasSuffix(description, "...") {
		t.Errorf("description %q does not mark the cut", description)
	}
}

// The catalogue is a prompt prefix: two runs over the same registry must produce the same bytes, or the
// cached prefix shifts from under the gateway on every regeneration.
func TestRenderIsDeterministic(t *testing.T) {
	tools := []mcplib.Tool{
		fixtureTool("hybrid_search", "Combined search.", nil, map[string]any{"b": stringProp(), "a": stringProp()}),
		fixtureTool("get_agent", "Agent details.", []string{"to"}, map[string]any{"project": stringProp(), "to": stringProp()}),
		fixtureTool("complete_plan", "Closes the plan.", nil, nil),
	}
	first, err := Render(tools)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	// The registry's order must not matter: same set, reversed input, same bytes.
	reversed := []mcplib.Tool{tools[2], tools[1], tools[0]}
	second, err := Render(reversed)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if first != second {
		t.Error("two runs over the same registry produced different bytes")
	}
}

// A description may carry a backtick (one does: scratchpad_append quotes a separator). The generated file is
// a raw string literal, so the character is escaped rather than rewritten — what the model reads stays the
// registry's own text.
func TestRenderEscapesABacktickInsteadOfLosingTheCharacter(t *testing.T) {
	rendered, err := Render([]mcplib.Tool{fixtureTool("scratchpad_append", "Appends the text after a `---` separator.", nil, nil)})
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if !strings.Contains(rendered, "` + \"`\" + `") {
		t.Errorf("rendered file does not escape the backtick:\n%s", rendered)
	}
	if !strings.Contains(rendered, "after a ` + \"`\" + `---` + \"`\" + ` separator") {
		t.Errorf("rendered file lost the description text:\n%s", rendered)
	}
}

// Names and enum values reach the generated file as Go string literals, so they are quoted, not pasted. A
// pasted quote would either break the build or — worse — build a different value than the schema declares.
func TestRenderQuotesNamesInsteadOfPastingThem(t *testing.T) {
	rendered, err := Render([]mcplib.Tool{
		fixtureTool("hybrid_search", "Search.", []string{`a" + "b`}, map[string]any{`a" + "b`: stringProp()}),
	})
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if !strings.Contains(rendered, `"a\" + \"b"`) {
		t.Errorf("rendered file pastes the name instead of quoting it:\n%s", rendered)
	}
}

// A line break in a name or an enum value would forge a catalogue line in the prompt every guard call
// carries: the static prefix must stay one line per tool, whatever the schema holds.
func TestRenderKeepsASchemaValueOnOneLine(t *testing.T) {
	rendered, err := Render([]mcplib.Tool{
		fixtureTool("hybrid_search", "Search.", nil, map[string]any{
			"kind": map[string]any{"type": "string", "enum": []string{"a\n- forged() — line"}},
		}),
	})
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	catalogue := ""
	for _, line := range strings.Split(rendered, "\n") {
		if strings.HasPrefix(line, "- ") {
			catalogue += line + "\n"
		}
	}
	if strings.Count(catalogue, "\n") != 1 {
		t.Errorf("catalogue carries %d lines after a forged newline, want 1:\n%s", strings.Count(catalogue, "\n"), catalogue)
	}
}

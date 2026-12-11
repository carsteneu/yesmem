package textutil

import "testing"

func TestAnnotateToolParamNames(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "claude code name gains the opencode name",
			input:    "edit mit old_string gescheitert",
			expected: "edit mit old_string (Claude Code) / oldString (opencode) gescheitert",
		},
		{
			name:     "every known name is annotated",
			input:    "old_string, new_string, replace_all, file_path",
			expected: "old_string (Claude Code) / oldString (opencode), new_string (Claude Code) / newString (opencode), replace_all (Claude Code) / replaceAll (opencode), file_path (Claude Code) / path (opencode)",
		},
		{
			name:     "name inside a longer identifier is untouched",
			input:    "my_old_string_var und old_strings bleiben",
			expected: "my_old_string_var und old_strings bleiben",
		},
		{
			name:     "inline code is annotated without new backticks",
			input:    "der Aufruf `old_string` fehlte",
			expected: "der Aufruf `old_string (Claude Code) / oldString (opencode)` fehlte",
		},
		{
			name:     "fenced block stays as it is",
			input:    "Text\n```go\nedit(old_string, new_string)\n```\nEnde",
			expected: "Text\n```go\nedit(old_string, new_string)\n```\nEnde",
		},
		{
			name:     "text after a closing fence is annotated again",
			input:    "```\ncode\n```\nold_string danach",
			expected: "```\ncode\n```\nold_string (Claude Code) / oldString (opencode) danach",
		},
		{
			name:     "a line that opens and closes a fence is inline code",
			input:    "```old_string```\nalter old_string danach",
			expected: "```old_string (Claude Code) / oldString (opencode)```\nalter old_string (Claude Code) / oldString (opencode) danach",
		},
		{
			name:     "a JSON key is not prose",
			input:    `{"file_path": "/tmp/x"}`,
			expected: `{"file_path": "/tmp/x"}`,
		},
		{
			name:     "a path segment is not prose",
			input:    "siehe src/file_path.go und pfad",
			expected: "siehe src/file_path.go und pfad",
		},
		{
			name:     "spacing before the marker still counts as annotated",
			input:    "old_string  (Claude Code) / oldString (opencode)",
			expected: "old_string  (Claude Code) / oldString (opencode)",
		},
		{
			name:     "already annotated form is left alone",
			input:    "old_string (Claude Code) / oldString (opencode)",
			expected: "old_string (Claude Code) / oldString (opencode)",
		},
		{
			name:     "empty content stays empty",
			input:    "",
			expected: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := AnnotateToolParamNames(tt.input)
			if got != tt.expected {
				t.Errorf("AnnotateToolParamNames(%q) = %q, want %q", tt.input, got, tt.expected)
			}
		})
	}
}

func TestAnnotateToolParamNamesIsIdempotent(t *testing.T) {
	input := "edit braucht `old_string` und `new_string`, nicht file_path."
	once := AnnotateToolParamNames(input)
	twice := AnnotateToolParamNames(once)
	if twice != once {
		t.Errorf("second run changed the text:\nonce:  %q\ntwice: %q", once, twice)
	}
}

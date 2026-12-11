package capfile

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// TestDeriveSchemaTypesAndRequired pins what a derived schema says about a
// JavaScript signature: a default names the type, and a parameter without a
// default is required. Both are what an MCP client needs to call the tool
// correctly; a schema that names neither leaves the model guessing.
func TestDeriveSchemaTypesAndRequired(t *testing.T) {
	cases := []struct {
		name   string
		script string
		want   string
	}{
		{
			name:   "integer default",
			script: "async ({limit = 10}) => ({limit});",
			want:   `{"type":"object","properties":{"limit":{"type":"integer","default":10}},"required":[]}`,
		},
		{
			name:   "negative integer default",
			script: "async function ({offset = -3}) { return offset; }",
			want:   `{"type":"object","properties":{"offset":{"type":"integer","default":-3}},"required":[]}`,
		},
		{
			name:   "decimal default is a number",
			script: "async ({ratio = 0.5}) => ({ratio});",
			want:   `{"type":"object","properties":{"ratio":{"type":"number","default":0.5}},"required":[]}`,
		},
		{
			name:   "boolean defaults",
			script: "async ({flag = true, off = false}) => ({flag, off});",
			want:   `{"type":"object","properties":{"flag":{"type":"boolean","default":true},"off":{"type":"boolean","default":false}},"required":[]}`,
		},
		{
			name:   "single quoted default is a string without quotes",
			script: "async ({name = 'foo'}) => ({name});",
			want:   `{"type":"object","properties":{"name":{"type":"string","default":"foo"}},"required":[]}`,
		},
		{
			name:   "double quoted default keeps its spaces",
			script: `async ({title = "hello world"}) => ({title});`,
			want:   `{"type":"object","properties":{"title":{"type":"string","default":"hello world"}},"required":[]}`,
		},
		{
			name:   "parameter without a default is required and untyped",
			script: "async ({url, max = 5}) => ({url, max});",
			want:   `{"type":"object","properties":{"url":{},"max":{"type":"integer","default":5}},"required":["url"]}`,
		},
		{
			name:   "Infinity default is not a number",
			script: "async ({limit = Infinity}) => ({limit});",
			want:   `{"type":"object","properties":{"limit":{"default":"Infinity"}},"required":[]}`,
		},
		{
			name:   "NaN default is not a number",
			script: "async ({limit = NaN}) => ({limit});",
			want:   `{"type":"object","properties":{"limit":{"default":"NaN"}},"required":[]}`,
		},
		{
			name:   "comma inside an array default is not a parameter separator",
			script: "async ({tags = [1, 2]}) => ({tags});",
			want:   `{"type":"object","properties":{"tags":{"default":"[1, 2]"}},"required":[]}`,
		},
		{
			name:   "comma inside a template literal default is not a parameter separator",
			script: "async ({t = `a, b`}) => ({t});",
			want:   `{"type":"object","properties":{"t":{"default":"` + "`a, b`" + `"}},"required":[]}`,
		},
		{
			name:   "comma inside a string default is not a parameter separator",
			script: `async ({url, sep = ', ', limit = 5}) => ({url, sep, limit});`,
			want:   `{"type":"object","properties":{"url":{},"sep":{"type":"string","default":", "},"limit":{"type":"integer","default":5}},"required":["url"]}`,
		},
		{
			name:   "required keeps the signature order",
			script: "async ({b, a}) => ({a, b});",
			want:   `{"type":"object","properties":{"a":{},"b":{}},"required":["b","a"]}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := DeriveSchema(tc.script)
			var gotVal, wantVal any
			if err := json.Unmarshal([]byte(got), &gotVal); err != nil {
				t.Fatalf("DeriveSchema returned invalid JSON %q: %v", got, err)
			}
			if err := json.Unmarshal([]byte(tc.want), &wantVal); err != nil {
				t.Fatalf("test's want is invalid JSON: %v", err)
			}
			if !reflect.DeepEqual(gotVal, wantVal) {
				t.Errorf("DeriveSchema(%q)\n got  %s\n want %s", tc.script, got, tc.want)
			}
		})
	}
}

// TestDeriveSchemaNoParameters keeps the existing contract for a signature the
// deriver cannot read: an empty schema, never a guess.
func TestDeriveSchemaNoParameters(t *testing.T) {
	for _, script := range []string{
		"async ({}) => ({ok: true});",
		"async (args) => args;",
		"const x = 1;",
	} {
		if got := DeriveSchema(script); got != "{}" {
			t.Errorf("DeriveSchema(%q) = %s, want {}", script, got)
		}
	}
}

// TestRenderDoesNotPinALegacyDerivedSchema is the upgrade path: rows written by an
// earlier binary carry the schema derivation of that binary in their Context. It
// differs from today's derivation, so a naive comparison would emit a schema: line
// the CAP.md never had — and pin the old, weaker derivation into the file for good.
// An auto-derived schema is recognised by being what the earlier derivation produced.
func TestRenderDoesNotPinALegacyDerivedSchema(t *testing.T) {
	body := "async ({url, limit = 10}) => ({url, limit});"
	legacy := deriveSchemaBeforeTypes(body)
	if legacy == DeriveSchema(body) {
		t.Fatal("the fixture is useless: the two derivations are identical")
	}

	cf := &CapFile{
		Name:        "legacy_roundtrip",
		Description: "legacy derived schema",
		Version:     1,
		Scope:       "user",
		Scripts: []Script{{
			Name:    "legacy_roundtrip",
			Kind:    "tool",
			Runtime: "repl",
			Lang:    "javascript",
			Body:    body,
			Schema:  legacy,
		}},
	}

	rendered := string(Render(cf))
	if strings.Contains(rendered, "schema:") {
		t.Errorf("Render pinned the earlier derivation into the file:\n%s", rendered)
	}
}

// TestDeriveSchemaRoundTripKeepsCapFileStable is the guard against a rewritten
// CAP.md: Render only emits a schema line when it differs from the derived one,
// so a parse-write round trip must leave the file byte-identical — with the new
// derivation as much as with the old.
func TestDeriveSchemaRoundTripKeepsCapFileStable(t *testing.T) {
	body := "async ({url, max = 5}) => ({url, max});"
	cf := &CapFile{
		Name:        "derive_roundtrip",
		Description: "DeriveSchema round trip",
		Version:     1,
		Scope:       "user",
		Scripts: []Script{{
			Name:    "derive_roundtrip",
			Kind:    "tool",
			Runtime: "repl",
			Lang:    "javascript",
			Body:    body,
			Schema:  DeriveSchema(body),
		}},
	}

	rendered := string(Render(cf))
	if strings.Contains(rendered, "schema:") {
		t.Fatalf("Render wrote a derived schema back into the file:\n%s", rendered)
	}

	parsed, err := Parse([]byte(rendered))
	if err != nil {
		t.Fatalf("Parse(Render()): %v\n%s", err, rendered)
	}
	if got, want := parsed.Scripts[0].Schema, DeriveSchema(body); got != want {
		t.Errorf("round trip changed the derived schema:\n got  %s\n want %s", got, want)
	}

	again := string(Render(parsed))
	if again != rendered {
		t.Errorf("second Render differs from the first:\n first:\n%s\n second:\n%s", rendered, again)
	}
}

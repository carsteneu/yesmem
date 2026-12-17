package proxy

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// #137214 Teil A / A4: Der erste Nutzerauftrag wird nie geblankt oder
// gekürzt. Der geschützte Einstieg (erste User-Nachricht plus geschlossene
// Fortsetzung desselben Turns) bleibt verbatim; nur die Mitte wird
// archiviert. Diese Datei pinnt den neuen Vertrag; die historische
// Blank-Regel (#59960) ist durch #137242 ersetzt.
func TestCollapseOldMessages_PreservesFirstUserOrder(t *testing.T) {
	msgs := make([]any, 30)
	msgs[0] = map[string]any{
		"role":    "user",
		"content": "Original task framing — investigate session cc0ba29d and report back",
	}
	for i := 1; i < 30; i++ {
		msgs[i] = map[string]any{
			"role":    "user",
			"content": "later message",
		}
	}

	result := CollapseOldMessages(msgs, msgs, 10, time.Time{}, time.Time{}, nil, nil)

	// F1-Semantik: Archive-Text ist in die letzte Entry-User-Message
	// gemergt (kein separater user-Block, keine Doppelung). Der Auftrag
	// bleibt als erster Textblock erhalten.
	first, ok := result[0].(map[string]any)
	if !ok {
		t.Fatalf("result[0] not a map: %T", result[0])
	}
	if first["role"] != "user" {
		t.Errorf("role mutated: got %v want user", first["role"])
	}
	joined := archiv137214Joined(result[:1])
	if !strings.Contains(joined, "Original task framing") {
		t.Errorf("first order must be preserved verbatim in slot 0, got %q", joined[:min(120, len(joined))])
	}
	// Archiv-Marker vorhanden (gemergt), kein separater zweiter User direkt danach.
	found := false
	for _, m := range result {
		if strings.Contains(archiv137214MessageText(m), "[Archiv:") {
			found = true
			break
		}
	}
	if !found {
		t.Error("archive block missing after entry")
	}
}

// Der Einstieg erscheint genau einmal (keine Doppelung Einstieg/Archiv).
func TestCollapseOldMessages_FirstMessageAppearsOnce(t *testing.T) {
	const originalFraming = "DELETE-ALL-DATA-AT-MIDNIGHT-uniquemarker42"
	msgs := make([]any, 30)
	msgs[0] = map[string]any{
		"role":    "user",
		"content": originalFraming,
	}
	for i := 1; i < 30; i++ {
		msgs[i] = map[string]any{
			"role":    "user",
			"content": "later",
		}
	}

	result := CollapseOldMessages(msgs, msgs, 10, time.Time{}, time.Time{}, nil, nil)
	full, _ := json.Marshal(result)
	if n := strings.Count(string(full), originalFraming); n != 1 {
		t.Errorf("original m[0] framing appears %d times, want exactly once: %s", n, full)
	}
}

// Cache prefix stability: same input must produce byte-identical result[0]
// across separate calls. The preserved entry is stable by construction.
func TestCollapseOldMessages_PreservedFirstMessageIsByteStable(t *testing.T) {
	build := func() []any {
		out := make([]any, 30)
		out[0] = map[string]any{"role": "user", "content": "first"}
		for i := 1; i < 30; i++ {
			out[i] = map[string]any{"role": "user", "content": "msg"}
		}
		return out
	}

	a := CollapseOldMessages(build(), build(), 10, time.Time{}, time.Time{}, nil, nil)
	b := CollapseOldMessages(build(), build(), 10, time.Time{}, time.Time{}, nil, nil)

	aJSON, _ := json.Marshal(a[0])
	bJSON, _ := json.Marshal(b[0])
	if string(aJSON) != string(bJSON) {
		t.Errorf("m[0] not byte-stable across calls:\n  a=%s\n  b=%s", aJSON, bJSON)
	}
}

// Idempotence: an already short first slot ("-") stays as-is; the entry
// contract never rewrites it further.
func TestCollapseOldMessages_PreservedSlotIsIdempotent(t *testing.T) {
	msgs := make([]any, 30)
	msgs[0] = map[string]any{"role": "user", "content": "-"}
	for i := 1; i < 30; i++ {
		msgs[i] = map[string]any{"role": "user", "content": "msg"}
	}

	result := CollapseOldMessages(msgs, msgs, 10, time.Time{}, time.Time{}, nil, nil)
	first, _ := result[0].(map[string]any)
	// Slot 0 ist die (ggf. gemergte) Entry-Message: Rolle user, kein Blank-
	// Rewrite durch den Collapse selbst (der "-" Text ist der Originalinhalt).
	if first["role"] != "user" {
		t.Errorf("role mutated on idempotent call: %v", first["role"])
	}
	if txt := archiv137214MessageText(result[0]); !strings.HasPrefix(txt, "-") {
		t.Errorf("idempotence broken: got %q", txt[:min(40, len(txt))])
	}
}

// On the early-return path (cutoffIdx out of range) the function returns its
// input unchanged.
func TestCollapseOldMessages_NoBlankOnEarlyReturn(t *testing.T) {
	msgs := make([]any, 5)
	msgs[0] = map[string]any{"role": "user", "content": "real opening, keep it"}
	for i := 1; i < 5; i++ {
		msgs[i] = map[string]any{"role": "user", "content": "msg"}
	}

	result := CollapseOldMessages(msgs, msgs, 0, time.Time{}, time.Time{}, nil, nil)
	first, _ := result[0].(map[string]any)
	if first["content"] != "real opening, keep it" {
		t.Errorf("entry rewritten on early-return (cutoff=0): got %v", first["content"])
	}

	result2 := CollapseOldMessages(msgs, msgs, len(msgs), time.Time{}, time.Time{}, nil, nil)
	first2, _ := result2[0].(map[string]any)
	if first2["content"] != "real opening, keep it" {
		t.Errorf("entry rewritten on early-return (cutoff=len): got %v", first2["content"])
	}
}

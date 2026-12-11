package capfile

import (
	"strings"
	"testing"
)

// exposeCapSrc is a minimal CAP.md whose frontmatter carries an expose line.
func exposeCapSrc(expose string) string {
	front := "---\nname: sample\ndescription: \"Sample cap\"\n"
	if expose != "" {
		front += "expose: " + expose + "\n"
	}
	front += "---\n"
	return front + `
## Purpose
A cap that exists to be parsed.

## Scripts

### run
kind: tool

` + "```javascript\nasync () => ({ ok: true })\n```" + `
`
}

// TestParse_ExposeDefaultsToNotPublished pins the default: a CAP.md without the
// field is not a published tool. An empty string is what the catalogue reads as
// "reachable through execute_cap only".
func TestParse_ExposeDefaultsToNotPublished(t *testing.T) {
	cf, err := Parse([]byte(exposeCapSrc("")))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if cf.Expose != "" {
		t.Errorf("Expose = %q, want empty: a cap is a tool only when the file says so", cf.Expose)
	}
}

// TestParse_ExposeToolIsRead is the field itself: expose: tool reaches the
// CapFile, so the catalogue can answer it later.
func TestParse_ExposeToolIsRead(t *testing.T) {
	cf, err := Parse([]byte(exposeCapSrc("tool")))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if cf.Expose != "tool" {
		t.Errorf("Expose = %q, want tool", cf.Expose)
	}
}

// TestParse_RefusesUnknownExposeValue: a typo must not pass as "not published".
// The scope field is refused the same way (parse.go), for the same reason — the
// value decides whether a cap becomes visible to a client.
func TestParse_RefusesUnknownExposeValue(t *testing.T) {
	_, err := Parse([]byte(exposeCapSrc("yes")))
	if err == nil {
		t.Fatal("Parse accepted expose: yes")
	}
	if !strings.Contains(err.Error(), "expose") {
		t.Errorf("error %q does not name the field", err.Error())
	}
}

// TestRender_ExposeSurvivesTheRoundTrip: Render is what the export writes to disk.
// A field that Parse reads but Render drops would be lost on the next
// export/import cycle, which is the trap tags and requires already fell into
// (los56f).
func TestRender_ExposeSurvivesTheRoundTrip(t *testing.T) {
	cf, err := Parse([]byte(exposeCapSrc("tool")))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	rendered := string(Render(cf))
	if !strings.Contains(rendered, "\nexpose: tool\n") {
		t.Fatalf("rendered CAP.md has no expose line:\n%s", rendered)
	}
	back, err := Parse([]byte(rendered))
	if err != nil {
		t.Fatalf("Parse(rendered): %v", err)
	}
	if back.Expose != "tool" {
		t.Errorf("Expose after round trip = %q, want tool", back.Expose)
	}
}

// TestRender_OmitsExposeWhenNotPublished keeps the default file shape unchanged:
// an unexposed cap gets no line, so an existing CAP.md is not rewritten into a
// different body for nothing.
func TestRender_OmitsExposeWhenNotPublished(t *testing.T) {
	cf, err := Parse([]byte(exposeCapSrc("")))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if strings.Contains(string(Render(cf)), "expose:") {
		t.Error("rendered CAP.md carries an expose line although the cap is not published")
	}
}

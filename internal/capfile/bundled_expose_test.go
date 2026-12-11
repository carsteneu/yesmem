package capfile

import (
	"os"
	"testing"
)

// The cleanup of 25.11.2026 (#130168/#130169) decided which bundled caps are
// published on the tool surface. Published means "expose: tool" in the shipped
// CAP.md: the cap becomes a callable MCP tool. cap_delete (destructive), deploy
// and adapter_e2e_test (build and test helpers) stay reachable through
// execute_cap, the scheduler and calls from other caps — reachable is not the
// same as published, and nothing is deleted.
var bundledCapsPublishedAsTools = []string{
	"cap_collect", "cap_search", "cap_save_analysis", "changelog_check",
	"chrome_headless", "proxy_health", "reddit", "telegram", "rocketchat",
}

var bundledCapsNotPublished = []string{"cap_delete", "deploy", "adapter_e2e_test"}

func parseBundledCap(t *testing.T, name string) *CapFile {
	t.Helper()
	data, err := os.ReadFile("../../caps/bundled-caps/" + name + "/CAP.md")
	if err != nil {
		t.Fatalf("read bundled cap %s: %v", name, err)
	}
	cf, err := Parse(data)
	if err != nil {
		t.Fatalf("parse bundled cap %s: %v", name, err)
	}
	return cf
}

func TestBundledCapsCarryTheAgreedExpose(t *testing.T) {
	for _, name := range bundledCapsPublishedAsTools {
		cf := parseBundledCap(t, name)
		if cf.Expose != "tool" {
			t.Errorf("%s: expose = %q, want tool — the cleanup decided this cap is published", name, cf.Expose)
		}
	}
	for _, name := range bundledCapsNotPublished {
		cf := parseBundledCap(t, name)
		if cf.Expose != "" {
			t.Errorf("%s: expose = %q, want no expose line — this cap must stay reachable without being a tool", name, cf.Expose)
		}
	}
}

// Publishing a bundle publishes its kind=tool scripts and nothing else. The
// messaging caps carry their loop alongside the send call: poll and reply are
// handlers, driven by the scheduler, and must not appear as tools a client may
// call on its own.
func TestBundledMessagingCapsPublishOnlyTheirSendScript(t *testing.T) {
	for _, name := range []string{"telegram", "rocketchat"} {
		cf := parseBundledCap(t, name)
		tools := cf.ToolScripts()
		if len(tools) != 1 || tools[0].Name != name+"_send" {
			var names []string
			for _, sc := range tools {
				names = append(names, sc.Name)
			}
			t.Errorf("%s: tool scripts = %v, want only %s_send", name, names, name)
		}
		handlers := cf.HandlerScripts()
		if len(handlers) != 2 {
			var names []string
			for _, sc := range handlers {
				names = append(names, sc.Name)
			}
			t.Errorf("%s: handler scripts = %v, want poll and reply to stay handlers", name, names)
		}
	}
}

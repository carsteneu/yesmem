package daemon

import (
	"os"
	"testing"

	"github.com/carsteneu/yesmem/internal/capfile"
)

// importingBundledCap parses the shipped CAP.md of name and imports it the way the
// daemon imports an installed file, so the test sees the row a user gets.
func importingBundledCap(t *testing.T, h *Handler, name string) {
	t.Helper()
	path := "../../caps/bundled-caps/" + name + "/CAP.md"
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read bundled cap %s: %v", name, err)
	}
	cf, err := capfile.Parse(data)
	if err != nil {
		t.Fatalf("parse bundled cap %s: %v", name, err)
	}
	resp := h.handleSaveCapFrom(CapFileToParams(*cf), path)
	if resp.Error != "" {
		t.Fatalf("import bundled cap %s: %s", name, resp.Error)
	}
}

// What a user of this release actually gets: the nine caps the cleanup published
// appear in the tool catalogue with their callable scripts, and the three that
// stay reachable without being tools do not. This is the end-to-end form of the
// expose line — the daemon reads its own catalogue answer, not the file.
func TestBundledCapsAppearInTheCatalogueAsDecided(t *testing.T) {
	h, _ := mustHandler(t)

	for _, name := range []string{
		"cap_collect", "cap_search", "cap_save_analysis", "changelog_check",
		"chrome_headless", "proxy_health", "reddit", "telegram", "rocketchat",
	} {
		importingBundledCap(t, h, name)
	}
	for _, name := range []string{"cap_delete", "deploy", "adapter_e2e_test"} {
		importingBundledCap(t, h, name)
	}

	answer := unmarshalCatalog(t, h.handleGetCapCatalog(map[string]any{}))
	for _, name := range []string{
		"cap_collect", "cap_search", "cap_save_analysis", "changelog_check",
		"chrome_headless", "proxy_health", "reddit", "telegram", "rocketchat",
	} {
		if !catalogNames(answer, name) {
			t.Errorf("%s is not in the tool catalogue, want it published", name)
		}
	}
	for _, name := range []string{"cap_delete", "deploy", "adapter_e2e_test"} {
		if catalogNames(answer, name) {
			t.Errorf("%s is in the tool catalogue, want it reachable without being a tool", name)
		}
	}

	// A bundle publishes its tool scripts only: the messaging caps offer their send
	// call, not the poll/reply handlers the scheduler drives.
	for _, entry := range answer.Caps {
		if entry.Name != "telegram" && entry.Name != "rocketchat" {
			continue
		}
		want := entry.Name + "_send"
		if len(entry.Scripts) != 1 || entry.Scripts[0].Name != want {
			t.Errorf("%s: catalogue scripts = %v, want only %s", entry.Name, catalogueScriptNames(entry), want)
		}
	}
}

func catalogueScriptNames(entry capCatalogTestEntry) []string {
	out := make([]string, 0, len(entry.Scripts))
	for _, sc := range entry.Scripts {
		out = append(out, sc.Name)
	}
	return out
}

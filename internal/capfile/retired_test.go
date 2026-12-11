package capfile

import "testing"

// A retired cap that is not in the list comes back at the next daemon start: SyncCapsFromDisk imports every
// CAP.md it finds. The two names below are the ones that were retired on purpose, and rule_guard's file still
// sits in the user caps directory.
func TestIsRetiredCapNamesEveryRetiredCap(t *testing.T) {
	for _, name := range []string{"wiki_export", "rule_guard"} {
		if !IsRetiredCap(name) {
			t.Errorf("IsRetiredCap(%q) = false, want true", name)
		}
	}
	for _, name := range []string{"cap_delete", "proxy_health", ""} {
		if IsRetiredCap(name) {
			t.Errorf("IsRetiredCap(%q) = true, want false", name)
		}
	}
}

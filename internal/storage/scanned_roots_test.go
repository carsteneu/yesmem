package storage

import "testing"

// The roots bound where the code tools answer. An installation with no scan at all returns nothing, which is what
// the prompt needs: no block rather than an empty heading.
func TestScannedProjectRoots(t *testing.T) {
	s := mustOpen(t)
	defer s.Close()

	roots, err := s.ScannedProjectRoots()
	if err != nil {
		t.Fatalf("ScannedProjectRoots: %v", err)
	}
	if len(roots) != 0 {
		t.Fatalf("roots = %v, want none before any scan", roots)
	}

	for _, project := range []string{"/repo/b", "/repo/a"} {
		if err := s.PersistScan(project, `{"Packages":[]}`, "abc123", 0); err != nil {
			t.Fatalf("persist scan %q: %v", project, err)
		}
	}
	// A repeated scan replaces the row instead of adding a second one, so the list stays a set.
	if err := s.PersistScan("/repo/b", `{"Packages":[]}`, "def456", 0); err != nil {
		t.Fatalf("persist scan again: %v", err)
	}

	roots, err = s.ScannedProjectRoots()
	if err != nil {
		t.Fatalf("ScannedProjectRoots: %v", err)
	}
	if len(roots) != 2 || roots[0] != "/repo/a" || roots[1] != "/repo/b" {
		t.Fatalf("roots = %v, want the two distinct roots, sorted", roots)
	}
}

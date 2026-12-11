package storage

import "sort"

// ScannedProjectRoots lists the checkouts the code index answers for. It is the boundary the tools advisor has to
// respect: advice naming a code tool for a path outside these roots sends the agent to a search that finds
// nothing (2026-11-19, a file in the opencode fork).
//
// The value in project_scan.project is the checkout's absolute root, the same key the scan cache and the CBM
// index use. A scan of a subdirectory is never written under its own key, so the list is the set of real
// checkouts.
func (s *Store) ScannedProjectRoots() ([]string, error) {
	rows, err := s.readerDB().Query(`SELECT project FROM project_scan WHERE project <> ''`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	seen := make(map[string]bool)
	var roots []string
	for rows.Next() {
		var root string
		if err := rows.Scan(&root); err != nil {
			return nil, err
		}
		if root == "" || seen[root] {
			continue
		}
		seen[root] = true
		roots = append(roots, root)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Strings(roots)
	return roots, nil
}

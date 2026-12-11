package capfile

// RetiredBundledCaps names caps yesmem used to ship and no longer does. Their
// CAP.md stays on existing installations, and without this list the import path
// would read it back as an active cap learning at every daemon start, so the cap
// reappears in the catalog and stays executable.
//
// wiki_export is the case that forced the list (YM-181, YM-197): the wiki
// rendering moved into "yesmem wiki-render" (cmd_wiki_render.go, which writes
// through internal/wikidir), and the cap was a third writer that left out the
// .project marker and could overwrite another project's directory.
//
// A name belongs here only when the cap is gone from caps/bundled-caps for good.
// The file itself is not deleted: it may have been edited by its owner, and an
// ignored file does no harm once nothing imports it.
var RetiredBundledCaps = []string{"wiki_export"}

// RetiredCaps names caps that were retired by decision and whose CAP.md may still sit in a user caps
// directory. The import path honours the same list, so a row that was deleted on purpose cannot come back at
// the next daemon start just because a file outlived it.
//
// rule_guard is the case that forced it: the pre-tool-call guard lives in internal/guard and the opencode
// plugin now, so a cap that called the model directly was a second, competing enforcement path. Its file stays
// on disk for the owner; the name is what is retired.
var RetiredCaps = []string{"rule_guard"}

// IsRetiredCap reports whether name is one of the caps that are gone for good.
func IsRetiredCap(name string) bool {
	// Two loops rather than append: this runs once per cap row on the catalogue path, and an append would
	// write into a shared backing array the day either slice gains spare capacity.
	for _, retired := range RetiredBundledCaps {
		if name == retired {
			return true
		}
	}
	for _, retired := range RetiredCaps {
		if name == retired {
			return true
		}
	}
	return false
}

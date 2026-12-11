package daemon

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/carsteneu/yesmem/internal/capfile"
	"github.com/carsteneu/yesmem/internal/storage"
	"github.com/carsteneu/yesmem/internal/textutil"
)

// capNameHasOneBinding answers whether no other active row of name lives in the
// other binding. The export needs it: a name that is live as a global cap AND as a
// project copy has no single file that describes it (YM-402).
func (h *Handler) capNameHasOneBinding(name, project string) bool {
	rows, err := h.store.GetActiveLearnings("cap", "", "", "", 0)
	if err != nil {
		// A read that failed is no evidence for rewriting a file.
		return false
	}
	for _, l := range rows {
		meta, pErr := ParseCapMeta(l.Context)
		if pErr != nil || meta.Name != name {
			continue
		}
		if (l.Project == "") != (project == "") {
			return false
		}
	}
	return true
}

// CapFileToParams flattens a parsed CAP.md into the param map expected by
// handleSaveCap. Scripts are passed as a JSON array string.
func CapFileToParams(cf capfile.CapFile) map[string]any {
	params := map[string]any{
		"name":        cf.Name,
		"description": cf.Description,
		"version":     float64(cf.Version),
	}

	if len(cf.Scripts) > 0 {
		scriptMetas := make([]ScriptMeta, len(cf.Scripts))
		for i, sc := range cf.Scripts {
			scriptMetas[i] = ScriptMeta{
				Name:         sc.Name,
				Kind:         sc.Kind,
				Runtime:      sc.Runtime,
				Lang:         sc.Lang,
				Body:         sc.Body,
				Schema:       sc.Schema,
				Sandbox:      sc.Sandbox,
				AllowedHosts: sc.AllowedHosts,
				Timeout:      sc.Timeout,
			}
		}
		scriptsJSON, _ := json.Marshal(scriptMetas)
		params["scripts"] = string(scriptsJSON)
	}

	if len(cf.Tags) > 0 {
		params["tags"] = strings.Join(cf.Tags, ",")
	}
	if len(cf.Requires) > 0 {
		params["requires"] = strings.Join(cf.Requires, ",")
	}
	if cf.Tested {
		params["tested"] = true
	}
	// auto_active is passed even when false: an absent field in CAP.md is the
	// opt-out, and save_cap's own default is the opposite.
	params["auto_active"] = cf.AutoActive
	if cf.Scope != "" {
		params["scope"] = cf.Scope
	}
	// Passed even when empty: an absent param inherits the row's exposure, and a
	// file that says nothing means "not published" and has to say so.
	params["expose"] = cf.Expose
	if len(cf.Actions) > 0 {
		actionsJSON, _ := json.Marshal(cf.Actions)
		params["actions"] = string(actionsJSON)
	}
	// The purpose and the section order are documentation the file carries, and a
	// file is a complete statement about its cap: both are passed even when empty,
	// so a section deleted on disk does not survive in the row.
	params["purpose"] = cf.Purpose
	params["preamble"] = cf.Preamble
	if len(cf.Sections) > 0 {
		// The parser reads a repeated "## Scripts" from its LAST occurrence, and
		// Render writes a modelled section once. Keeping the last slot is what makes
		// the row reproduce the body the parser actually took.
		lastModelled := map[string]int{}
		for i, s := range cf.Sections {
			if capfile.IsModelledSection(s.Name) {
				lastModelled[s.Name] = i
			}
		}
		sections := make([]CapSectionMeta, 0, len(cf.Sections))
		for i, s := range cf.Sections {
			// An empty "## " header is malformed input, not a section: it has no
			// name to be rendered back under, and refusing the import over it would
			// take the whole cap down.
			if strings.TrimSpace(s.Name) == "" {
				continue
			}
			if capfile.IsModelledSection(s.Name) && lastModelled[s.Name] != i {
				continue
			}
			section := CapSectionMeta{Name: s.Name}
			if !capfile.IsModelledSection(s.Name) {
				section.Body = s.Body
			}
			sections = append(sections, section)
		}
		if len(sections) > 0 {
			if sectionsJSON, err := json.Marshal(sections); err == nil {
				params["sections"] = string(sectionsJSON)
			}
		}
	}
	return params
}

// CapMetaToCapFile converts stored cap metadata into the disk format. The
// project string indicates project-scoped caps when non-empty. defaultProfile is
// the configured default a script inherits when it names none; while the lock is
// on, a project-scoped cap may not run unsandboxed, so that value decides which
// scripts the file has to repair on the way out.
//
// With the lock off the row's own value is exported as it is: a repair the
// running configuration does not demand would change what the cap does after a
// round trip.
func CapMetaToCapFile(meta CapMeta, project string, defaultProfile SandboxProfile, enforceProjectSandbox bool) capfile.CapFile {
	scope := "project"
	if project == "" {
		scope = "user"
	}

	scripts := make([]capfile.Script, len(meta.Scripts))
	for i, sm := range meta.Scripts {
		lang := sm.Lang
		if lang == "" {
			switch sm.Runtime {
			case "repl":
				lang = "javascript"
			case "bash":
				lang = "bash"
			}
		}
		sandbox := sm.Sandbox
		if enforceProjectSandbox && scope == "project" && scriptRunsUnsandboxed(sandbox, defaultProfile) {
			// While the lock is on, capfile.Parse and save_cap both refuse an
			// unsandboxed script on a project-scoped cap, so exporting one would
			// produce a file that can never come back (YM-230, E5). The row violates
			// the rule; the file states the profile the rule demands, and the line
			// says so. The check runs on the effective profile: a script without a
			// sandbox line is unsandboxed exactly when the configured default is
			// none. With the lock off a "none" is a decision, and it is written out.
			log.Printf("[cap-export] %s: script %q: %q is not a sandboxed profile for a project-scoped cap, exporting standard", meta.Name, sm.Name, sandbox)
			sandbox = "standard"
		}
		scripts[i] = capfile.Script{
			Name:         sm.Name,
			Kind:         sm.Kind,
			Runtime:      sm.Runtime,
			Lang:         lang,
			Body:         sm.Body,
			Schema:       sm.Schema,
			Sandbox:      sandbox,
			AllowedHosts: sm.AllowedHosts,
			Timeout:      sm.Timeout,
		}
	}

	return capfile.CapFile{
		Name:        meta.Name,
		Description: meta.Description,
		Version:     meta.Version,
		Tags:        meta.Tags,
		Requires:    meta.Requires,
		Scope:       scope,
		Tested:      meta.Tested,
		AutoActive:  meta.AutoActive,
		Expose:      meta.Expose,
		Purpose:     meta.Purpose,
		Preamble:    meta.Preamble,
		Sections:    capSectionsFromMeta(meta.Sections),
		Actions:     meta.Actions,
		Scripts:     scripts,
	}
}

// capSectionsFromMeta turns the stored section list back into the file's own
// shape. The unmodelled bodies travel as they were stored — they have no field of
// their own — and the modelled names carry only their place in the order.
func capSectionsFromMeta(sections []CapSectionMeta) []capfile.Section {
	if len(sections) == 0 {
		return nil
	}
	out := make([]capfile.Section, len(sections))
	for i, s := range sections {
		out[i] = capfile.Section{Name: s.Name, Body: s.Body}
	}
	return out
}

// CapDDLLooker resolves the CREATE TABLE statements for a cap's data tables.
type CapDDLLooker interface {
	GetCapTableDDL(capName string) (string, error)
}

// scriptRunsUnsandboxed reports whether a script's effective profile is none.
// Fail-closed: a value it cannot resolve counts as unsandboxed, because the
// export must not hand out a file that save_cap then refuses. ParseCapMeta
// validates the stored values, so this only guards a row written by something
// else.
func scriptRunsUnsandboxed(scriptSandbox string, defaultProfile SandboxProfile) bool {
	profile, err := resolveScriptSandboxWith(scriptSandbox, defaultProfile)
	return err != nil || profile == ProfileNone
}

// installedCapBody returns the body digest the installation's manifest records for
// name, and whether such an entry exists. The installer writes that file next to the
// cap directories it describes, so the caps dir of a cap is its own parent directory.
//
// An entry is evidence for exactly one thing: this installation was given that body.
// A missing entry, an unreadable manifest and the bundle's own self-hash say nothing
// about the file that sits on disk, so the callers fall back to the counters there.
func installedCapBody(capsDir, name string) (digest string, tracked bool) {
	if capsDir == "" {
		return "", false
	}
	path := filepath.Join(capsDir, capfile.ManifestFileName)
	manifest, err := capfile.ReadManifest(path)
	if err != nil {
		if !os.IsNotExist(err) {
			log.Printf("[cap-provenance] %s: %s (nothing vouches for %s)", path, logSafe(err.Error()), name)
		}
		return "", false
	}
	if entry := manifest.Find(name); entry != nil {
		return entry.DerivedFromHash, true
	}
	return "", false
}

// logSafe keeps file-borne text out of the log as it is: a yaml error quotes the
// offending value, and a manifest.yaml someone edited by hand can put escape sequences
// or line breaks there. Control characters, format characters (the bidi marks among
// them) and the unicode line separators go, so the line stays one line.
func logSafe(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029' {
			return -1
		}
		return r
	}, s)
}

func WriteCapToDisk(meta CapMeta, project, baseDir string, ddl CapDDLLooker, defaultProfile SandboxProfile, enforceProjectSandbox bool) error {
	return writeCapToDisk(meta, project, baseDir, ddl, defaultProfile, true, enforceProjectSandbox)
}

// writeCapToDisk is WriteCapToDisk with the export's answer to "is this the only
// binding of that name". A name can be live in both the project-independent and a
// project-bound row at once (YM-402), and one file cannot describe both: forcing the
// file to follow either row would make the two rows flip its scope line on every
// start and would overwrite the delivered body of a bundled cap that a project
// copied. So the binding rule applies only to a name that has one owner.
func writeCapToDisk(meta CapMeta, project, baseDir string, ddl CapDDLLooker, defaultProfile SandboxProfile, soleBinding, enforceProjectSandbox bool) error {
	// A row can arrive through remember() instead of save_cap, so the writer checks
	// the name itself: a traversal-shaped name would turn the join below into a path
	// outside the caps dir (YM-353).
	if err := storage.ValidateCapName(meta.Name); err != nil {
		return err
	}
	// filepath.Join("", name) is a bare relative name and a relative base dir resolves
	// against the daemon's cwd, the user's home (YM-353).
	if !filepath.IsAbs(baseDir) {
		return fmt.Errorf("write cap %q: caps dir %q is not absolute", meta.Name, baseDir)
	}
	cf := CapMetaToCapFile(meta, project, defaultProfile, enforceProjectSandbox)
	if cf.Version == 0 {
		cf.Version = 1
	}
	// A row written before the purpose was stored has no text of its own, and the
	// description is the only thing that can stand in for it. A file that DID carry
	// a Purpose section (its order is recorded in the row) keeps whatever it said,
	// even when that was nothing.
	if cf.Purpose == "" && len(meta.Sections) == 0 {
		cf.Purpose = cf.Description
	}
	if ddl != nil {
		if sql, err := ddl.GetCapTableDDL(meta.Name); err == nil && sql != "" {
			cf.DatabaseSQL = sql
		}
	}
	dir := filepath.Join(baseDir, cf.Name)

	capPath := filepath.Join(dir, "CAP.md")
	// The directory is judged before anything inside it is touched: a link at this
	// level would hand both the read and the mode repair to a directory outside the
	// caps tree, and it would also let foreign content steer the version gate below.
	// WriteFile repeats the check for the write path (YM-359).
	if err := capfile.EnsureDirOwnerOnly(dir); err != nil {
		return fmt.Errorf("write cap %q: %w", meta.Name, err)
	}
	// Neither the read nor the mode repair may follow a link: the version gate would
	// compare foreign content and the repair would change a foreign file. The read
	// refuses it, and the write below refuses it again with the export's error
	// (YM-359).
	var diskData []byte
	var diskCF *capfile.CapFile
	var diskParseErr error
	if data, err := capfile.ReadNoFollow(capPath); err == nil {
		diskData = data
		diskDigest := textutil.BodyDigest(data)
		installedDigest, tracked := installedCapBody(baseDir, cf.Name)
		vouched := tracked && installedDigest == diskDigest
		diskCF, diskParseErr = capfile.ParseWithOptions(data, capfile.Options{DefaultScope: "user", EnforceProjectSandbox: enforceProjectSandbox})
		parseErr := diskParseErr
		// A stale scope line silently undoes a move: the file is read back at the
		// next start, and a user-scope body supersedes the project-bound row that
		// was just written for it (YM-402's conversion path). The delivered-body
		// gate below protects a body from being rolled back, not a binding from
		// being outvoted, so a file whose scope disagrees with the row's binding is
		// rewritten instead of kept. The cost is one conflict report at the next
		// install, which is exactly the loud answer for a body that was edited on
		// purpose.
		bindingMismatch := soleBinding && parseErr == nil && (diskCF.Scope == "project") != (project != "")
		if bindingMismatch {
			log.Printf("WriteCapToDisk: %s: the file states scope %q while the row is bound to %q; the file is rewritten so the next import cannot undo the binding", cf.Name, diskCF.Scope, logSafe(project))
		}
		// Provenance decides before the counters. A vouched file is the body the installer
		// delivered, and a clean row may not replace it: either the row's source is a LATER
		// revision than the file (a bundle cut from the live body carries a lower number
		// than the repairs the row collected, so the counters alone always said "the row
		// wins", and every delivered body was rolled back at the next start), or the row
		// was imported from exactly this file and has nothing of its own to add. Both
		// cases must leave the bytes alone: a rewritten file no longer hashes to its
		// manifest entry, and the next release would only be reported as a conflict.
		//
		// A row that carries a repair is the other case: the repair is content the file
		// does not have, and the export is the only way it reaches the disk.
		if vouched && !bindingMismatch && !capRowRepairedSinceImport(meta) && parseErr == nil && meta.ImportedVersion >= diskCF.Version {
			if meta.ImportedVersion > diskCF.Version {
				// The step back is reported, never taken silently.
				log.Printf("WriteCapToDisk: %s: keep the delivered body v%d, the row (v%d) was imported from v%d; the installer's body wins", cf.Name, diskCF.Version, cf.Version, meta.ImportedVersion)
			} else if cf.Expose != diskCF.Expose {
				// Equal revision, different answer. The delivered body stays (it is what
				// the installation was given), and the next import therefore takes the
				// file's answer — a published tool would vanish without a word.
				log.Printf("WriteCapToDisk: %s: the delivered body states expose %q, the row states %q; the file keeps the body, so the next import takes the file's answer", cf.Name, diskCF.Expose, cf.Expose)
			}
			if chmodErr := capfile.RepairFileOwnerOnly(capPath); chmodErr != nil {
				log.Printf("WriteCapToDisk: %s: repair mode: %v", cf.Name, chmodErr)
			}
			return nil
		}
		if !bindingMismatch && parseErr == nil && diskCF.Version >= cf.Version {
			log.Printf("WriteCapToDisk: skip %s (disk v%d >= db v%d)", cf.Name, diskCF.Version, cf.Version)
			// The content is current, the mode may not be: a CAP.md exported before
			// YM-346 carries 0644 and never passes through WriteFile again.
			if chmodErr := capfile.RepairFileOwnerOnly(capPath); chmodErr != nil {
				log.Printf("WriteCapToDisk: %s: repair mode: %v", cf.Name, chmodErr)
			}
			return nil
		}
		// The row wins from here because its counter is higher, and the file is not the
		// body the installation recorded. That may be the right call, but it may not
		// pass without a word: a file nothing vouches for is either a hand-edited body
		// or a lost install, and the two are only distinguishable from the hashes.
		if !vouched {
			if tracked {
				log.Printf("WriteCapToDisk: %s: the file hashes to %s, the installed manifest names %s; the row (v%d) replaces it", cf.Name, diskDigest, installedDigest, cf.Version)
			} else {
				log.Printf("WriteCapToDisk: %s: the file hashes to %s and no manifest entry vouches for it; the row (v%d) replaces it", cf.Name, diskDigest, cf.Version)
			}
		}
	}

	// Last line of defence. The row that wins here may have no record of what the
	// file says: a Purpose section, a section the parser does not model, a file that
	// does not parse at all. The write goes ahead — that is the export's job — but
	// the bytes it replaces are kept first, one file named after the revision it
	// came from.
	if capFileDropsContent(diskData, diskCF, diskParseErr, &cf) {
		label := "unparsed"
		if diskParseErr == nil && diskCF != nil {
			label = fmt.Sprintf("v%d", diskCF.Version)
		}
		if err := capfile.WriteBackup(capPath, diskData, label); err != nil {
			// Fail closed: the write would destroy text the row cannot bring back,
			// and the copy is the only thing that would have kept it. The file and
			// the row stay as they are, and the next start retries.
			return fmt.Errorf("write cap %q: no backup before the rewrite: %w", cf.Name, err)
		}
		log.Printf("WriteCapToDisk: %s: the file holds text the row cannot reproduce (%s); kept as CAP.md.bak-%s before the rewrite", cf.Name, droppedContentParts(diskCF, diskParseErr, &cf), label)
	}

	return capfile.WriteFile(&cf, dir)
}

// capFileDropsContent reports whether writing next over the file would destroy
// something the row cannot reproduce: the file does not parse, it states a Purpose
// the row does not carry, or it holds a section (or a section order) the row has
// no record of.
func capFileDropsContent(diskData []byte, disk *capfile.CapFile, diskParseErr error, next *capfile.CapFile) bool {
	if diskData == nil {
		return false
	}
	if diskParseErr != nil || disk == nil {
		return true
	}
	if strings.TrimSpace(disk.Purpose) != strings.TrimSpace(next.Purpose) ||
		strings.TrimSpace(disk.Preamble) != strings.TrimSpace(next.Preamble) {
		return true
	}
	if !capFileSectionsEqual(disk.Sections, next.Sections) {
		return true
	}
	// A modelled section whose stored content is empty is written back as an empty
	// heading when the row records it. The file's TEXT for it is not stored (the DDL
	// is regenerated from the live schema), so a file that still carries some goes
	// with the rewrite — that is what this backup keeps.
	if sectionHasText(disk.Sections, "Database") && next.DatabaseSQL == "" {
		return true
	}
	if sectionHasText(disk.Sections, "Actions") && len(next.Actions) == 0 {
		return true
	}
	return false
}

func sectionHasText(sections []capfile.Section, name string) bool {
	for _, s := range sections {
		if s.Name == name && strings.TrimSpace(s.Body) != "" {
			return true
		}
	}
	return false
}

// droppedContentParts names what the backup is protecting, for the log line.
func droppedContentParts(disk *capfile.CapFile, diskParseErr error, next *capfile.CapFile) string {
	if diskParseErr != nil || disk == nil {
		return "it does not parse"
	}
	var parts []string
	if strings.TrimSpace(disk.Purpose) != strings.TrimSpace(next.Purpose) {
		parts = append(parts, "## Purpose differs")
	}
	if strings.TrimSpace(disk.Preamble) != strings.TrimSpace(next.Preamble) {
		parts = append(parts, "preamble differs")
	}
	if !capFileSectionsEqual(disk.Sections, next.Sections) {
		parts = append(parts, "sections differ")
	}
	return strings.Join(parts, ", ")
}

// capFileSectionsEqual compares two section lists: the names and their order, and
// the body of every section Render does not rebuild from a field.
func capFileSectionsEqual(a, b []capfile.Section) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Name != b[i].Name {
			return false
		}
		if !capfile.IsModelledSection(a[i].Name) &&
			strings.TrimRight(a[i].Body, "\n") != strings.TrimRight(b[i].Body, "\n") {
			return false
		}
	}
	return true
}

func SyncCapsFromDisk(h *Handler, userDir, projectDir string) {
	caps, errs := capfile.ScanAllWithOptions(userDir, projectDir, h.projectSandboxLockEnforced())
	for _, err := range errs {
		log.Printf("[cap-sync] scan error: %v", err)
	}
	// The stored profiles are read BEFORE the loop: after a save the row carries
	// the file's values, which would make every comparison below vacuous.
	stored := storedScriptSandboxes(h)
	for _, cf := range caps {
		// A cap yesmem no longer ships is not imported: its CAP.md survives on
		// existing installations, and importing it would put the retired cap back
		// into the catalog at every daemon start (YM-181, YM-197).
		if capfile.IsRetiredCap(cf.Name) {
			log.Printf("[cap-sync] %s skipped: retired cap, its file is ignored", cf.Name)
			continue
		}
		// A project-scoped CAP.md in the user directory has no project to bind to:
		// the save would land as a user-scoped cap, which makes the cap visible in
		// every checkout and leaves the project-bound row untouched. ExportAllCaps
		// writes every active row there, project-bound ones included, so this is
		// the normal case and not a malformed file — it is simply not importable
		// from this directory.
		if cf.Scope == "project" && projectDir == "" {
			log.Printf("[cap-sync] %s skipped: %s declares scope: project but the user caps directory binds no project", cf.Name, cf.SourcePath)
			continue
		}
		params := CapFileToParams(cf)
		if cf.Scope == "project" && projectDir != "" {
			params["project"] = filepath.Base(filepath.Dir(filepath.Dir(cf.SourcePath)))
		}
		resp := h.handleSaveCapFrom(params, cf.SourcePath)
		if resp.Error != "" {
			log.Printf("[cap-sync] save %s: %s", cf.Name, resp.Error)
			continue
		}
		if unchangedResponse(resp) {
			log.Printf("[cap-sync] %s unchanged (disk v%d: %s)", cf.Name, cf.Version, unchangedReason(resp))
			continue
		}
		logSandboxAdoption(cf, stored[cf.Name])
		log.Printf("[cap-sync] synced %s from %s", cf.Name, cf.SourcePath)
	}
}

// unchangedReason names why save_cap left the cap alone; save_cap puts it in the
// response so a log line can tell "nothing new in the file" from "the row is
// newer than the file".
func unchangedReason(resp Response) string {
	var r struct {
		Reason string `json:"reason"`
	}
	if json.Unmarshal(resp.Result, &r) != nil || r.Reason == "" {
		return "no change"
	}
	return r.Reason
}

// unchangedResponse reports whether save_cap left the cap alone because the
// incoming version was not newer.
func unchangedResponse(resp Response) bool {
	var r struct {
		Status string `json:"status"`
	}
	return json.Unmarshal(resp.Result, &r) == nil && r.Status == "unchanged"
}

// logSandboxAdoption records how a landed sync changed the sandbox profiles of a
// cap's scripts, in both directions. Carrying a profile over is what makes a
// script's allowed_hosts effective; dropping the `sandbox:` line from a CAP.md
// strips the stored profile, because the merge replaces the whole script. YM-223
// asks for both to be visible rather than applied silently.
//
// stored is the cap's script-name -> profile map as it was before the save; nil
// for a cap the store did not have.
func logSandboxAdoption(cf capfile.CapFile, stored map[string]string) {
	for _, sc := range cf.Scripts {
		prev, known := stored[sc.Name]
		switch {
		case known && prev == sc.Sandbox:
			// unchanged
		case !known && sc.Sandbox == "":
			// a script the store did not have, without a profile
		case sc.Sandbox == "":
			log.Printf("[cap-sync] %s: script %s loses sandbox profile %q — the file carries none", cf.Name, sc.Name, prev)
		case !known:
			log.Printf("[cap-sync] %s: script %s takes sandbox profile %q from %s (new script)", cf.Name, sc.Name, sc.Sandbox, cf.SourcePath)
		case prev == "":
			log.Printf("[cap-sync] %s: script %s takes sandbox profile %q from %s (had none)", cf.Name, sc.Name, sc.Sandbox, cf.SourcePath)
		default:
			log.Printf("[cap-sync] %s: script %s profile %q -> %q from %s", cf.Name, sc.Name, prev, sc.Sandbox, cf.SourcePath)
		}
	}
}

// storedScriptSandboxes maps cap name -> script name -> stored sandbox profile
// for every active cap.
func storedScriptSandboxes(h *Handler) map[string]map[string]string {
	learnings, err := h.store.GetActiveLearnings("cap", "", "", "", 0)
	if err != nil {
		log.Printf("[cap-sync] read stored sandbox profiles: %v", err)
		return nil
	}
	out := make(map[string]map[string]string, len(learnings))
	for _, l := range learnings {
		meta, err := ParseCapMeta(l.Context)
		if err != nil {
			continue
		}
		scripts := make(map[string]string, len(meta.Scripts))
		for _, sc := range meta.Scripts {
			scripts[sc.Name] = sc.Sandbox
		}
		out[meta.Name] = scripts
	}
	return out
}

// logSandboxProfilesOnLoad records, once per daemon start, what the stored caps
// inherit. YM-230 changed what an absent sandbox line means (it used to be none,
// now it is the configured default), and these lines are the only trace of how
// far that change reaches: one line per cap, plus a summary. A project-bound cap
// whose effective profile is none is named as what it is: with the sandbox lock
// on, save_cap and the CAP.md parser refuse that state and the run paths refuse
// it too (YM-346), so the line is the only signal that a stored row sits in it.
// With the lock off the row is legal, and the line says so instead of claiming a
// refusal that will not come.
func logSandboxProfilesOnLoad(h *Handler) (inherited, unsandboxed int) {
	learnings, err := h.store.GetActiveLearnings("cap", "", "", "", 0)
	if err != nil {
		log.Printf("[cap-sandbox] read caps: %v", err)
		return 0, 0
	}
	inheritedDefault := h.configuredDefaultSandbox()
	lockEnforced := h.projectSandboxLockEnforced()
	for _, l := range learnings {
		meta, err := ParseCapMeta(l.Context)
		if err != nil {
			continue
		}
		withoutLine := 0
		for _, sc := range meta.Scripts {
			if sc.Sandbox == "" {
				withoutLine++
			}
		}
		if withoutLine == 0 {
			continue
		}
		if inheritedDefault == ProfileNone {
			// Nothing moved for these scripts, but the lock decides what happens to
			// a project-bound cap in this state.
			if capIsProjectBound(l.Project, meta) {
				unsandboxed++
				if lockEnforced {
					log.Printf("[cap-sandbox] cap %s: %d script(s) without a sandbox line resolve to none (default_sandbox_profile=none) while the cap is project-bound; save_cap and the run paths refuse it", meta.Name, withoutLine)
				} else {
					log.Printf("[cap-sandbox] cap %s: %d script(s) without a sandbox line resolve to none (default_sandbox_profile=none) while the cap is project-bound; it runs unsandboxed (caps.enforce_project_sandbox=false)", meta.Name, withoutLine)
				}
			}
			continue
		}
		inherited++
		log.Printf("[cap-sandbox] cap %s: %d script(s) without a sandbox line inherit %s (was none) (YM-230)", meta.Name, withoutLine, inheritedDefault)
	}
	if inherited > 0 {
		log.Printf("[cap-sandbox] %d cap(s) inherit %s where they ran unsandboxed before (YM-230)", inherited, inheritedDefault)
	}
	return inherited, unsandboxed
}

func ExportAllCaps(h *Handler, baseDir string) {
	// The root listing names every installed cap, so the export repairs its mode
	// too: the installer is the only other place that does, and a daemon started on
	// an install created before YM-353 never went through it (YM-353).
	if baseDir != "" {
		if dirErr := capfile.EnsureDirOwnerOnly(baseDir); dirErr != nil {
			log.Printf("[cap-export] caps dir %s: %v", baseDir, dirErr)
		}
	}
	learnings, err := h.store.GetActiveLearnings("cap", "", "", "", 0)
	if err != nil {
		log.Printf("[cap-export] query: %v", err)
		return
	}
	var exported int
	// A name that is live in both bindings has no single file to describe it, so the
	// binding rule stays out of its way (see writeCapToDisk).
	twoBindings := map[string]bool{}
	for _, l := range learnings {
		meta, err := ParseCapMeta(l.Context)
		if err != nil {
			continue
		}
		if _, seen := twoBindings[meta.Name]; seen {
			continue
		}
		for _, other := range learnings {
			if other.ID == l.ID {
				continue
			}
			otherMeta, otherErr := ParseCapMeta(other.Context)
			if otherErr != nil || otherMeta.Name != meta.Name {
				continue
			}
			if (other.Project == "") != (l.Project == "") {
				twoBindings[meta.Name] = true
			}
			break
		}
	}
	for _, l := range learnings {
		meta, err := ParseCapMeta(l.Context)
		if err != nil {
			continue
		}
		// A retired cap must not be written back: the row of an older version can
		// still be active, and its CAP.md is what the next start would have read
		// (YM-181, YM-197).
		if capfile.IsRetiredCap(meta.Name) {
			continue
		}
		if err := writeCapToDisk(meta, l.Project, baseDir, h.store, h.configuredDefaultSandbox(), !twoBindings[meta.Name], h.projectSandboxLockEnforced()); err != nil {
			log.Printf("[cap-export] %s: %v", meta.Name, err)
		} else {
			exported++
		}
	}
	log.Printf("[cap-export] exported %d caps to %s", exported, baseDir)
}

type CapsDirWatcher struct {
	mtimes map[string]time.Time
	// rejected holds the last error text per path, so a refused entry is logged
	// once per distinct message instead of on every tick. It is only about the log
	// line: the read itself is retried on every tick.
	rejected map[string]string
}

func NewCapsDirWatcher() *CapsDirWatcher {
	return &CapsDirWatcher{mtimes: make(map[string]time.Time), rejected: make(map[string]string)}
}

// ScanChanged re-reads the changed CAP.md files below dir. enforceProjectSandbox
// is the caller's answer to caps.enforce_project_sandbox — the handler's own
// predicate, passed in per tick so the watcher keeps no second copy of it.
func (w *CapsDirWatcher) ScanChanged(dir string, enforceProjectSandbox bool) []capfile.CapFile {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}

	var changed []capfile.CapFile
	seen := make(map[string]bool)

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		capPath := filepath.Join(dir, entry.Name(), "CAP.md")
		// Lstat, not Stat: a link at this path is not a caps file, and following
		// it would both judge a foreign mtime and import foreign content (YM-373).
		info, err := os.Lstat(capPath)
		if err != nil {
			continue
		}
		seen[capPath] = true
		mtime := info.ModTime()

		if prev, ok := w.mtimes[capPath]; ok && !mtime.After(prev) {
			continue
		}

		data, err := capfile.ReadNoFollow(capPath)
		if err != nil {
			// Logged once per message, not remembered as an mtime: a repaired file
			// keeps the timestamp of the backup it was restored from, and skipping
			// it on that comparison would leave the cap unimported for the rest of
			// the daemon's life (cold review of YM-373). The rejection is forgotten
			// on the next successful read.
			if msg := err.Error(); w.rejected[capPath] != msg {
				log.Printf("CapsDirWatcher: skip %s: %v", capPath, err)
				w.rejected[capPath] = msg
			}
			continue
		}
		delete(w.rejected, capPath)
		cf, err := capfile.ParseWithOptions(data, capfile.Options{DefaultScope: "user", EnforceProjectSandbox: enforceProjectSandbox})
		if err != nil {
			log.Printf("CapsDirWatcher: parse %s: %v", capPath, err)
			continue
		}
		if err := capfile.CheckDirName(entry.Name(), cf.Name); err != nil {
			log.Printf("CapsDirWatcher: skip %s: %v", capPath, err)
			w.mtimes[capPath] = mtime
			continue
		}
		// A retired cap is ignored for good. The mtime is recorded anyway, so the
		// file is not parsed again on every tick; the import below is not reached
		// for it at all (YM-181, YM-197).
		if capfile.IsRetiredCap(cf.Name) {
			w.mtimes[capPath] = mtime
			continue
		}
		cf.SourcePath = capPath
		w.mtimes[capPath] = mtime
		changed = append(changed, *cf)
	}

	for path := range w.mtimes {
		if !seen[path] {
			delete(w.mtimes, path)
		}
	}
	for path := range w.rejected {
		if !seen[path] {
			delete(w.rejected, path)
		}
	}

	return changed
}

func (w *CapsDirWatcher) RefreshMtime(capPath string) {
	info, err := os.Stat(capPath)
	if err != nil {
		return
	}
	w.mtimes[capPath] = info.ModTime()
}

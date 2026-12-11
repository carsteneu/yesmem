package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/carsteneu/yesmem/internal/config"
	"github.com/carsteneu/yesmem/internal/repo"
	"github.com/carsteneu/yesmem/internal/storage"
)

// handleMoveCap moves a cap into a project: the row that supplies it is retired
// and a project-bound row with the same content replaces it.
//
// A save with an explicit project writes a COPY and leaves the original live —
// that is documented behaviour and the right answer for "this project gets its
// own variant" (YM-402). A move is the other statement: the cap belongs to this
// repository from now on, and a shadowed global row left behind would keep the
// same code reachable in every other project.
//
// The row is resolved the way execute_cap resolves it (capRowFor): the cap has to be
// reachable for the project the call states. That project is the caller's declaration
// — as in every cap call on this daemon — so a cap bound to a project the caller does
// not name is out of reach and the move is refused, while naming that project (or
// being in it) makes it reachable.
//
// The DESTINATION may name another project, and that asymmetry is deliberate.
// The operation this serves is housekeeping on a single-user daemon — the
// cleanup moves a cap to the repository it belongs to (gluten_shop_tools,
// greencrawler_deploy, opencode_patched_build), and the session doing it sits in
// a different project. What protects the other project is not a refusal here but
// the run paths: a project-bound cap is executable only from its own project
// (loadCapMeta, capProjectMatches). The move is logged for the same reason.
func (h *Handler) handleMoveCap(params map[string]any) Response {
	name := stringOr(params, "name", "")
	if name == "" {
		return errorResponse("move_cap: 'name' is required")
	}
	if err := storage.ValidateCapName(name); err != nil {
		return errorResponse(fmt.Sprintf("move_cap: %v", err))
	}
	toProject := strings.TrimSpace(stringOr(params, "to_project", ""))
	if toProject == "" {
		return errorResponse("move_cap: 'to_project' is required: a move names the project that should hold the cap")
	}
	if !filepath.IsAbs(toProject) {
		return errorResponse(fmt.Sprintf("move_cap: to_project %q is not an absolute path: a binding has to name the checkout it belongs to", toProject))
	}
	if filepath.IsAbs(toProject) {
		toProject = filepath.Clean(toProject)
	}
	toProject = repo.RootOrSelf(toProject)
	// A move retires the source row, so a destination that names nothing would
	// leave the cap bound to a path no checkout ever matches: unreachable
	// everywhere. A typo has to fail here, before anything is written.
	if info, statErr := os.Stat(toProject); statErr != nil {
		return errorResponse(fmt.Sprintf("move_cap: to_project %q cannot be reached: %v", toProject, statErr))
	} else if !info.IsDir() {
		return errorResponse(fmt.Sprintf("move_cap: to_project %q is not a directory", toProject))
	}

	row, meta, err := h.capRowFor(name, h.capCallerProject(params))
	if err != nil {
		if errors.Is(err, errCapNotFound) {
			return errorResponse(fmt.Sprintf("move_cap: no cap named %q is reachable for this caller", name))
		}
		return errorResponse(fmt.Sprintf("move_cap: %v", err))
	}
	if capProjectMatches(row.Project, toProject) {
		return unchangedCap(row.ID, "already bound to that project")
	}
	// A cap of that name already living in the destination is somebody's cap: the
	// save would retire it with this body (its supersede lookup finds it as the
	// predecessor) and nothing would say so. A move does not decide which body wins.
	if clash, _, err := h.capRowFor(name, toProject); err == nil && capProjectMatches(clash.Project, toProject) {
		return errorResponse(fmt.Sprintf("move_cap: %q already exists in %q (row %d); the move would overwrite it — rename or remove that cap first", name, toProject, clash.ID))
	}
	// The lock runs on the set that would land in the project: the same rule
	// save_cap and the CAP.md parser enforce. It is not a metadata-only save, so
	// the exemption does not apply — a move is the way into the binding.
	if err := h.validateScriptSandboxForScope(true, false, meta.Scripts); err != nil {
		return errorResponse(fmt.Sprintf("move_cap: %v (the cap stays where it is)", err))
	}

	scriptsJSON, err := json.Marshal(meta.Scripts)
	if err != nil {
		return errorResponse(fmt.Sprintf("move_cap: render scripts: %v", err))
	}
	// Every field travels explicitly: the save would inherit an omitted one from
	// the row it edits, and here it would have no row to inherit from.
	moveParams := map[string]any{
		"name":        name,
		"description": meta.Description,
		"project":     toProject,
		"scope":       "project",
		"scripts":     string(scriptsJSON),
		"tested":      meta.Tested,
		"auto_active": meta.AutoActive,
		// The publication follows the cap, not the binding: an explicit value
		// keeps it, an empty one stays empty.
		"expose": meta.Expose,
		// Above the old row, so the export rewrites the file instead of being
		// held back by the delivered-body gate on a lower row version.
		"version": float64(meta.Version + 1),
		// The name exists already: the creation rule (a bare verb is no cap name)
		// guards inventions, not a cap that is being moved.
		"_move": true,
	}
	if row.Source != "" {
		moveParams["source"] = row.Source
	}
	if len(meta.Tags) > 0 {
		moveParams["tags"] = strings.Join(meta.Tags, ",")
	}
	if meta.TestDate != "" {
		moveParams["test_date"] = meta.TestDate
	}
	if len(meta.Requires) > 0 {
		moveParams["requires"] = strings.Join(meta.Requires, ",")
	}
	if len(meta.Actions) > 0 {
		actionsJSON, err := json.Marshal(meta.Actions)
		if err != nil {
			return errorResponse(fmt.Sprintf("move_cap: render actions: %v", err))
		}
		moveParams["actions"] = string(actionsJSON)
	}
	// The documentation is part of the cap, not of its binding. It travels like
	// every other field, because there is no row in the target to inherit it from.
	if meta.Purpose != "" {
		moveParams["purpose"] = meta.Purpose
	}
	if meta.Preamble != "" {
		moveParams["preamble"] = meta.Preamble
	}
	if len(meta.Sections) > 0 {
		sectionsJSON, err := json.Marshal(meta.Sections)
		if err != nil {
			return errorResponse(fmt.Sprintf("move_cap: render sections: %v", err))
		}
		moveParams["sections"] = string(sectionsJSON)
	}

	resp := h.handleSaveCapFrom(moveParams, "")
	if resp.Error != "" {
		return resp
	}
	var created struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(resp.Result, &created); err != nil {
		return errorResponse(fmt.Sprintf("move_cap: read the saved row: %v", err))
	}
	if created.ID == 0 {
		// Nothing to supersede with: the save answered without a row, and retiring
		// the source against id 0 would leave the cap with no active row at all.
		return errorResponse(fmt.Sprintf("move_cap: the save wrote no row (%s)", strings.TrimSpace(string(resp.Result))))
	}
	// The supersede lookup of save_cap deliberately refuses to retire a
	// project-independent row from a project save (YM-402). A move means it:
	// the source row stops serving every project, which is the operation the
	// caller asked for. The row is superseded, not deleted, so the chain keeps
	// what it was.
	if err := h.store.SupersedeLearningBatch([]int64{row.ID}, created.ID, "cap moved to project"); err != nil {
		return errorResponse(fmt.Sprintf("move_cap: row %d could not be retired (%v); the cap now exists in both bindings", row.ID, err))
	}
	// One line per move: the source row no longer serves other projects, and that
	// is not visible in any listing afterwards.
	log.Printf("[cap] moved %s from %q to %q (row %d -> %d)", name, logSafe(row.Project), logSafe(toProject), row.ID, created.ID)

	// The file has to follow the new binding, and the save above could not write it:
	// while that ran, the source row was still active, so the name had two bindings
	// and the export stays out of that fight (see writeCapToDisk). Retired now, the
	// name has one owner. Without this second attempt a row whose version trails the
	// delivered body would be skipped by the version gate, and the next start would
	// import the user-scope file back as a global cap.
	//
	// The re-export drops the row's import watermark, which the save could not carry
	// over: the written body states the binding, so the price is one conflict report
	// at the next install — the loud answer for a file that was changed on purpose.
	if newMeta, newProject, err := h.loadCapMeta(name, toProject); err == nil {
		capsDir := config.CapsDirPath(h.capsDir, h.dataDir)
		if err := writeCapToDisk(newMeta, newProject, capsDir, h.store, h.configuredDefaultSandbox(), true, h.projectSandboxLockEnforced()); err != nil {
			log.Printf("move_cap: re-export %s: %v", name, err)
		}
	} else {
		log.Printf("move_cap: re-export %s: %v", name, err)
	}

	return jsonResponse(map[string]any{
		"name":         name,
		"from_project": row.Project,
		"to_project":   toProject,
		"id":           created.ID,
		"superseded":   row.ID,
	})
}

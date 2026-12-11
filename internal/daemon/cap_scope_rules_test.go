package daemon

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carsteneu/yesmem/internal/capfile"
	"github.com/carsteneu/yesmem/internal/models"
)

// TestUnexposedCapStaysExecutableAndListable is the other half of the gate: the
// catalogue is the only surface expose filters. A cap that is not published must
// keep every way it was reachable before — execute_cap, get_caps, the scheduler
// and a cap calling a cap all run against the stored row, not the catalogue.
func TestUnexposedCapStaysExecutableAndListable(t *testing.T) {
	if testing.Short() {
		t.Skip("needs bash on PATH")
	}
	h, _ := mustHandler(t)
	los35bUnsandboxed(t, h)

	if resp := h.handleSaveCap(map[string]any{
		"name":         "quiet_helper",
		"description":  "not published",
		"handler_bash": "printf 'ran-quiet-helper'",
		"scope":        "user",
	}); resp.Error != "" {
		t.Fatalf("save: %s", resp.Error)
	}

	resp := h.handleExecuteCap(map[string]any{"name": "quiet_helper", "args": `{}`})
	if resp.Error != "" {
		t.Fatalf("execute_cap refused an unexposed cap: %s", resp.Error)
	}
	if !strings.Contains(string(resp.Result), "ran-quiet-helper") {
		t.Errorf("execute_cap output = %s, want the handler's output", resp.Result)
	}

	if answer := unmarshalCatalog(t, h.handleGetCapCatalog(map[string]any{})); len(answer.Caps) != 0 {
		t.Errorf("catalogue published an unexposed cap: %+v", answer.Caps)
	}

	// The scheduler and a cap-to-cap call resolve the row here, not through the
	// catalogue: an unexposed cap has to be found the same way.
	if _, _, err := h.capRowFor("quiet_helper", ""); err != nil {
		t.Errorf("capRowFor refused the unexposed cap: %v", err)
	}

	list := h.handleGetCaps(map[string]any{"name": "quiet_helper"})
	if list.Error != "" {
		t.Fatalf("get_caps: %s", list.Error)
	}
	if !strings.Contains(string(list.Result), "quiet_helper") {
		t.Errorf("get_caps does not find the unexposed cap: %s", list.Result)
	}
}

// TestExposePublishesOnlyToolScripts: publishing a cap never publishes a handler.
// A handler is not callable on its own, so a bundle that mixes both (telegram,
// rocketchat) contributes exactly its tool scripts to the catalogue.
func TestExposePublishesOnlyToolScripts(t *testing.T) {
	h, _ := mustHandler(t)
	seedCapScripts(t, h, "", CapMeta{
		Name:        "messenger",
		Description: "mixed cap",
		Expose:      "tool",
		Scripts: []ScriptMeta{
			toolScript("messenger_send", `{"type":"object","properties":{}}`),
			{Name: "messenger_poll", Kind: "handler", Runtime: "repl", Lang: "javascript", Body: "({}) => ({})"},
			{Name: "messenger_reply", Kind: "handler", Runtime: "repl", Lang: "javascript", Body: "({}) => ({})"},
		},
	})

	answer := unmarshalCatalog(t, h.handleGetCapCatalog(map[string]any{}))
	if len(answer.Caps) != 1 {
		t.Fatalf("catalogue = %+v, want the published cap", answer.Caps)
	}
	scripts := answer.Caps[0].Scripts
	if len(scripts) != 1 || scripts[0].Name != "messenger_send" {
		t.Errorf("published scripts = %+v, want only messenger_send", scripts)
	}
}

// TestHandleSaveCapBindsToTheCallersSessionProject is the default of requirement
// 2: a save that says nothing about scope lands in the project the calling
// session stands in, not in every project.
func TestHandleSaveCapBindsToTheCallersSessionProject(t *testing.T) {
	h, store := mustHandler(t)
	project := filepath.Join(t.TempDir(), "bound_repo")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	const sessionID = "opencode:ses_BIND"
	if err := store.UpsertSession(&models.Session{ID: sessionID, Project: project, StartedAt: time.Now()}); err != nil {
		t.Fatalf("upsert session: %v", err)
	}

	resp := h.handleSaveCap(map[string]any{
		"name":        "bound_cap",
		"description": "binds to the caller",
		"scripts":     `[{"name":"run","kind":"tool","runtime":"repl","body":"async () => ({})"}]`,
		"_session_id": sessionID,
	})
	if resp.Error != "" {
		t.Fatalf("save: %s", resp.Error)
	}
	rows, err := store.GetActiveLearnings("cap", "", "", "", 0)
	if err != nil {
		t.Fatalf("get caps: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(rows))
	}
	if rows[0].Project != project {
		t.Errorf("stored project = %q, want the caller's %q", rows[0].Project, project)
	}
}

// TestHandleSaveCapUsesTheInjectedCwdWhenNoSessionRowExists: the last identity
// source is the cwd the client injects, the same order execute_cap resolves.
func TestHandleSaveCapUsesTheInjectedCwdWhenNoSessionRowExists(t *testing.T) {
	h, store := mustHandler(t)
	project := filepath.Join(t.TempDir(), "cwd_repo")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	resp := h.handleSaveCap(map[string]any{
		"name":        "cwd_cap",
		"description": "binds to the cwd",
		"scripts":     `[{"name":"run","kind":"tool","runtime":"repl","body":"async () => ({})"}]`,
		"_cwd":        project,
	})
	if resp.Error != "" {
		t.Fatalf("save: %s", resp.Error)
	}
	rows, err := store.GetActiveLearnings("cap", "", "", "", 0)
	if err != nil {
		t.Fatalf("get caps: %v", err)
	}
	if len(rows) != 1 || rows[0].Project != project {
		t.Fatalf("stored rows = %+v, want one row bound to %q", rows, project)
	}
}

// TestHandleSaveCapWithoutProjectIsRefused: no project, no identity, no explicit
// scope is the case that used to land silently as a cap visible in every
// checkout. It is refused, and the message names both ways out.
func TestHandleSaveCapWithoutProjectIsRefused(t *testing.T) {
	h, store := mustHandler(t)
	resp := h.handleSaveCap(map[string]any{
		"name":        "homeless_cap",
		"description": "no identity",
		"scripts":     `[{"name":"run","kind":"tool","runtime":"repl","body":"async () => ({})"}]`,
	})
	if resp.Error == "" {
		t.Fatal("save_cap stored a cap without any project")
	}
	for _, want := range []string{"project", "scope"} {
		if !strings.Contains(resp.Error, want) {
			t.Errorf("error %q does not point at %q", resp.Error, want)
		}
	}
	rows, err := store.GetActiveLearnings("cap", "", "", "", 0)
	if err != nil {
		t.Fatalf("get caps: %v", err)
	}
	if len(rows) != 0 {
		t.Errorf("a refused save stored a row: %+v", rows)
	}
}

// TestHandleSaveCapExplicitUserScopeNeedsNoProject is the sanctioned way to a
// project-independent cap: the caller says it, and then no project is required.
func TestHandleSaveCapExplicitUserScopeNeedsNoProject(t *testing.T) {
	h, store := mustHandler(t)
	resp := h.handleSaveCap(map[string]any{
		"name":        "user_wide_cap",
		"description": "explicitly global",
		"scripts":     `[{"name":"run","kind":"tool","runtime":"repl","body":"async () => ({})"}]`,
		"scope":       "user",
	})
	if resp.Error != "" {
		t.Fatalf("save with scope=user: %s", resp.Error)
	}
	rows, err := store.GetActiveLearnings("cap", "", "", "", 0)
	if err != nil {
		t.Fatalf("get caps: %v", err)
	}
	if len(rows) != 1 || rows[0].Project != "" {
		t.Fatalf("stored rows = %+v, want one project-independent row", rows)
	}
}

// TestHandleSaveCapRefusesANonStringExpose: the value decides whether a cap
// becomes a tool, and it arrives from a client. A boolean or a number must not
// fall through the type assertion into "absent" and inherit the old answer — that
// would hide exactly the typo the parser and ParseCapMeta refuse.
func TestHandleSaveCapRefusesANonStringExpose(t *testing.T) {
	h, _ := mustHandler(t)
	resp := h.handleSaveCap(map[string]any{
		"name":        "typed_cap",
		"description": "expose as a boolean",
		"scripts":     `[{"name":"run","kind":"tool","runtime":"repl","body":"async () => ({})"}]`,
		"scope":       "user",
		"expose":      true,
	})
	if resp.Error == "" || !strings.Contains(resp.Error, "expose") {
		t.Fatalf("save_cap accepted expose: true: error=%q", resp.Error)
	}
}

// TestHandleSaveCapResponseNamesTheBinding: a save that resolves its project from
// the caller must say where it landed. The response names only id, version and name
// otherwise, so a caller that meant to edit a project-independent cap would get a
// project row and no sign of it.
func TestHandleSaveCapResponseNamesTheBinding(t *testing.T) {
	h, _ := mustHandler(t)
	project := filepath.Join(t.TempDir(), "named_repo")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	resp := h.handleSaveCap(map[string]any{
		"name":        "named_cap",
		"description": "binds from the cwd",
		"scripts":     `[{"name":"run","kind":"tool","runtime":"repl","body":"async () => ({})"}]`,
		"_cwd":        project,
	})
	if resp.Error != "" {
		t.Fatalf("save: %s", resp.Error)
	}
	var result map[string]any
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got, _ := result["project"].(string); got != project {
		t.Errorf("response project = %q, want %q — the caller has to see the binding it got", got, project)
	}
}

// TestHandleSaveCapMetadataOnlyEditOfAGlobalCapNamesTheRealProblem: an explicit
// project names a row that does not exist there, so this is not an edit of the
// project-independent cap either. The message must say that instead of "scripts is
// required for new caps", which reads as if the caller were creating a cap.
func TestHandleSaveCapMetadataOnlyEditOfAGlobalCapNamesTheRealProblem(t *testing.T) {
	h, _ := mustHandler(t)
	project := filepath.Join(t.TempDir(), "edit_repo")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	seedCapScripts(t, h, "", CapMeta{
		Name: "global_edit", Description: "global",
		Scripts: []ScriptMeta{toolScript("run", "{}")},
	})

	resp := h.handleSaveCap(map[string]any{
		"name":        "global_edit",
		"description": "trying to edit the global one",
		"project":     project,
	})
	if resp.Error == "" {
		t.Fatal("a metadata-only edit that found no row was accepted")
	}
	for _, want := range []string{"project-independent", "scope"} {
		if !strings.Contains(resp.Error, want) {
			t.Errorf("error %q does not name %q", resp.Error, want)
		}
	}
	if strings.Contains(resp.Error, "is required for new caps") {
		t.Errorf("error %q reports a missing body although the caller was editing", resp.Error)
	}
}

// TestHandleSaveCapFoldsTheCallerPathToItsCheckoutRoot: every reader folds a
// path to its checkout root before comparing (capRowFor, capRowsForProject). A row
// stored with the unfolded spelling of a subdirectory would be unreachable — not
// executable, not listable, not repairable. The fold therefore belongs at the
// write boundary.
func TestHandleSaveCapFoldsTheCallerPathToItsCheckoutRoot(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	h, store := mustHandler(t)
	root := filepath.Join(t.TempDir(), "checkout")
	sub := filepath.Join(root, "internal", "pkg")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if out, err := exec.Command("git", "init", "-q", root).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v (%s)", err, out)
	}

	resp := h.handleSaveCap(map[string]any{
		"name":        "subdir_cap",
		"description": "saved from a subdirectory",
		"scripts":     `[{"name":"run","kind":"tool","runtime":"repl","body":"async () => ({})"}]`,
		"_cwd":        sub,
	})
	if resp.Error != "" {
		t.Fatalf("save: %s", resp.Error)
	}
	rows, err := store.GetActiveLearnings("cap", "", "", "", 0)
	if err != nil {
		t.Fatalf("get caps: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(rows))
	}
	if rows[0].Project != root {
		t.Fatalf("stored project = %q, want the checkout root %q", rows[0].Project, root)
	}
	if _, _, err := h.capRowFor("subdir_cap", root); err != nil {
		t.Errorf("the stored row is not reachable from its own checkout: %v", err)
	}
}

// TestHandleSaveCapGenericNameHintNamesTheGlobalCap: the shipped caps carry the
// generic names this rule refuses. A caller that means to update one of them hits
// the rule (the global row cannot be its predecessor from a project), so the
// message has to name the way out.
func TestHandleSaveCapGenericNameHintNamesTheGlobalCap(t *testing.T) {
	h, _ := mustHandler(t)
	project := filepath.Join(t.TempDir(), "repo_x")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	seedCapScripts(t, h, "", CapMeta{
		Name: "deploy", Description: "the shipped one",
		Scripts: []ScriptMeta{toolScript("run", "{}")},
	})

	resp := h.handleSaveCap(map[string]any{
		"name":        "deploy",
		"description": "trying to update the shipped cap",
		"scripts":     `[{"name":"run","kind":"tool","runtime":"repl","body":"async () => ({ fixed: true })"}]`,
		"project":     project,
	})
	if resp.Error == "" {
		t.Fatal("the generic name was accepted for a new project row")
	}
	if !strings.Contains(resp.Error, "scope") {
		t.Errorf("error %q does not point at scope=user, the way to the existing cap", resp.Error)
	}
}

// TestCapNameIsSpecificWithoutAProjectOffersNoUnusableName: without a project
// there is no basename to prefix. The message must not hand out a placeholder that
// the name validator rejects.
func TestCapNameIsSpecificWithoutAProjectOffersNoUnusableName(t *testing.T) {
	err := capNameIsSpecific("deploy", "")
	if err == nil {
		t.Fatal("a generic name passed without a project")
	}
	if strings.ContainsAny(err.Error(), "<>") {
		t.Errorf("error %q offers a placeholder instead of usable text", err.Error())
	}
}

// TestHandleSaveCapRepairsTheProjectIndependentCap is the repair path the
// <caps-available> catalogue names: fix the body and save it again. A save that
// names no scope and no project edits the cap that exists — the shipped caps are
// project-independent, so an undeclared save must reach them instead of writing a
// project copy that shadows them and is not even published.
func TestHandleSaveCapRepairsTheProjectIndependentCap(t *testing.T) {
	h, store := mustHandler(t)
	project := filepath.Join(t.TempDir(), "repair_repo")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	seedCapScripts(t, h, "", CapMeta{
		Name: "telegram_repair", Description: "shipped, published",
		Version: 3,
		Expose:  "tool",
		Scripts: []ScriptMeta{toolScript("run", "{}")},
	})

	resp := h.handleSaveCap(map[string]any{
		"name":        "telegram_repair",
		"description": "shipped, published, repaired",
		"scripts":     `[{"name":"run","kind":"tool","runtime":"repl","body":"async () => ({ fixed: true })"}]`,
		"_cwd":        project,
	})
	if resp.Error != "" {
		t.Fatalf("repair: %s", resp.Error)
	}

	rows, err := store.GetActiveLearnings("cap", "", "", "", 0)
	if err != nil {
		t.Fatalf("get caps: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("active rows = %d, want 1: the repair must not fork the cap", len(rows))
	}
	if rows[0].Project != "" {
		t.Errorf("row project = %q, want the project-independent row updated", rows[0].Project)
	}
	meta := savedCapMeta(t, h, "telegram_repair", "")
	if meta.Version != 4 {
		t.Errorf("version = %d, want the row's 3 plus one", meta.Version)
	}
	if meta.Expose != "tool" {
		t.Errorf("expose = %q, want tool kept: the repair did not speak about publishing", meta.Expose)
	}
	if meta.Description != "shipped, published, repaired" {
		t.Errorf("description = %q, want the new one", meta.Description)
	}
}

// TestHandleSaveCapRepairsMetadataOnlyWithoutForking: the repair path also covers
// a save that carries no body — a description or tag fix. It must reach the
// project-independent row instead of writing a row the caller cannot run.
func TestHandleSaveCapRepairsMetadataOnlyWithoutForking(t *testing.T) {
	h, store := mustHandler(t)
	project := filepath.Join(t.TempDir(), "meta_repo")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	seedCapScripts(t, h, "", CapMeta{
		Name: "meta_cap", Description: "v1", Version: 2,
		Scripts: []ScriptMeta{toolScript("run", "{}")},
	})

	resp := h.handleSaveCap(map[string]any{
		"name":        "meta_cap",
		"description": "v2",
		"_cwd":        project,
	})
	if resp.Error != "" {
		t.Fatalf("metadata-only repair: %s", resp.Error)
	}
	rows, err := store.GetActiveLearnings("cap", "", "", "", 0)
	if err != nil {
		t.Fatalf("get caps: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("active rows = %d, want 1", len(rows))
	}
	meta := savedCapMeta(t, h, "meta_cap", "")
	if meta.Description != "v2" {
		t.Errorf("description = %q, want the new one", meta.Description)
	}
	if meta.Version != 3 {
		t.Errorf("version = %d, want the row's 2 plus one", meta.Version)
	}
	if len(meta.Scripts) != 1 {
		t.Errorf("scripts = %d, want the stored body kept", len(meta.Scripts))
	}
}

// TestHandleSaveCapExplicitProjectStillShadows: a project copy of a
// project-independent cap stays possible, but only when the caller asks for it.
func TestHandleSaveCapExplicitProjectStillShadows(t *testing.T) {
	h, store := mustHandler(t)
	project := filepath.Join(t.TempDir(), "copy_repo")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	seedCapScripts(t, h, "", CapMeta{
		Name: "shared_cap", Description: "global",
		Scripts: []ScriptMeta{toolScript("run", "{}")},
	})

	resp := h.handleSaveCap(map[string]any{
		"name":        "shared_cap",
		"description": "this project's copy",
		"scripts":     `[{"name":"run","kind":"tool","runtime":"repl","body":"async () => ({ local: true })"}]`,
		"project":     project,
	})
	if resp.Error != "" {
		t.Fatalf("save: %s", resp.Error)
	}
	rows, err := store.GetActiveLearnings("cap", "", "", "", 0)
	if err != nil {
		t.Fatalf("get caps: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("active rows = %d, want 2: the global cap and the project copy", len(rows))
	}
	if meta := savedCapMeta(t, h, "shared_cap", project); meta.Description != "this project's copy" {
		t.Errorf("project row = %q, want the caller's copy", meta.Description)
	}
	if meta := savedCapMeta(t, h, "shared_cap", ""); meta.Description != "global" {
		t.Errorf("global row = %q, want it left untouched", meta.Description)
	}
	// The copy is what the project runs; without this the test only proves two
	// rows coexist.
	if row, _, err := h.capRowFor("shared_cap", project); err != nil || row.Project != project {
		t.Fatalf("capRowFor in the project = %v (project %q), want the copy", err, row.Project)
	}
}

// TestHandleSaveCapUndeclaredEditsTheCallersOwnRow: when the caller's project
// already has a row of that name, that row is the one an undeclared save edits.
func TestHandleSaveCapUndeclaredEditsTheCallersOwnRow(t *testing.T) {
	h, store := mustHandler(t)
	project := filepath.Join(t.TempDir(), "own_repo")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	seedCapScripts(t, h, project, CapMeta{
		Name: "own_only", Description: "project row v1",
		Scripts: []ScriptMeta{toolScript("run", "{}")},
	})

	resp := h.handleSaveCap(map[string]any{
		"name":        "own_only",
		"description": "project row v2",
		"scripts":     `[{"name":"run","kind":"tool","runtime":"repl","body":"async () => ({ v: 2 })"}]`,
		"_cwd":        project,
	})
	if resp.Error != "" {
		t.Fatalf("save: %s", resp.Error)
	}
	rows, err := store.GetActiveLearnings("cap", "", "", "", 0)
	if err != nil {
		t.Fatalf("get caps: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("active rows = %d, want 1", len(rows))
	}
	if meta := savedCapMeta(t, h, "own_only", project); meta.Description != "project row v2" {
		t.Errorf("row = %q, want the caller's own row updated", meta.Description)
	}
}

// TestHandleSaveCapUndeclaredIgnoresAnotherProjectsRow: ambiguous is not a
// question here — the global row answers, and the other project's row stays.
func TestHandleSaveCapUndeclaredIgnoresAnotherProjectsRow(t *testing.T) {
	h, store := mustHandler(t)
	mine := filepath.Join(t.TempDir(), "mine_repo")
	foreign := filepath.Join(t.TempDir(), "foreign_repo")
	for _, dir := range []string{mine, foreign} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	seedCapScripts(t, h, "", CapMeta{
		Name: "mixed_cap", Description: "global",
		Scripts: []ScriptMeta{toolScript("run", "{}")},
	})
	seedCapScripts(t, h, foreign, CapMeta{
		Name: "mixed_cap", Description: "foreign",
		Scripts: []ScriptMeta{toolScript("run", "{}")},
	})

	resp := h.handleSaveCap(map[string]any{
		"name":        "mixed_cap",
		"description": "repaired globally",
		"scripts":     `[{"name":"run","kind":"tool","runtime":"repl","body":"async () => ({ global: true })"}]`,
		"_cwd":        mine,
	})
	if resp.Error != "" {
		t.Fatalf("save: %s", resp.Error)
	}
	if meta := savedCapMeta(t, h, "mixed_cap", ""); meta.Description != "repaired globally" {
		t.Errorf("global row = %q, want it updated", meta.Description)
	}
	if meta := savedCapMeta(t, h, "mixed_cap", foreign); meta.Description != "foreign" {
		t.Errorf("foreign row = %q, want it untouched", meta.Description)
	}
	rows, err := store.GetActiveLearnings("cap", "", "", "", 0)
	if err != nil {
		t.Fatalf("get caps: %v", err)
	}
	if len(rows) != 2 {
		t.Errorf("active rows = %d, want 2 (global + the untouched foreign row)", len(rows))
	}
}

// TestHandleSaveCapCleansTheInheritedProjectPath: the resolved project is what the
// save adopts as its binding. A path that reaches the right row through ".." must
// not be written forward in that spelling — the readers compare strings after
// folding, and a stored "x/../y" is a row nothing looks up again.
func TestHandleSaveCapCleansTheInheritedProjectPath(t *testing.T) {
	h, store := mustHandler(t)
	base := t.TempDir()
	clean := filepath.Join(base, "victim_repo")
	if err := os.MkdirAll(clean, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	unclean := filepath.Join(base, "other", "..", "victim_repo")

	resp := h.handleSaveCap(map[string]any{
		"name":        "clean_cap",
		"description": "arrives through a ..",
		"scripts":     `[{"name":"run","kind":"tool","runtime":"repl","body":"async () => ({})"}]`,
		"_cwd":        unclean,
	})
	if resp.Error != "" {
		t.Fatalf("save: %s", resp.Error)
	}
	rows, err := store.GetActiveLearnings("cap", "", "", "", 0)
	if err != nil {
		t.Fatalf("get caps: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(rows))
	}
	if rows[0].Project != clean {
		t.Errorf("stored project = %q, want the cleaned %q", rows[0].Project, clean)
	}
}

// TestCapRowForDistinguishesNotFoundFromAReadError: the save resolves its target
// with capRowFor. "no such cap" is a new name; a failed read is not — treating it
// as a new name would write a fork instead of editing the row that is there.
func TestCapRowForDistinguishesNotFoundFromAReadError(t *testing.T) {
	h, _ := mustHandler(t)
	if _, _, err := h.capRowFor("never_saved", ""); !errors.Is(err, errCapNotFound) {
		t.Fatalf("err = %v, want errCapNotFound", err)
	}
}

// TestHandleSaveCapRefusesAGenericNameForANewCap: a cap named "deploy" says
// nothing about whose deploy it is and collides with the next one. The message
// carries the concrete name the caller should have used.
func TestHandleSaveCapRefusesAGenericNameForANewCap(t *testing.T) {
	h, _ := mustHandler(t)
	project := filepath.Join(t.TempDir(), "demo_repo")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	resp := h.handleSaveCap(map[string]any{
		"name":        "deploy",
		"description": "generic",
		"scripts":     `[{"name":"run","kind":"tool","runtime":"repl","body":"async () => ({})"}]`,
		"project":     project,
	})
	if resp.Error == "" {
		t.Fatal("save_cap accepted the generic name deploy for a new cap")
	}
	for _, want := range []string{"deploy", "demo_repo_deploy"} {
		if !strings.Contains(resp.Error, want) {
			t.Errorf("error %q does not carry %q", resp.Error, want)
		}
	}
}

// TestHandleSaveCapGenericNameInUserScopeIsAlsoRefused: the check is about the
// name, not the binding, so an explicit project-independent save does not escape
// it.
func TestHandleSaveCapGenericNameInUserScopeIsAlsoRefused(t *testing.T) {
	h, _ := mustHandler(t)
	resp := h.handleSaveCap(map[string]any{
		"name":        "test",
		"description": "generic",
		"scripts":     `[{"name":"run","kind":"tool","runtime":"repl","body":"async () => ({})"}]`,
		"scope":       "user",
	})
	if resp.Error == "" {
		t.Fatal("save_cap accepted the generic name test for a new cap")
	}
}

// TestHandleSaveCapAllowsAGenericNameOnUpdate: the rule guards creation, not the
// owner of an existing cap. A cap that already carries the name stays editable —
// renaming live caps is not this change's job.
func TestHandleSaveCapAllowsAGenericNameOnUpdate(t *testing.T) {
	h, _ := mustHandler(t)
	project := filepath.Join(t.TempDir(), "demo_repo")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	seedCapScripts(t, h, project, CapMeta{
		Name: "deploy", Description: "the existing one",
		Scripts: []ScriptMeta{toolScript("run", `{"type":"object","properties":{}}`)},
	})

	resp := h.handleSaveCap(map[string]any{
		"name":        "deploy",
		"description": "the existing one, repaired",
		"scripts":     `[{"name":"run","kind":"tool","runtime":"repl","body":"async () => ({ fixed: true })"}]`,
		"project":     project,
	})
	if resp.Error != "" {
		t.Fatalf("an update of an existing cap was refused: %s", resp.Error)
	}
}

// TestHandleSaveCapAllowsAGenericNameFromAFileImport: the bundled CAP.md named
// deploy is delivered by the installer and imported from disk. The name rule is
// about what a caller invents, not about the files yesmem ships.
func TestHandleSaveCapAllowsAGenericNameFromAFileImport(t *testing.T) {
	h, _ := mustHandler(t)
	dir := filepath.Join(t.TempDir(), "deploy")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	path := filepath.Join(dir, "CAP.md")
	src := "---\nname: deploy\ndescription: \"bundled deploy\"\nscope: user\n---\n\n## Purpose\nx\n\n## Scripts\n\n### run\nkind: tool\n\n```javascript\nasync () => ({})\n```\n"
	if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	cf, err := capfile.Parse(data)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if resp := h.handleSaveCapFrom(CapFileToParams(*cf), path); resp.Error != "" {
		t.Fatalf("a CAP.md import was refused: %s", resp.Error)
	}
}

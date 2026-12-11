package daemon

import (
	"sort"
	"strconv"
	"strings"

	"github.com/carsteneu/yesmem/internal/capfile"
	"github.com/carsteneu/yesmem/internal/guard"
	"github.com/carsteneu/yesmem/internal/models"
	"github.com/carsteneu/yesmem/internal/textutil"
)

// maxCapDescriptionChars bounds one catalogue line: wide enough for a cap's full scope sentence, still one bounded line.
const maxCapDescriptionChars = 300

// maxCapCatalogueLines bounds the list itself. An installation can hold hundreds of caps; the prompt is a
// prefix the gateway caches, but its size is still per-call input to a model, and the tail of a 200-line list
// is not worth the tokens.
const maxCapCatalogueLines = 60

// maxPlanSummaryChars bounds the plan block. A plan is one screen by design; a longer one is truncated rather
// than dropped, because the first lines carry the phase that is running.
const maxPlanSummaryChars = 1200

// maxPlanItemChars bounds one plan line. The plan is model-authored text that reaches a prompt, so a line is
// flattened and capped like every other untrusted string in this prompt.
const maxPlanItemChars = 200

// capCatalogueFor is the capability half of the tools question. The guard core holds no store, so the caller
// renders the catalogue; a store error leaves the prompt without caps rather than failing the advice.
func (h *Handler) capCatalogueFor(project string) string {
	if h.store == nil {
		return ""
	}
	rows, err := h.capRowsForProject(project)
	if err != nil {
		return ""
	}
	return renderCapCatalogue(rows)
}

// renderCapCatalogue turns cap rows into one sorted line per cap. Own rows come first from the store, so the
// first row of a name is the one that answers; a retired cap is hidden even when its row is still active,
// because an installation that only received a new binary never ran the retirement step.
func renderCapCatalogue(rows []models.Learning) string {
	seen := make(map[string]bool, len(rows))
	lines := make([]string, 0, len(rows))
	for _, row := range rows {
		meta, err := ParseCapMeta(row.Context)
		if err != nil || capfile.IsRetiredCap(meta.Name) || seen[meta.Name] {
			continue
		}
		seen[meta.Name] = true
		description := textutil.SingleLine(meta.Description, maxCapDescriptionChars)
		if description == "" {
			lines = append(lines, meta.Name)
			continue
		}
		lines = append(lines, meta.Name+" — "+description)
	}
	sort.Strings(lines)
	if len(lines) > maxCapCatalogueLines {
		hidden := len(lines) - maxCapCatalogueLines
		lines = append(lines[:maxCapCatalogueLines], "("+strconv.Itoa(hidden)+" more caps; use get_caps)")
	}
	return strings.Join(lines, "\n")
}

// activePlanSummary renders the calling thread's plan as an outline. Empty when the thread has no plan, which
// is the normal case outside a loop: the prompt then carries no plan block at all.
//
// The rendering happens under the read lock: reading the *Plan after Unlock raced against a concurrent
// update_plan mutating the same struct (the same hazard handler_plan.go names for persistPlan).
func activePlanSummary(threadID string) string {
	if threadID == "" {
		return ""
	}
	planStore.RLock()
	defer planStore.RUnlock()
	plan := planStore.plans[threadID]
	if plan == nil || plan.Status != "active" {
		// A completed plan must not be advertised as the active one: the heading would assert something the
		// plan itself denies, and the advisor would steer by finished work (GetActivePlan filters the same way).
		return ""
	}
	var rendered []string
	if len(plan.Items) > 0 {
		for _, item := range plan.Items {
			status := item.Status
			if status == "" {
				status = "pending"
			}
			// The plan is model-authored: an item containing a blank line and a section heading would forge the
			// prompts's own structure ("PROPOSED CALL:", "CAPABILITIES:"). One line per item, flattened.
			line := "- " + textutil.SingleLine(item.Content, maxPlanItemChars) + " (" + status + ")"
			if item.Reason != "" {
				line += ": " + textutil.SingleLine(item.Reason, maxPlanItemChars)
			}
			rendered = append(rendered, line)
		}
	} else {
		for _, line := range strings.Split(plan.Content, "\n") {
			rendered = append(rendered, textutil.SingleLine(line, maxPlanItemChars))
		}
	}
	return truncateRunes(strings.Join(rendered, "\n"), maxPlanSummaryChars)
}

// guardToolsRequest fills the three parts of the tools question that belong to the daemon: the capability
// catalogue for the call's project, the plan of the calling thread, and the roots the code index answers for.
func (h *Handler) guardToolsRequest(req guard.Request, params map[string]any) guard.Request {
	req.Caps = h.capCatalogueFor(req.CWD)
	req.Plan = activePlanSummary(stringOr(params, "thread_id", ""))
	req.IndexedRoots = h.indexedRoots()
	return req
}

// indexedRoots is the boundary every code-tool recommendation has to respect. A store error leaves the list
// empty: the advisor then knows of no indexed root and stays quiet about code tools, which is the safe direction.
func (h *Handler) indexedRoots() []string {
	if h.store == nil {
		return nil
	}
	roots, err := h.store.ScannedProjectRoots()
	if err != nil {
		return nil
	}
	return roots
}

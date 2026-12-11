package daemon

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// identityCallerAllowlist names every production function that resolves a caller
// identity, and what it does with the answer. resolveSessionID answers with an
// attributed identity or "" — the list records, per caller, how the empty answer
// is handled, so a new caller has to state that before it is added.
var identityCallerAllowlist = map[string]string{
	"handleSpawnAgent":        "empty caller_session: the agent gets no DONE target",
	"handleUpdateAgentStatus": "empty → callerIdentityUnknown error, no row touched",
	"handleActivateCap":       "empty → callerIdentityUnknown error",
	"handleDeactivateCap":     "empty → callerIdentityUnknown error",
	"handleGetActiveCaps":     "empty → callerIdentityUnknown error",
	"handleScratchpadWrite":   "empty → no owner, no heartbeat write",
	"handleScratchpadAppend":  "empty → no owner, no heartbeat write",
	"handleStartDialog":       "empty → callerIdentityUnknown error",
	"handleCheckMessages":     "empty → callerIdentityUnknown error",
	"handleCheckInvitations":  "empty → callerIdentityUnknown error",
	"handleEndDialog":         "empty → callerIdentityUnknown error",
	"handleWhoami":            "reported as is_agent:false with no session id",
}

// provenSessionIDCallers are the functions that reach the resolver directly
// instead of through resolveSessionID. They are held to the same rule.
var provenSessionIDCallers = map[string]string{
	"resolveSessionID": "the single entry point — delegates with the caller's key",
	"handleSendTo":     "sender label and the implicit ACK; an empty sender is not acknowledged",
	"deliveryCaller":   "the caller a delivery is attributed to; empty means no proven sender",
	"handlePin":        "pin owner, so /clear can delete it; empty leaves the pin project-bound",
	"handleRemember":   "the learning's session; empty stores none",
}

// retiredResolvers are the guessing seams. They were deleted with the
// last-writer-wins fallback (Learning #129767) and must not return under any name
// in this package's non-test code.
var retiredResolvers = []string{"resolveActiveSessionFallback", "logGuessedSession"}

// TestIdentityResolversStayProvenOnly walks the package's non-test files and
// fails when
//   - a retired guessing seam appears again,
//   - resolveSessionID or provenSessionID is called from a function that is not on
//     its allowlist,
//   - an allowlisted call site has disappeared (a stale list entry).
//
// resolveSessionIDFromPID is not listed: it resolves from pidMap, PID file and the
// agents table only, so it carries no guessing branch to guard.
func TestIdentityResolversStayProvenOnly(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read package dir: %v", err)
	}

	fset := token.NewFileSet()
	callers := map[string][]string{} // enclosing function → resolveSessionID sites
	direct := map[string][]string{}  // enclosing function → provenSessionID sites
	retired := map[string][]string{} // retired identifier → sites
	persisted := []string{}          // reads of the last-writer proxy state
	scanned := 0

	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Join(".", name), nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		scanned++
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			enclosing := fn.Name.Name
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if call, ok := n.(*ast.CallExpr); ok {
					if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "GetProxyState" && len(call.Args) > 0 {
						if lit, ok := call.Args[0].(*ast.BasicLit); ok && strings.Contains(lit.Value, "active_session") {
							// The persisted half of the removed fallback: reading it as an
							// identity brings the last-writer-wins guess back under a new name.
							persisted = append(persisted, fset.Position(call.Pos()).String())
						}
					}
				}
				sel, ok := n.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				switch sel.Sel.Name {
				case "resolveSessionID":
					callers[enclosing] = append(callers[enclosing], fset.Position(sel.Pos()).String())
				case "provenSessionID":
					direct[enclosing] = append(direct[enclosing], fset.Position(sel.Pos()).String())
				}
				for _, retiredName := range retiredResolvers {
					if sel.Sel.Name == retiredName {
						retired[retiredName] = append(retired[retiredName], fset.Position(sel.Pos()).String())
					}
				}
				return true
			})
			if fn.Name.Name == "resolveActiveSessionFallback" || fn.Name.Name == "logGuessedSession" {
				retired[fn.Name.Name] = append(retired[fn.Name.Name], fset.Position(fn.Pos()).String())
			}
		}
	}
	if scanned == 0 {
		t.Fatal("scanned no production files — the guard proved nothing")
	}

	for _, site := range persisted {
		t.Errorf("%s reads the last-writer proxy state as an identity — that is the removed fallback under a new name", site)
	}

	for _, name := range retiredResolvers {
		if sites := retired[name]; len(sites) > 0 {
			t.Errorf("guessing seam %s is back at %s — identity must come from provenSessionID only", name, strings.Join(sites, ", "))
		}
	}

	checkAllowlist(t, "resolveSessionID", callers, identityCallerAllowlist)
	checkAllowlist(t, "provenSessionID", direct, provenSessionIDCallers)
}

// checkAllowlist compares one resolver's call sites against its allowlist in both
// directions: an unlisted caller and a stale entry are both findings.
func checkAllowlist(t *testing.T, resolver string, callers map[string][]string, allowlist map[string]string) {
	t.Helper()
	var unknown []string
	for fn := range callers {
		if _, ok := allowlist[fn]; !ok {
			unknown = append(unknown, fn)
		}
	}
	sort.Strings(unknown)
	for _, fn := range unknown {
		t.Errorf("%s resolves a caller identity in %s but is not on its allowlist (sites: %s) — state how it handles an empty answer, then add it",
			resolver, fn, strings.Join(callers[fn], ", "))
	}

	var stale []string
	for fn := range allowlist {
		if len(callers[fn]) == 0 {
			stale = append(stale, fn)
		}
	}
	sort.Strings(stale)
	for _, fn := range stale {
		t.Errorf("the allowlist for %s names %s, but it no longer resolves an identity — drop the entry", resolver, fn)
	}
}

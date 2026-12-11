package daemon

import (
	"fmt"
	"log"
	"regexp"
	"strings"

	"github.com/carsteneu/yesmem/internal/proxy"
)

// codexSpawnArgs assembles the codex argv for a fresh spawn or a resume. A
// non-empty model reaches the process as --model (codex --help: -m/--model
// MODEL); without the flag codex silently runs its own default while the
// agent row claims the enforced model (cold review F2).
func codexSpawnArgs(workDir string, resume bool, sessionID, model string) []string {
	var args []string
	if resume {
		args = []string{"resume", sessionID}
	}
	args = append(args,
		"--cd", workDir,
		"--no-alt-screen",
		"-c", fmt.Sprintf("approval_policy={granular={mcp_elicitations=true,sandbox_approval=true,rules=true,request_permissions=true,skill_approval=true}}"),
	)
	if model != "" {
		args = append(args, "--model", model)
	}
	return args
}

// defaultOpencodeSpawnModel was removed — opencode now behaves like all other
// backends: when model is empty, the daemon omits the --model flag entirely,
// letting opencode pick its default from its own configuration (opencode.json
// model key, auto-discovered models.json, or built-in first-entry default).
//
// Previously this was "zai/deepseek-v4-pro" (learning #76240, corrected to
// deepseek/deepseek-v4-pro in #80677). Removed because the daemon has no
// business hardcoding model strings — that's opencode's config responsibility.
//
// See Learning #80677 for the full history of model-string corrections.

// resolveSpawnModel resolves a user-supplied model argument for agent spawn.
//
//   - Empty model returns "" for ALL backends (lets the CLI/backend pick its
//     own default from its configuration — opencode.json model key, models.json
//     first-entry, or built-in defaults).
//   - Models containing "/" are returned verbatim (already provider-qualified).
//   - Bare model names are looked up in providerMap (lowercased). On hit,
//     "providerID/modelID" is returned. Note that coding-plan providers
//     (e.g. "zai-coding-plan") ARE part of providerMap — they are ordinary
//     providers, not a separate class, and they often carry models the free
//     tier also lists. When several providers carry the same bare modelID, a
//     credential-backed provider wins over a credential-free one, then the
//     alphabetically-first ProviderID; the user resolves the rest explicitly
//     with "provider/model".
//   - Unknown bare names log a warning and pass through unchanged (best-effort,
//     no error — user may know something the auto-discovery doesn't).
//
// providerMap may be nil (auto-discovery unavailable); bare lookups then miss
// and fall through to the passthrough-with-warning path.
func resolveSpawnModel(model, backend string, providerMap map[string]string) string {
	if model == "" {
		return ""
	}
	if strings.Contains(model, "/") {
		return model
	}
	if providerMap != nil {
		if providerID, ok := providerMap[strings.ToLower(model)]; ok {
			return providerID + "/" + model
		}
	}
	log.Printf("[agents] WARNING: bare model %q not in auto-discovered provider map; passing through unchanged", model)
	return model
}

// classifyModelArg is the single pattern check for a spawn model string:
// a model name may carry one provider prefix and otherwise only word
// characters, dots and dashes, bounded in length. It refuses leading-dash
// values (flag injection into argv), control characters/newlines (log and
// PTY forgery) and overlong spellings. Both ingestion points share it: the
// spawn_agent model parameter and the agents.default_model config value.
var spawnModelPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]+(/[A-Za-z0-9][A-Za-z0-9._-]*)?$`)

// checkSpawnModel validates one model string for spawn_agent; empty is fine
// (defaulting decides). It is the F1 guard from the 5.4 review: the same
// pattern theme names use in spawn_theme.go, adapted for provider-qualified
// model names.
func (h *Handler) checkSpawnModel(model string) (Response, bool) {
	if model == "" {
		return Response{}, true
	}
	if len(model) > 128 || !spawnModelPattern.MatchString(model) {
		return errorResponse(fmt.Sprintf("model %q is not a valid model name (allowed: letters, digits, '.', '_', '-', one optional provider/ prefix, max 128 chars)", agentSpawnLabel(model))), false
	}
	return Response{}, true
}

// resolvedAgentModel resolves a bare model name through auto-discovery. The map
// comes from a file-stamp cache, so a credential added after start ("opencode
// auth login") resolves on the next spawn without a daemon restart, and the
// megabyte-sized models.json is not re-parsed for every spawn (YM-262).
func (h *Handler) resolvedAgentModel(model, backend string) string {
	return resolveSpawnModel(model, backend, proxy.BuildModelProviderMapCached())
}

// modelsMatch reports whether two model spellings name the same model, and it
// fails closed: a spelling counts as the same model only when both sides
// resolve to the identical provider-qualified string, or when one side is a
// bare name the provider map resolves to the other side's provider. A bare
// name the map does not know matches only its own identical spelling — never
// a qualified spelling (that would let any provider impersonate the enforced
// modelID). Empty never matches a non-empty value.
//
// The comparison is string-based on purpose: resolving through
// resolveSpawnModel would log a WARNING per check for every bare model the
// provider map does not carry (5.2 F4). resolveModelQuiet mirrors
// resolveSpawnModel without the warning.
func modelsMatch(a, b string, providerMap map[string]string) bool {
	if a == "" || b == "" {
		return a == b
	}
	return resolveModelQuiet(a, providerMap) == resolveModelQuiet(b, providerMap)
}

func resolveModelQuiet(model string, providerMap map[string]string) string {
	if providerMap == nil || strings.Contains(model, "/") {
		return model
	}
	if providerID, ok := providerMap[strings.ToLower(model)]; ok {
		return providerID + "/" + model
	}
	return model
}

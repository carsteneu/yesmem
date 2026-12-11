package daemon

import (
	"os"
	"strings"
	"testing"
)

func TestHandleSpawnAgentRejectsUnsafeModelValues(t *testing.T) {
	h, _ := mustHandler(t)
	h.dataDir = t.TempDir()
	h.agentDefaultBackend = "claude"

	for _, model := range []string{"--dangerous", "bad\nmodel", strings.Repeat("a", 200)} {
		resp := h.handleSpawnAgent(map[string]any{
			"project":  "proj",
			"work_dir": t.TempDir(),
			"section":  "unsafe-model-task",
			"backend":  "claude",
			"model":    model,
		})
		if resp.Error == "" {
			t.Fatalf("model %q must be refused (unsafe value)", model)
		}
		if !strings.Contains(resp.Error, "model") {
			t.Fatalf("error for model %q should name the model field: %s", model, resp.Error)
		}
	}
}

func TestModelsMatchFailsClosedOnCrossProvider(t *testing.T) {
	// Default bare/unresolved vs caller qualified with the same modelID but a
	// different provider: must NOT match (fail-closed enforcement).
	if modelsMatch("evil/fast-coder-max", "fast-coder-max", nil) {
		t.Fatal("cross-provider spelling with same modelID must not match an unresolved bare default")
	}
	// Default qualified vs caller bare that resolves to a DIFFERENT provider:
	// bare "fast-coder-max" resolving to zai must not match an enforced
	// gateway/ default (fail-closed), while the same bare name matches a
	// zai/ default (identical resolution on both sides).
	if modelsMatch("fast-coder-max", "gateway/fast-coder-max", map[string]string{"fast-coder-max": "zai"}) {
		t.Fatal("bare name resolving to zai must not match enforced gateway/ default")
	}
	if !modelsMatch("fast-coder-max", "zai/fast-coder-max", map[string]string{"fast-coder-max": "zai"}) {
		t.Fatal("bare name resolving to zai must match zai/ default")
	}
	// Same provider via map still matches.
	if !modelsMatch("fast-coder-max", "gateway/fast-coder-max", map[string]string{"fast-coder-max": "gateway"}) {
		t.Fatal("bare name resolving to the same provider must match")
	}
}

func TestCodexSpawnPlanCarriesModelArg(t *testing.T) {
	// The codex argv builder is inline in spawnAgentProcess; assert via the
	// same construction the handler uses: model != "" must reach argv as
	// --model (cold review F2). Driven through a stubbed spawn is too heavy
	// here, so this test pins the argv assembly rule on the helper the
	// handler actually calls for codex.
	args := codexSpawnArgs("/work", false, "", "gateway/fast-coder-max")
	if !containsArg(args, "--model") {
		t.Fatalf("codex argv %v must carry --model when a model is set", args)
	}
	empty := codexSpawnArgs("/work", false, "", "")
	if containsArg(empty, "--model") {
		t.Fatalf("codex argv %v must not carry --model when no model is set", empty)
	}
}

func containsArg(args []string, want string) bool {
	for _, a := range args {
		if a == want {
			return true
		}
	}
	return false
}

func TestSchedulerSpawnPassesModelOverride(t *testing.T) {
	src, err := os.ReadFile("handler_scheduler.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), `"model_override": true`) {
		t.Fatal("scheduler spawn must pass model_override=true so job models are not refused by agents.enforce_model")
	}
}

func TestOpenAgentTerminalDefaultModelApplied(t *testing.T) {
	h, s := mustHandler(t)
	h.dataDir = t.TempDir()
	h.agentDefaultModel = "gateway/fast-coder-max"

	resp := h.handleOpenAgentTerminal(map[string]any{
		"project":  "proj",
		"work_dir": t.TempDir(),
		"backend":  "opencode",
	})
	if resp.Error != "" {
		t.Fatalf("unexpected error: %s", resp.Error)
	}
	id, _ := resultMap(t, resp)["agent_id"].(string)
	agent, err := s.AgentGet(id)
	if err != nil {
		t.Fatalf("get agent: %v", err)
	}
	if agent.Model != "gateway/fast-coder-max" {
		t.Fatalf("terminal agent Model = %q, want default %q", agent.Model, "gateway/fast-coder-max")
	}
}

func TestSetConfigAgentsModelKeysUpdateHandlerFields(t *testing.T) {
	h, _ := mustHandler(t)
	h.dataDir = t.TempDir()

	resp := h.Handle(Request{Method: "set_config", Params: map[string]any{
		"key": "agents.default_model", "value": "gateway/fast-coder-max",
	}})
	if resp.Error != "" {
		t.Fatalf("set agents.default_model: %s", resp.Error)
	}
	if h.agentDefaultModel != "gateway/fast-coder-max" {
		t.Fatalf("handler field agentDefaultModel = %q, want gateway/fast-coder-max", h.agentDefaultModel)
	}

	resp = h.Handle(Request{Method: "set_config", Params: map[string]any{
		"key": "agents.enforce_model", "value": "true",
	}})
	if resp.Error != "" {
		t.Fatalf("set agents.enforce_model: %s", resp.Error)
	}
	if !h.agentEnforceModel {
		t.Fatal("handler field agentEnforceModel = false, want true after set_config")
	}
}

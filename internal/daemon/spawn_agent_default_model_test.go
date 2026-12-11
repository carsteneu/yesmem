package daemon

import (
	"strings"
	"testing"
)

func TestHandleSpawnAgentDefaultModelAppliedWhenEmpty(t *testing.T) {
	h, s := mustHandler(t)
	h.dataDir = t.TempDir()
	h.agentDefaultBackend = "claude"
	h.agentDefaultModel = "gateway/fast-coder-max"

	resp := h.handleSpawnAgent(map[string]any{
		"project":  "proj",
		"work_dir": t.TempDir(),
		"section":  "default-model-task",
	})
	if resp.Error != "" {
		t.Fatalf("unexpected error: %s", resp.Error)
	}
	id, _ := resultMap(t, resp)["id"].(string)
	agent, err := s.AgentGet(id)
	if err != nil {
		t.Fatalf("get agent: %v", err)
	}
	if agent.Model != "gateway/fast-coder-max" {
		t.Fatalf("agent.Model = %q, want config default %q", agent.Model, "gateway/fast-coder-max")
	}
}

func TestHandleSpawnAgentExplicitModelKeptWhenNotEnforced(t *testing.T) {
	h, s := mustHandler(t)
	h.dataDir = t.TempDir()
	h.agentDefaultBackend = "claude"
	h.agentDefaultModel = "gateway/fast-coder-max"
	h.agentEnforceModel = false

	resp := h.handleSpawnAgent(map[string]any{
		"project":  "proj",
		"work_dir": t.TempDir(),
		"section":  "explicit-model-task",
		"model":    "deepseek-v4-pro",
	})
	if resp.Error != "" {
		t.Fatalf("unexpected error: %s", resp.Error)
	}
	id, _ := resultMap(t, resp)["id"].(string)
	agent, err := s.AgentGet(id)
	if err != nil {
		t.Fatalf("get agent: %v", err)
	}
	if agent.Model != "deepseek-v4-pro" {
		t.Fatalf("agent.Model = %q, want explicit %q", agent.Model, "deepseek-v4-pro")
	}
}

func TestHandleSpawnAgentEnforcedModelRefusesOtherModel(t *testing.T) {
	h, _ := mustHandler(t)
	h.dataDir = t.TempDir()
	h.agentDefaultBackend = "claude"
	h.agentDefaultModel = "gateway/fast-coder-max"
	h.agentEnforceModel = true

	resp := h.handleSpawnAgent(map[string]any{
		"project":  "proj",
		"work_dir": t.TempDir(),
		"section":  "enforced-refuse-task",
		"model":    "deepseek-v4-pro",
	})
	if resp.Error == "" {
		t.Fatal("expected refusal for non-enforced model without override")
	}
	if !strings.Contains(resp.Error, "gateway/fast-coder-max") {
		t.Fatalf("error %q does not name the enforced model", resp.Error)
	}
	if !strings.Contains(resp.Error, "model_override") {
		t.Fatalf("error %q does not name the model_override parameter", resp.Error)
	}
}

func TestHandleSpawnAgentEnforcedModelAcceptsOverrideFlag(t *testing.T) {
	h, s := mustHandler(t)
	h.dataDir = t.TempDir()
	h.agentDefaultBackend = "claude"
	h.agentDefaultModel = "gateway/fast-coder-max"
	h.agentEnforceModel = true

	resp := h.handleSpawnAgent(map[string]any{
		"project":        "proj",
		"work_dir":       t.TempDir(),
		"section":        "enforced-override-task",
		"model":          "deepseek-v4-pro",
		"model_override": true,
	})
	if resp.Error != "" {
		t.Fatalf("unexpected error with model_override: %s", resp.Error)
	}
	id, _ := resultMap(t, resp)["id"].(string)
	agent, err := s.AgentGet(id)
	if err != nil {
		t.Fatalf("get agent: %v", err)
	}
	if agent.Model != "deepseek-v4-pro" {
		t.Fatalf("agent.Model = %q, want override model %q", agent.Model, "deepseek-v4-pro")
	}
}

func TestHandleSpawnAgentEnforcedModelAcceptsBareSpellingOfSameModel(t *testing.T) {
	h, s := mustHandler(t)
	h.dataDir = t.TempDir()
	h.agentDefaultBackend = "claude"
	// Bare default (no provider knowledge needed): the identical bare
	// spelling is the only fail-closed match (security review F2).
	h.agentDefaultModel = "fast-coder-max"
	h.agentEnforceModel = true

	resp := h.handleSpawnAgent(map[string]any{
		"project":  "proj",
		"work_dir": t.TempDir(),
		"section":  "enforced-bare-task",
		"model":    "fast-coder-max",
	})
	if resp.Error != "" {
		t.Fatalf("bare spelling of the enforced model must be accepted, got: %s", resp.Error)
	}
	id, _ := resultMap(t, resp)["id"].(string)
	agent, err := s.AgentGet(id)
	if err != nil {
		t.Fatalf("get agent: %v", err)
	}
	if agent.Model != "fast-coder-max" {
		t.Fatalf("agent.Model = %q, want explicit bare spelling %q", agent.Model, "fast-coder-max")
	}
}

func TestHandleSpawnAgentNoDefaultKeepsEmptyModel(t *testing.T) {
	h, s := mustHandler(t)
	h.dataDir = t.TempDir()
	h.agentDefaultBackend = "claude"
	// agentDefaultModel stays "" — behavior must be unchanged.

	resp := h.handleSpawnAgent(map[string]any{
		"project":  "proj",
		"work_dir": t.TempDir(),
		"section":  "no-default-task",
	})
	if resp.Error != "" {
		t.Fatalf("unexpected error: %s", resp.Error)
	}
	id, _ := resultMap(t, resp)["id"].(string)
	agent, err := s.AgentGet(id)
	if err != nil {
		t.Fatalf("get agent: %v", err)
	}
	if agent.Model != "" {
		t.Fatalf("agent.Model = %q, want empty (unchanged behavior without default_model)", agent.Model)
	}
}

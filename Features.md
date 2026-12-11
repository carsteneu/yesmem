# YesMem — Features

> Long-term memory system for Claude Code.
> Not memory FOR an agent, but memory AS agent.

YesMem adds permanent memory, self-configuring routing, and multi-agent orchestration to Claude Code, OpenCode, and Codex. Works with API keys and subscription plans.

---

## Architecture

```
LLM Client  ──→  Proxy (:9099)  ──→  Upstream API
                    │
              Daemon (sqlite + vector DB)
                    │
         ┌─────────┼──────────┐
    MCP Tools   Hooks    Scheduled Agents
```

- **Proxy:** HTTP middleware. Context collapsing (Sawtooth), prompt cache optimization, system prompt rewrite, provider auto-discovery. Optional — YesMem works without it in MCP-only mode.
- **Daemon:** Persistent backend. SQLite for structured data, vector store for semantic search. Single process, local-first, zero cloud.
- **MCP Server:** Thin stdio interface for Claude Code. All 74 memory tools exposed.
- **Hooks:** Event-driven Claude Code integration (SessionStart, PreToolUse, PostToolUseFailure, UserPromptSubmit).

---

## Feature Overview

### Memory & Knowledge Engine
[→ Full documentation](docs/features/memory.md)

- **Session indexing:** Every conversation searchable by content, file, or time
- **Knowledge lifecycle:** Facts, decisions, gotchas, patterns — with progressive decay
- **Emotional memory:** Sentiment tracking across sessions
- **MEMORY.md auto-generation:** Weekly memory dumps for Claude's context
- **Fact search:** `query_facts` for structured metadata queries
- **Context expansion:** Archived conversations pulled back on demand
- **Knowledge gaps:** Learned gaps tracked and re-evaluated

### Prompt Injection & Briefing
[→ Full documentation](docs/features/briefing.md)

- **Briefing system:** Session-start context injection (what happened, what's open)
- **Associative context:** Relevant memories injected mid-conversation
- **Rules re-injection:** CLAUDE.md rules re-injected every 40k tokens
- **Plan checkpoints:** Active work plans survive context collapse
- **Timestamp hints:** Per-message temporal markers for long sessions
- **Skill evaluation:** Skills auto-activated based on task detection
- **System prompt rewrite:** Default prompt replaced with self-constitution template (SYSTEM.md)
- **Bidirectional memory:** Open tasks pushed back to future sessions

### Proxy Engine
[→ Full documentation](docs/features/proxy.md)

- **Infinite thread:** Lossless context collapsing (Sawtooth algorithm)
- **Provider auto-discovery:** 84 models across 3 providers auto-routed
- **Prompt cache optimization:** Cache TTL upgrades, breakpoint enforcement
- **LLM backend flexibility:** Claude, DeepSeek, OpenAI, Mistral — transparent routing
- **System prompt injection:** SYSTEM.md template across all pipelines
- **Loop detection:** Runtime loop detection with escalation warnings
- **MCP Tools Reference:** 74 memory tools via stdio

### Multi-Agent System
[→ Full documentation](docs/features/multi-agent.md)

- **Agent spawning:** Fire-and-forget sub-agents with heartbeat monitoring
- **Crash recovery:** Automatic quarantine + retry with clean state
- **Memory safety:** Session isolation prevents cross-contamination
- **Shared scratchpad:** Persistent key-value communication between agents
- **Orchestrator pattern:** Long-running coordinator via `/swarm` skill

### Claim Verification
[→ Full documentation](docs/features/verifier.md)

- **Report is input, not verdict:** the daemon re-derives every claim from the repository, the session store and the plan instead of believing the report
- **One registry of claim kinds:** commit, branch, push, merge, deploy, diff scope, tests green and exit, compute, artifact, lint, evidence ids, plan items, mutation, coverage delta, profile, unknown marker
- **Verdict classes:** confirmed, refuted, unverifiable, with defect, environment and limit naming whose gap it is
- **One operation for every caller:** `verify_claims` as daemon RPC and MCP tool, independent of yesloop
- **Quality claims:** mutation and coverage of the changed lines, language-agnostic through a profile

### Rule Guard
[→ Full documentation](docs/features/guard.md)

- **One judgement core:** `internal/guard` and `internal/guardmodel`, serving the Claude Code hook and the `guard_check` RPC
- **Model chain:** environment override, `rule_guard.model`, the account's model list with a 24h cache, `models.json`, one fallback constant
- **Fail-open, with one exception:** an unreachable endpoint passes with a reason, only a request the model endpoint refused is `UNAVAILABLE`
- **Enforcement set:** the literal rules 1, 2, 25 and 32 intersected with the installed `RULES.md` Decision Policy; a project file shapes the prompt and may add its own shell guard
- **Project-owned shell guard:** a project rule may forbid a command by pattern, answered without a model
- **Tool advisor:** every tool call is judged against the user's request; a better catalogue tool is named instead of leaving the agent to find it
- **No credential, no judgement:** a subscription installation stays inactive, and the destructive pre-check still runs

A project can stop a command its own stack must never run, not only a write. The rule
carries its own matcher, numbered in the reserved range like any other project rule:

```
1000. shell-block: ^npm publish
1001. shell-block: ^git push --force
```

The pattern is a Go regular expression matched against the command itself — the Bash
command field, the REPL code — not against the line the model reads. A hit is a `BLOCK`
naming the rule number and the pattern, and it is decided before any model is asked: the
project's own word, not the project's own judgement.

Only the project block is read. A standard rule cannot carry one, so a checkout cannot
move the enforcement set from outside, and a number below 1000 stays prose because those
numbers belong to the standard set. A pattern that does not compile is dropped and named
in the answer (`shell-block ignored: rule 1000: …`): a typo must not stop the session, but
a guard that quietly stops guarding must not be silent either.

### Developer Tools
[→ Full documentation](docs/features/developer-tools.md)

- **Code intelligence:** Graph-based code navigation — `search_code_index`, `get_file_symbols`, `get_code_snippet`
- **openCode plugin:** Code-nav hooks, rule_guard, automatic session identification
- **Hook system:** Claude Code hooks for PreToolUse, PostToolUseFailure, UserPromptSubmit, etc.
- **Documentation management:** Indexed docs searchable on demand via `docs_search()`

### Cognition & Persona
[→ Full documentation](docs/features/cognition.md)

- **Persona engine:** 50+ traits across 6 dimensions, evolving from how you work
- **Pinned learnings:** Persistent instructions visible every turn
- **Skill evaluation:** Automatic skill activation from task context
- **Cognitive signals:** Reflection, gap review, narrative generation
- **Learning clustering:** Related facts and decisions grouped by topic

### Operations & Deployment
[→ Full documentation](docs/features/operations.md)

- **Cost tracking:** Per-model, per-session cost with budget limits
- **LoCoMo benchmark:** 0.87 recall score across 1M+ parameter experiments
- **Sync-public:** Automated public repo sync with security scanning
- **Auto-update:** Self-updating daemon and proxy
- **Scheduled agents:** Cron-based recurring jobs (headless or agent-based)
- **Capabilities system:** Reusable sandboxed JS/Bash tools
- **Sandbox execution:** `ai-jail`-isolated code execution
- **Password sanitization:** Auto-redaction of secrets in logs and code

---

## Reference

| Document | Description |
|----------|-------------|
| [MCP Tools Reference](docs/mcp-tools-reference.md) | 74 tools — full list with descriptions |
| [CLI Commands](docs/cli-reference.md) | 64 CLI commands |
| [Daemon RPC](docs/daemon-rpc.md) | 130 RPC methods |
| [Database Schema](docs/database-schema.md) | 48 tables + 4 FTS5 virtual tables |
| [Config Reference](docs/config-reference.md) | Full config.yaml reference |
| [CAP Spec](docs/CAPS-md-spec.md) | Capability specification v1.1 |
| [Cap Features](docs/CapFeatures.md) | Capabilities system architecture |
| [Benchmark](docs/BENCHMARK.md) | LoCoMo benchmark results |
| [Internal Packages](docs/features/operations.md#internal-packages) | 30 internal Go packages |

---

## Differentiators

- **Not a wrapper — a layer.** YesMem sits between your LLM and its context, not around it. The proxy modifies the conversation stream in-flight.
- **Local-first, zero cloud.** Everything runs on your machine. SQLite + vector store. No accounts, no telemetry.
- **Self-cleaning knowledge.** Outdated facts auto-decay. Loop-contaminated sessions auto-quarantine.
- **Multi-model.** Claude, DeepSeek, OpenAI, Mistral — one pipeline, one memory system.
- **Self-hosted alternative to Anthropic Cloud Routines** — runs locally with full memory, MCP, and file access.

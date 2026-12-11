# Proxy Engine

## 1. Infinite Thread (Proxy)

The proxy sits between Claude Code and the Anthropic API, enabling unlimited conversation length.

### Connection Flow

```
Claude Code → ANTHROPIC_BASE_URL=http://localhost:9099 → yesmem proxy → api.anthropic.com
```

Thread identification uses the `X-Claude-Code-Session-Id` header sent by Claude Code. Each unique session ID gets isolated proxy state (stubs, collapse cutoff, sawtooth cache, keepalive timers).

Proxy state is additionally segregated per **client type** (`claude` vs `codex`): the stub-cycle pipeline, REPL-pattern fork-detection, and system-prompt rewrites run on separate code paths so a Codex session cannot leak Claude-specific injections (or vice versa). REPL-pattern detection is fork-driven — pattern matches are surfaced as cap-suggestion injections via the Sawtooth-tail rather than scanning every assistant message inline.

### Stub Cycle Pipeline

When estimated tokens exceed the threshold, the proxy runs:

```
StripReminders → stripSkillHints → CompressContext → CalcCollapseCutoff → CollapseOldMessages
→ StripOldNarratives → reexpandStubsFor → NormalizeCacheTTL → EnforceCacheBreakpointLimit
```

There is no `ReplaceSystemBlock` step for the narrative any more: the narrative is baked into the cached briefing turn pair (`composeBriefingText`), because rewriting a system block on every request burned the system-prefix cache. `UpgradeCacheTTL` is only reachable through `NormalizeCacheTTL`, which is the single TTL pass at the end of the pipeline.

The proxy also rewrites the system prompt early in the pipeline (see §12e):
```
StripCLAUDEMDDisclaimer → StripOutputEfficiency → StripToneBrevity
→ InjectAntDirectives → InjectCLAUDEMDAuthority → … → InjectPersonaTone
```

**InjectAntDirectives** writes the `[yesmem-directives]` system block (verification before completion, faithful reporting, collaborator mode). It has nothing to do with code-tool preference: that is a separate injector, `InjectCodeToolsFirst`, which writes `[yesmem-code-tools-first]` and asks Claude to use the project's code-navigation tools before raw grep/find. Both are plain text inside a system block, not tool hints and not user messages.

### Context Compression (CompressContext)

Before stubbing or collapse, a compression pass removes low-value content:
- Only targets messages outside the `keepRecent` window (default 10)
- **Thinking blocks** are dropped entirely at any age outside `keepRecent`, with no size threshold. They are never rewritten: the API validates each thinking block's signature against its text, so any rewrite makes the request invalid (`thinking.signature: Field required`)
- **Tool results** over 500 tokens → summarized stub with a `deep_search('<keywords>')` hint, which is the form `reexpandStubsFor` can resolve. Only when the tool_use is gone and no keywords exist does it fall back to `get_session('<thread>', mode=paginated, offset=N, limit=1)`
- Archived content stays reachable through those two hints, not a separate archive

### Differentiated Stubs (Not Dumb Summarization)

Unlike Anthropic's server-side compaction (lossy, irreversible), YesMem stubs preserve conversation structure:

| Block Type | Action | Example |
|---|---|---|
| `thinking` | Remove completely | — |
| `tool_result` | Always stub | `[tool result archived → deep_search('Read internal/proxy/stubify.go')]` |
| `tool_use` | Stub + annotation | `[→] Read main.go — found 15 switch cases` |
| User text < 800 chars | Keep unchanged | Full text preserved |
| User text (decision) | **Decay-protected** | `"nimm Ansatz B"` — decays 3-4× slower via high msgIntensity (0.95), but not exempt forever |
| Assistant text < 400 chars | Keep unchanged | Short responses preserved |

**Protected messages** are never stubbed: pivot moments (word-overlap ≥ 3), active debug pairs (error + fix), task lists.

### Post-hoc Annotation

The proxy reads the SSE response stream and captures Claude's interpretation of tool calls. First ~120 chars of Claude's response are stored as annotation and attached to future stubs. No LLM call needed — Claude's own words become the stub context.

### Progressive Decay (Fallback)

When Collapse does not trigger (cutoff ≤ 0), stubs age through 4 stages:

| Stage | Description | Tool Stub | Text |
|---|---|---|---|
| 0 (fresh) | Full stub + annotation | Full stub + annotation | 300-500 chars |
| 1 (middle) | Short form | Tool + path + 3 keywords | 120-200 chars |
| 2 (old) | Minimal | Tool + path only | 50-80 chars |
| 3 (compacted) | Archive block | Content in archive block | — |

Stage boundaries are **adaptive** based on token pressure (`totalTokens / threshold`). Decisions and pivot moments decay 3-4× slower (boost from `msgIntensity` 0.95, plus 30 requests for paths pinned by an active plan), but they do decay.

### Eager Tool-Result Stubbing (Default: Off)

`eager_stub_enabled` stubifies closed-turn tool results on every request, not only when the sawtooth threshold is reached. It is **off by default**: the field comment in `config.go` records why (`eager_stub_enabled` — upstream 400s and cache-miss cascades).

Combined with **selective cache breakpoint shifting**: for text-only assistant turns (no tool calls), the proxy shifts the cache breakpoint position forward to keep the most recently cached content warm. Tool-use turns keep the standard breakpoint position. This preserves cache hit rate when eager stubbing compresses content that would otherwise anchor the breakpoint.

History: this feature was reverted once due to cache-invalidation side effects, then re-enabled using the cache-safe selective-shift approach.

### Collapse (Budget-Based)

When token estimates exceed the threshold:
1. `CalcCollapseCutoff()` walks backwards from end, accumulating tokens until `tokenFloor` is reached
2. Everything before the cutoff is collapsed into a single archive block
3. **Orphan safety:** If cutoff lands on `tool_result`, shifts forward to avoid orphaned pairs
4. Archive block contains: message count, `get_compacted_stubs()` hint, tool usage summary, files touched, and structured sections:
   - **Sessions** — extracted session flavors (summaries) grouped by date with timestamps
   - **Recaps** — CC `/recap` events integrated chronologically into the session timeline, prefixed with `[recap]`. These are Claude Code's own session summaries generated when the user returns after idle, captured as pulse learnings from JSONL events.
   - **Wendepunkte** — pivot moments from extraction (why directions changed, with context)
   - **Commits** — git commits with short hash, message, and timestamp, grouped by date
   - **Gotchas** — active warnings from the collapsed period
   - **Offen** — unfinished work items
   - **Timeline** (fallback) — mechanical event timeline with deduplication when no extraction data exists yet
   - Up to 20 relevant learnings (categories: decision, pattern, gotcha, pivot_moment, unfinished, explicit_teaching)
5. Compacted blocks are **not** written to `compacted_blocks` by the collapse path. The collapsed region lives in the frozen prefix, persisted per thread as `frozen:<threadID>` in `proxy_state`; `get_compacted_stubs` serves it from there by parsing the `[Archiv: Messages X-Y …]` marker. The `compacted_blocks` table survives as a read-only legacy path: `get_compacted_stubs` and `expand_context` fall back to it for rows an older proxy wrote. Nothing writes it any more, and the `store_compacted_block` write RPC is gone.

### Reexpand (Context Recovery)

After collapse, the proxy can selectively re-expand stubs relevant to the current query:
- Triggered when user query ≥ 10 chars and stubs with `deep_search('...')` hints exist
- Selects top 3 stubs by keyword overlap
- Budget: max 25% of TokenThreshold, max 2000 runes per expansion
- Runs **after Collapse** — targeted "undo" for the most relevant context

### Narrative Block

A living, auto-updated summary (~2K tokens) rendered into the cached briefing turn pair (never a system block — see the pipeline note above).
- Tracks: goal, phases (new phase every 20 requests), decisions, pivot moments, archived topics
- Old narrative message pairs actively stripped (`StripOldNarratives`)
- `deep_search('...')` hints for archived topics

### Sawtooth Caching

Exploits Anthropic's prompt caching for cost reduction:
- After a stub cycle, the frozen prefix (already-stubbed messages) is cached with hash-based validation
- Subsequent requests reuse frozen prefix + append fresh tail → prompt cache hit
- **Cold-start persistence:** FrozenStubs and DecayTracker are persisted to `proxy_state` table via daemon RPC on each stub cycle. On proxy restart, state is restored per thread — enables prompt cache hits without re-stubbing. Saves ~$46/day on heavy deploy days.
- `SawtoothTrigger` fires on 3 conditions:
  - `TriggerTokens` — estimated tokens > threshold
  - `TriggerPause` — gap since last request > pauseThreshold (4min for ephemeral, 61min for 1h TTL) AND tokens > TokenMinimum
  - `TriggerEmergency` — raw estimate > threshold + 10K
- `UpgradeCacheTTL` normalizes all breakpoints to same TTL
- `EnforceCacheBreakpointLimit` trims surplus breakpoints to max 4

### TTL Detection

The proxy auto-detects whether the account uses 5-minute ephemeral or 1-hour prompt caching:
- **Detection method:** Analyzes `cache_read_input_tokens` ratio from API responses. A gap test (no requests for >5 min) followed by a high cache-read ratio indicates 1-hour TTL.
- **`cache_keepalive_mode`:** Config option (`auto`, `5m`, `1h`). Default is `"5m"` in the Go code (`config.go`) **and** in the setup template — not `auto`.
- **Impact on keepalive:** Dynamic interval adjusts based on detected TTL — 4.5min pings for ephemeral (effectiveInterval = 300*0.9 = 270s), 54min for 1h. `cache_keepalive_pings_5m` defaults to `5` in both the Go code and the setup template.

### Per-Thread Keepalive

Each proxy thread (session) maintains its own keepalive timer:
- **Isolation:** Each thread pings independently
- **Dynamic interval:** Based on detected TTL (5min ephemeral → 4min pings, 1h → 54min pings)
- **Sawtooth integration:** Keepalive pings reset the sawtooth pause timer, preventing unnecessary stub cycles after idle periods
- **Suppressed during detection:** No pings fire during the initial TTL detection phase to avoid corrupting the measurement

### Reminder Stripping

Aggressive cleanup of redundant `<system-reminder>` blocks from older messages:
- Skill-check, yesmem-context, task-reminder, local-cmd → stripped immediately
- File-change diffs: < 3 requests = full, 3–10 = summary, > 10 = minimal
- SessionStart blocks → always protected
- Only the **last user message** stays untouched; every older message is processed (age in turns measured from this thread's own tail)

### Subagent Detection

The proxy reliably distinguishes main Claude Code sessions from Agent-tool subagents:

- **Primary marker:** `thinking` field — main sessions have `{"type": "adaptive"}`, subagents never do (no extended thinking for inline agents)
- **Secondary markers:** `cc_entrypoint=sdk-ts` (SDK subagents), `haiku` model (extraction pipeline)
- Detected subagents get **passthrough** — skip Sawtooth, Collapse, associative context, and all heavy proxy processing
- Docs hints are still injected for subagents (see below)

Why `thinking` works: Subagent responses flow back as tool_results into the parent conversation. Extended thinking is incompatible with this — Claude Code explicitly disables it for subagents. This is a structural constraint, not a version-dependent heuristic.

Note: CC analytics fields (`agentType`, `parentSessionId`) exist in the codebase but go to Anthropic's telemetry backend (`/api/event_logging/batch`), not through the Messages API. The proxy cannot use them.

### Usage Deflation

Claude Code has a hardcoded 180k token budget and warns at ~160k. Since the proxy manages compression, this warning is misleading. `usage_deflation_factor: 0.7` scales down reported tokens.

### Lossless Archive

Nothing is lost, but the archive is not the `compacted_blocks` table: the collapsed region is kept in the frozen prefix (per-thread `frozen:<threadID>` in `proxy_state`), and `get_compacted_stubs()` plus `deep_search()` are the retrieval paths. `compacted_blocks` is a legacy table: `get_compacted_stubs` and `expand_context` still read it, and no RPC writes it any more.

### Auto-Start

`yesmem setup` adds `ANTHROPIC_BASE_URL=http://localhost:9099` to shell profiles. The proxy is started via systemd user service or manually via `yesmem proxy`. Zero manual steps after initial setup.

**Auto-Translate Bundled Skills:** During setup, if the system language (via `$LANG`) is not German and an API key is available, bundled skill files (e.g., `/schwarm`) are automatically translated via Haiku before installing to `~/.claude/commands/`. Technical terms, code blocks, and YAML frontmatter are preserved. Translation runs once during setup, not on every start.

### Configuration
```yaml
proxy:
  listen: ":9099"
  target: "https://api.anthropic.com"
  token_threshold: 250000
  token_minimum_threshold: 100000
  token_thresholds:                   # per-model overrides (substring match)
    opus: 180000
    sonnet: 180000
    haiku: 130000
    gpt-5: 180000
    codex: 180000
    deepseek: 600000
    glm-5.2: 500000
  keep_recent: 10
  sawtooth_enabled: true
  cache_ttl: "ephemeral"              # default: 5min TTL (cheaper than 1h; auto-detected overrides this)
  usage_deflation_factor: 0.7
  skill_eval_inject: "silent"          # inject skill evaluation logic into responses (string field; default "silent"; set "" to suppress)
  effort_floor: ""                     # minimum effort value for API requests (string field; proxy raises effort if request is below floor)
```

Runtime override per model via MCP: `set_config(key="token_threshold:opus", value="500000")`. The proxy reads per-model overrides from **`runtime.db`** under `config_override:token_threshold:<model>` and per-session overrides under `session_override:token_threshold:<threadID>`, so both take effect immediately without a restart.

### OpenAI Parity Pipeline (Codex & OpenCode Support)

The proxy handles both Anthropic Messages API requests (Claude Code) and OpenAI Responses API requests (Codex CLI, opencode) through a single binary. For non-Anthropic requests, a parallel pipeline translates between API formats and applies the same compression, injection, and caching logic.

**Request flow:**
```
Codex/Opencode → POST /v1/responses → yesmem proxy
  → translate to Anthropic Messages API format
    → run same compression pipeline (stubbing, collapse, sawtooth)
    → inject briefing, associative context, directives (profile-aware)
    → translate back to OpenAI Responses API format
  → forward to api.deepseek.com (or configured provider)
    → translate response back to Responses API format
  → Codex/Opencode
```

**Translation layer** (`internal/proxy/openai_reverse.go`):
- Incoming Responses API `input[]` blocks → Anthropic `messages[]` (user/assistant/tool roles)
- Outgoing Anthropic streaming SSE events → Responses API `output[]` blocks
- `cache_control` breakpoints are translated through both directions — preserving DeepSeek prompt cache across the round-trip
- ThreadID detection: uses the stable `session_id` from request metadata when present. Without it, the ID is `DeriveThreadID(req)`, a content hash of session ID + working directory + first user text — a cache key, not an identity. There is no SHA256-over-`user_id` fallback
- Thread prefix: always `opencode:` for this path; only a detected Codex client gets `codex:`

**Injection pipeline** (`internal/proxy/openai_parity.go`):

The parity pipeline runs the same injection sequence as the main proxy pipeline, but with profile-aware gating (§19):
- `InjectAntDirectives` → discipline blocks (verification, collaboration)
- `InjectOutputDiscipline` — uses `InjectDeepSeekOutputDiscipline` for DeepSeek models (relaxed brevity, retains structural guidance)
- `InjectCodingDiscipline` / `InjectBeweislast`
- `InjectFable` → high-stakes overlay (baseline-before-change, rollback naming, readback-check)
- `InjectScopeDiscipline`
- `InjectClarifyFirst` / `InjectCodeToolsFirst` / `InjectWikiFirst`
- `InjectTimestamps` → wall-clock timestamps and message sequence numbers (same as §12c)
- Claude-specific injectors (`InjectClaudeToolPrefs`, `InjectDelegationContract`) are never invoked on this path. They are not filtered out by a profile check while running — the parity pipeline simply does not call them
- `injectOpencodeCapabilitiesCatalog` → registers active caps as available tools (§25)

**Cache management for DeepSeek:**
- **Stable injection position:** All prompt injections are placed early and consistently — variable blocks at `system[0]`, deterministic blocks appended to the last user message. This prevents cache fragmentation from injection position drift.
- **`cache_control` passthrough:** Anthropic-format `cache_control` breakpoints are translated into the OpenAI format and back — DeepSeek's prompt cache receives the same prefix structure.
- **TTL normalization:** On session resume, all breakpoint TTLs are normalized to a consistent value to prevent cache-ordering constraint violations.
- **Subagent isolation:** opencode subagents get their own cache namespace (threadID suffix) to prevent cache collisions with the parent session.
- **Fork effort=high normalization:** Forked extraction calls force `effort="high"` because DeepSeek returns HTTP 400 on `effort="xhigh"`.

**Session identity:**
- `source_agent` is detected from working directory patterns and request metadata
- `YESMEM_SOURCE_AGENT=opencode` is injected by the plugin into shell environments (§10b)
- Session IDs are prefixed by source: `opencode:...` for opencode, `codex:...` for Codex, bare UUID for Claude

### Gemini Interactions Adapter

opencode's `google` provider speaks Google's **Interactions API** (`POST /v1beta/interactions`), not `generateContent`. Without an adapter those requests hit the raw passthrough: no system prompt replacement, no briefing, and the Gemini URI is forwarded to the Anthropic target.

**Request flow:**
```
opencode (google) → POST /v1beta/interactions → yesmem proxy
  → translate to the Anthropic internal shape (system blocks, content blocks, tool_use/tool_result)
    → replace system prompt with SYSTEM.md (opencode profile), run the parity pipeline
    → translate back to the Interactions wire
  → forward to generativelanguage.googleapis.com (or provider_targets["google"])
    → response stream passes through unchanged
  → opencode
```

**Translation layer** (`internal/proxy/gemini_translate.go`, `gemini_reverse.go`):
- `system_instruction` (string, and the `{"parts":[…]}` object form) ↔ `system[]` text blocks. Several injected blocks are joined into one string on the way out — the API accepts a single instruction per interaction. When the adapter produced no system text, a client value is left untouched instead of deleted
- `input` steps ↔ `messages[]`: `user_input`/`model_output` become turns, `function_call` becomes a `tool_use` block (id and name preserved), `function_result` becomes a `tool_result` (the function name rides along as `_gemini_name`, because the wire returns it by name and call_id). A call without an id gets a synthesized one and a result without a `call_id` inherits the id of the most recent call with the same name — an unpaired result would otherwise be dropped as an orphan, taking the tool output with it. `is_error` and non-text result content (images) survive
- `tools[type=function]` ↔ `tools[].input_schema`. Non-function tools (`google_search`, `code_execution`, …) have no internal equivalent and are re-emitted from the client's body
- `generation_config` is carried through: the client's fields (`thinking_level`, …) stay, the pipeline's `max_tokens`/`temperature`/`top_p` override theirs
- Anything the adapter does not model — thought steps with their signatures, server-side tool steps, unknown content parts — travels as `_gemini_step` / `_gemini_content` blocks and is re-emitted verbatim, so nothing is dropped silently
- A body the adapter cannot parse (agent calls, continuations) is forwarded unchanged with a log line instead of failing

**Target resolution:** `provider_targets["google"]` (or a model prefix such as `gemini`), else `https://generativelanguage.googleapis.com`. Auto-discovered targets are deliberately not consulted — they come from the opencode config, which points google at the proxy itself. A configured target that names the proxy's own listener is refused the same way (one `[routing]` warning); otherwise every request would re-enter the pipeline until the sockets run out.

**Limits:** `:generateContent` / `:streamGenerateContent` stay on the passthrough (one `[routing]` warning per path). Only the Interactions wire is modeled.

**Verification:** unit tests cover both translators, the round-trip invariant and the usage mapping; `scripts/gemini-capture.py` is a wire-accurate mock for the end-to-end run (`make build`, provider `google` baseURL → proxy, `provider_targets["google"]` → mock). The real-API run (opencode → proxy → Gemini → tool result → proxy → Gemini) completes with the injected 72 KB system prompt and reports Gemini's implicit cache hits on it (`cache: 20563 hit … 90.1%`).

---


## 2. LLM Backend Flexibility

### Provider modes
| Mode | How it works | Requires |
|------|-------------|----------|
| `auto` | API key available → HTTP API, otherwise → CLI | Nothing (fallback) |
| `api` | Direct Anthropic HTTP API | Anthropic API key |
| `cli` | Calls `claude` binary directly | Pro/Max/Team subscription |
| `openai` | OpenAI Responses API | OpenAI API key |
| `openai_compatible` | Any OpenAI-compatible endpoint | API key + base URL |

API key lookup is provider-aware via `cfg.ResolvedAPIKey()`. **Config beats env**, and the proxy itself does not read `~/.claude.json` (only the setup wizard and the hook-side key resolver in `internal/hooks/guard.go` do):
- **Anthropic:** `config.yaml api.api_key` → `ANTHROPIC_API_KEY` env
- **OpenAI:** `config.yaml api.openai_api_key` → `OPENAI_API_KEY` env
- **OpenAI-compatible:** Same as OpenAI + `OPENAI_BASE_URL` env → `config.yaml api.openai_base_url`

The config-first order is deliberate: an explicit key in `config.yaml` (for example a DeepSeek key paired with `api.deepseek.com`) must not be silently overridden by an `OPENAI_API_KEY` from the shell profile.

Model tier names (`haiku`, `sonnet`, `opus`) are mapped automatically per provider:
| Tier | Anthropic | OpenAI |
|------|-----------|--------|
| haiku | claude-haiku-4-5-20251001 | gpt-5-mini |
| sonnet | claude-sonnet-4-6 | gpt-5.2 |
| opus | claude-opus-4-6 | gpt-5.4 |

Note: OAuth token is "exclusively for Claude Code and Claude.ai" — direct API call from daemon with OAuth violates TOS. Solution: API key or `llm.provider: cli`.

### Setup Features

- **Non-interactive install**: `yesmem setup` (without `-i`) runs a streamlined default path that auto-detects authentication type (CLI vs API key)
- **API key detection**: The setup wizard checks `.claude.json` for `primaryApiKey` as a fallback when `$ANTHROPIC_API_KEY` is not set
- **CBM binary auto-download**: During setup, the CBM CLI binary (code scanner) is automatically downloaded from GitHub releases if not present
- **Config migration**: `yesmem migrate` applies config template updates and adds new proxy fields (like `effort_floor`, `skill_eval_inject`) to existing configs. Also deploys bundled skills and caps automatically.

### Setup Auth Conflict Resolution

When the user chooses `provider: api`, the setup wizard handles Claude Code's triple auth system:
- **Problem:** Claude Code recognizes three auth methods — `oauthAccount` (subscription login), `primaryApiKey` (Console key in `~/.claude.json`), and `ANTHROPIC_API_KEY` (env). Multiple active methods cause an "Auth conflict" warning.
- **Solution:** `clearClaudeJSONAuth()` removes both `primaryApiKey` and `oauthAccount` from `~/.claude.json`. Only `ANTHROPIC_API_KEY` in `settings.json` env remains as the sole auth method.
- **Key detection:** Setup checks 3 sources for existing keys: `$ANTHROPIC_API_KEY` env → `settings.json` env block → `~/.claude.json` primaryApiKey. If found, offers "Keep this key" instead of requiring re-entry.
- **Pre-install state:** `install-state.json` saves `oauthAccount`, `primaryApiKey`, `envAPIKey`, and `autoCompactEnabled` before any changes.
- **Uninstall restore:** `restorePrimaryApiKeyFromState()` restores both `oauthAccount` and `primaryApiKey` to `~/.claude.json`, returning the user to their pre-YesMem auth state.
- **Cache-TTL hint:** Wizard explains why a platform.claude.com key is needed (1-hour prompt caching vs 5-minute ephemeral).

### Multi-Agent Prompt Isolation (PromptProfile)

YesMem supports multiple LLM agent frontends — Claude Code, opencode, and Codex CLI — each with different system prompt requirements, tool preferences, and behavioral constraints. The `PromptProfile` system ensures each agent type receives only the prompt directives that apply to it, without cross-contamination.

**PromptProfile Type** (`internal/models/prompt_profile.go`):

Four profiles are defined (`generic` is the neutral baseline every other profile inherits from):
| Profile | Agent Frontend | Detection |
|---------|---------------|-----------|
| `claude` | Claude Code | Default; `source_agent=claude` |
| `opencode` | opencode | `opencode:` thread prefix (client marker) |
| `codex` | OpenAI Codex CLI | `codex` marker in the User-Agent; receives the OpenAI parity pipeline |

**PromptFlags** (`internal/config/config.go`):

Each prompt directive is modeled as a boolean flag in a shared `PromptFlags` struct:

```yaml
# config.yaml
shared_prompt:           # Agent-neutral defaults (applied to all profiles)
  prompt_output_discipline: true
  prompt_coding_discipline: true
  prompt_beweislast: true
  prompt_scope_discipline: true

claude_prompt:           # Claude-specific overrides
  prompt_tool_prefs: true      # REPL tool guidance
  prompt_code_tools_first: true
  prompt_wiki_first: true

codex_prompt:            # Codex-specific
  prompt_code_tools_first: true
  prompt_wiki_first: true

model_features:          # Per-model injection gating
  claude-opus-4-6: { prompt_ungate: true, ... }
  claude-haiku-4-5: { prompt_ungate: false, prompt_coding_discipline: false, ... }
```

**EffectivePromptFlags(profile) — Four-Layer Merge:**

The proxy resolves the effective prompt flags for each request by merging four layers (last wins):

1. **Hard defaults** — agent-neutral flags enabled by default in `Default()`
2. **`shared_prompt`** — base layer for all profiles
3. **Profile-specific** — `claude_prompt`, `codex_prompt`, or `opencode_prompt` in config.yaml
4. **Flat config fields** — `proxy.prompt_code_tools_first` etc., mapped via `claudeLegacyFlags()` for backward compatibility

**Profile-aware injector gating** (`internal/proxy/`):

The proxy calls `getPromptFlags(profile)` to resolve flags per request. In the main Anthropic pipeline (`handleMessages`), flags are resolved for `ProfileClaude`. In the OpenAI parity pipeline (`runOpenAIParityPipeline`), flags are resolved for `ProfilesCodex` or `ProfileOpencode`. This ensures:
- Claude-specific directives (REPL tool preferences, Opus/Sonnet/Haiku guidance) never leak into opencode/Codex prompts
- Codex/openCode sessions receive only agent-neutral injectors
- Each agent type can independently toggle prompt rewrites, discipline blocks, and tool guidance

**Feature defaults** (`feature_defaults`):

New models automatically inherit the full feature set (`all-true`). Only models that need reduced prompting (e.g. Haiku for forked extraction) are explicitly downgraded in `model_features`. This prevents the config from growing with every new model release.

### Extraction across providers

The extraction pipeline (`internal/extraction/llm.go`) works with all configured providers — not just Anthropic. `NewLLMClient()` dispatches to the appropriate backend (HTTPClient, OpenAIClient, CLIClient) based on the `llm.provider` setting. Model tier names resolve automatically per provider (e.g., "sonnet" → `gpt-5.2` on OpenAI). All pipeline stages (summarize, extract, quality, narrative) use the same `LLMClient` interface.

### Model configuration (per pipeline stage)
```yaml
extraction:
  summarize_model: haiku     # Pass 1: compression
  model: sonnet              # Pass 2: extraction
  narrative_model: opus      # Narratives, persona, profiles
  quality_model: sonnet      # Dedup, rating, contradictions
```

### Configurable Model Pricing

Per-million-token pricing for budget tracking — configurable via `config.yaml`, no rebuild needed when prices change:

```yaml
pricing:
  haiku:      { input: 1.0, output: 5.0 }
  sonnet:     { input: 3.0, output: 15.0 }
  opus:       { input: 5.0, output: 25.0 }
  gpt-5-mini: { input: 0.25, output: 2.0 }
  gpt-5.2:    { input: 1.75, output: 14.0 }
  gpt-5.4:    { input: 2.5, output: 15.0 }
```

- Keys matched by substring (`sonnet` matches `claude-sonnet-4-6`)
- Exact match takes priority over substring
- Hardcoded defaults as fallback when section is missing
- Used by `BudgetTracker` for daily cost limits and by `OnUsage` callback for live cost tracking

### Codex Session Parser

YesMem indexes Codex CLI sessions alongside Claude Code sessions:

- Parses JSONL conversation logs from `~/.codex/sessions/`
- Extracts messages, tool calls, and tool results into unified message format
- `source_agent` field tracks origin (`claude` vs `codex`) per session and per message
- Full extraction pipeline (summarize → extract → embed) works on Codex sessions

### Prompt Caching in Extraction
API requests use Anthropic's prompt caching (`cache_control: ephemeral` on system blocks). Same system prompt across calls is cached at 90% discount on input tokens.

---



---

## 3. Provider Auto-Discovery

The proxy reads three config sources from the opencode installation at startup and auto-configures routing:

- **models.json** (`~/.cache/opencode/models.json`) — Provider definitions with npm package names, API endpoints, and model lists
- **opencode.json** (`~/.config/opencode/opencode.json`) — User's configured providers with API keys and options
- **auth.json** (`~/.local/share/opencode/auth.json`) — API keys stored by opencode (separate from opencode.json)

**What it does:**
1. Discovers active OpenAI-compatible providers (npm check: `@ai-sdk/openai-compatible`, `@ai-sdk/openai`, `@ai-sdk/mistral`)
2. Resolves credentials via three-tier lookup: opencode.json per-provider `env` vars → models.json env hints → auth.json
3. Checks that credentials are **present** (`hasProviderCredentials`: opencode.json env vars, auth.json entries, models.json env hints). It does not probe the provider endpoint — a key that is present but invalid is still routed
4. Builds `autoProviderTargets` map for `resolveOpenAITarget()` request routing
5. Patches `opencode.json` with `baseURL: http://localhost:9099/v1` for discovered providers (idempotent — skips if already set)
6. First-party defaults for providers without API endpoints in models.json (openai, anthropic, google, groq, mistral)

**Result:** 84 models across 3 providers (deepseek, openai, mistral) auto-discovered and routed on first proxy start (runtime metric from models.json — not a code-enforced invariant). Toggle with `auto_configure_providers: false`.

### Prompt Cache Architecture

YesMem exploits Anthropic's byte-prefix prompt cache (5-minute TTL) through several mechanisms:

- **Cache breakpoints:** `cache_control: {type: ephemeral}` set on message boundaries (max 4 per Anthropic budget). Breakpoint positions are carefully chosen — cache stability vs granularity.
- **TTL upgrades:** `UpgradeCacheTTL()` overwrites ALL cache_control blocks to the configured TTL (e.g. `"1h"`). This is a brute-force normalization, not a selective extension. The 1h lifetime only works with console API keys — OAuth/login keys are silently capped at 5 minutes by Anthropic. Requires `cache_ttl: "1h"` in config.
- **Boundary hash sentinel:** The proxy normalizes `cch=` hashes (from Claude Code's billing header) to a fixed value to PREVENT thread ID instability and cache invalidation (normalize_billing.go:21-48, sanitize_sentinel.go:9-18).
- **Keepalive background pings:** Periodic cache-warming requests prevent cache expiration during idle periods.

**Stub/Sawtooth interop:** Compaction stubs (frozen context regions) get their own breakpoints. The boundary between stub and new messages is a natural cache frontier — the stub is cache-stable, new messages are cache-dynamic.

### Fork-Cache Optimization

Background learning extraction (Forked Agents) re-uses the main conversation's byte prefix:

- **Byte-identical prefix construction:** Fork request bodies are built via `bytes.Replace` instead of `json.Marshal`, preventing JSON key reordering that destroys prefix identity
- **30s delay:** DeepSeek needs time to persist disk-based KV cache — fork fires 30s after the main response
- **Cache-proven gate:** Fork only fires after 2 confirmed cache hits after deploy (prevents cold-cache storms)
- **Result:** Fork cache hit rate 91-98% (up from 0-39%) (measured metric, not code-guaranteed)

## 4. Runtime Safety

### Loop Detection

Runtime loop detection runs inside the proxy, no LLM call needed:

- **Identical cycle detection:** Message hashes tracked over 2-4 turn windows; 2+ repetitions triggers warning
- **Edit-test-error pattern:** Same file edited, tested, errored 3+ times → stuck development loop
- **Repeated error:** Same error 3+ times without progress
- **Escalation:** 3 warning levels with cooldown (3 requests after each warning):
  - Level 1: "Step back, same approach failed N times"
  - Level 2: "WARNING: Loop continues — ask user for guidance"
  - Level 3+: "ALERT: persistent loop — stop and ask user"
- **Injection:** `[loop-warning]` label inside the timestamp meta prefix of the next user message, followed by `[YesMem Loop Detection] <description>`

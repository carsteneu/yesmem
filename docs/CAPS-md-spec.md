# CAP.md Format Specification

Version: 1.0-draft

> This is the canonical specification for the CAP.md format.

## Overview

A CAP.md file is a Markdown document with YAML frontmatter that defines a single reusable tool (capability). It is designed to be read by both humans and AI assistants, enabling any LLM-based coding tool to parse the definition and execute or translate it.

## File Structure

```
---
<frontmatter: YAML metadata>
---

## Purpose
<what the tool does, when to use it>

## Script
<code block with the executable logic>

## Database
<optional: SQL schema for persistent storage>
```

Sections are identified by their `## <Name>` heading, case-sensitive. A file may carry them in any order: the daemon keeps the order it read and writes it back on export. Markdown outside these sections — the text before the first heading and any section the parser does not model — is preserved for human readers and travels with the cap: it is stored with the row and written back unchanged.

Four sections are *modelled*: `## Purpose`, `## Scripts`, `## Database` and `## Actions`. Their content lives in fields of the cap row, and the export rebuilds them from those fields — `## Database` from the live schema, not from the text the file carried. A modelled section the file listed is written back even when its field is empty, so an empty `## Database` keeps saying "this cap is stateless".

## 1. Frontmatter

YAML block between `---` delimiters. Contains tool metadata.

### Required Fields

| Field | Type | Description |
|-------|------|-------------|
| `name` | string | Unique identifier. `^[a-z][a-z0-9_]{0,63}$`. Must match the directory name. |
| `description` | string | One-line description. Shown in tool listings and catalogs. |

### Optional Fields

**Everything else is implicit or optional.** Only declare what differs from the default.

| Field | Type | Default | Description |
|-------|------|---------|-------------|
| `version` | integer | `1` | Auto-incremented on save. Tracks revisions. |
| `tags` | string[] | `[]` | Categorization tags for filtering and discovery. |
| `runtime` | `"repl"` \| `"bash"` | Detected from script language | Execution environment. |
| `scope` | `"user"` \| `"project"` | `"user"` | Visibility scope. User-scoped caps are available everywhere; project-scoped only in that project. |
| `tested` | boolean | `false` | Whether the handler has been verified working. |
| `auto_active` | boolean | `false` | When true, tool is activated automatically at session start. |
| `expose` | `"tool"` | unset | Publishes the cap's `kind: tool` scripts as MCP tools in the `yesmem_caps` server. Unset means the cap is not published: it stays reachable through `execute_cap`, the scheduler, and calls from other caps. `kind: handler` scripts never become tools, whatever this field says. |
| `requires` | string[] | Auto-detected | Adapter primitives used by the script (e.g., `["store", "web"]`). |

### Naming

`name` must say what the cap does, not only what it does in general: `save_cap` refuses a **new** cap whose name is a bare verb or a generic noun (`deploy`, `test`, `run`, `check`, `build`, `sync`, `update`, `ping`, `probe`, `tool`, `helper`, `script`, `main`, `exec`, `execute`, `start`, `stop`, `status`, `install`, `setup`, `fetch`, `search`, `list`, `get`, `save`, `load`, `cleanup`) and suggests `<project-basename>_<name>`. Existing caps keep their names, and a CAP.md the installer imports is exempt — the rule is about what a caller invents.

`scope` decides where a saved cap lives. A save without `scope` and without an explicit `project` edits the cap that already exists, in the binding it has: the caller's own project row if there is one, otherwise the project-independent row. A **new** name binds to the project the caller stands in (its session row, then the injected cwd) and is refused when neither names a project. `scope: user` is the explicit way to a cap that is the same in every project; an explicit `project` on an existing project-independent cap writes a deliberate project copy (which shadows the shared cap in that project and is logged). An ambiguous name — a project-independent cap and another project's row of the same name — answers with the project-independent row and leaves the foreign one untouched. A CAP.md says its own scope, and a scope-less file defaults to `user`.

### Runtime Detection

If `runtime` is not specified, it is inferred from the first code block in the Script section:

- ` ```javascript` or ` ```js` → `repl`
- ` ```bash` or ` ```sh` → `bash`

### Requires Detection

If `requires` is not specified, parsers scan the Script section for calls to adapter primitives:

- `store(` → adds `"store"`
- `web(` → adds `"web"`
- `file(` → adds `"file"`

### Schema Derivation

The `schema` is derived from the JavaScript function signature. `async ({ subreddit, topic, limit = 25 }) => { ... }` yields three properties — `subreddit` and `topic` required, `limit` optional with default 25. For stricter validation, the schema can be set explicitly in frontmatter.

## 2. Purpose Section

Starts with `## Purpose`. Free-form Markdown describing:

- What the tool does
- When to use it
- Expected inputs and outputs
- Edge cases or limitations

This section is the primary documentation for both human readers and AI assistants deciding whether to use the tool.

## 3. Script Section

Starts with `## Script`. Contains exactly one fenced code block with the executable logic.

### REPL Runtime (`runtime: repl`)

> **Prerequisite:** The REPL VM must be enabled in your AI coding assistant. In Claude Code, set `CLAUDE_CODE_REPL=true` in the `env` block of your `settings.json`. See the [Claude Code REPL documentation](https://docs.anthropic.com/en/docs/claude-code) for details.
>
> **Tool availability:** Enabling REPL mode changes the tool landscape. Classic tools (`Read`, `Bash`, `Grep`, `Glob`) become REPL-internal shorthands (`cat()`, `sh()`, `rg()`, `gl()`). `Edit` and `Write` remain available as top-level tools. Cap scripts run inside the REPL VM and have access to all shorthands plus adapter primitives.

The script is a JavaScript async function expression. It receives a single destructured parameter object:

```javascript
async ({ param1, param2, optionalParam }) => {
    // ... logic ...
    return { result: "value" };
}
```

**Conventions:**
- Always async — adapter functions are async
- Single parameter object, destructured in signature
- Returns a plain object (JSON-serializable)
- Error case: return `{ error: "message", ...details }` instead of throwing
- Use generic adapter functions for storage (see Adapter Functions below)

### Bash Runtime (`runtime: bash`)

The script is a shell command or script:

```bash
git log --all --since=midnight --pretty=format:'%h %an %s'
```

**Conventions:**
- Receives parameters as environment variables: `$PARAM1`, `$PARAM2`
- Output to stdout is the return value
- Non-zero exit code signals error

### Headless / Automation

Caps work in non-interactive (headless) mode. In Claude Code, `claude -p "prompt"` loads the full MCP configuration including REPL, adapter primitives, and all registered caps. This enables:

- **Scheduled tasks / cron jobs** — run caps on a timer without an interactive session
- **Pipeline integration** — pipe prompts through `claude -p` in shell scripts
- **Daemon-driven execution** — a background service can invoke caps via `claude -p --project-dir <dir>`

Headless sessions have the same cap access as interactive sessions. The only difference is the absence of user interaction — the cap runs to completion and exits.

### Adapter Functions

Scripts use **generic function names** instead of provider-specific MCP tools:

| Generic function | Provider maps to (example) | Purpose |
|---|---|---|
| `store(...)` | `mcp__yesmem__cap_store` | Per-cap CRUD tables + blob storage |
| `web(...)` | `WebFetch` / `WebSearch` | HTTP fetch + web search |
| `file(...)` | `Read` / `Write` / `Glob` | Filesystem I/O |

This keeps caps portable — each provider registers its own adapter mapping at activation time. The bidirectional mapping (`ProviderToGeneric` on save, `GenericToProvider` on activate) ensures the canonical CAP.md always uses generic names.

## 4. Database Section

Starts with `## Database`. Optional. Contains SQL `CREATE TABLE` statements defining the cap's persistent storage schema. Only `CREATE TABLE/INDEX/VIEW/TRIGGER` — no DML (`DROP`, `ALTER`, `INSERT`, `UPDATE`, `DELETE`). Data is written by the script at runtime.

### Table Naming

Tables follow the convention: `cap_<capability_name>__<table_name>`

```sql
CREATE TABLE cap_reddit_fetch__posts (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  permalink TEXT,
  title TEXT,
  score INTEGER,
  created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
  updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
);
```

The double underscore `__` separates the capability namespace from the table name.

### Standard Columns

Every table gets these columns automatically (do not omit them):

| Column | Type | Description |
|--------|------|-------------|
| `id` | INTEGER PRIMARY KEY AUTOINCREMENT | Row identifier |
| `created_at` | DATETIME DEFAULT CURRENT_TIMESTAMP | Row creation time |
| `updated_at` | DATETIME DEFAULT CURRENT_TIMESTAMP | Last modification time |

### Blob Storage

For large payloads (>30KB), a special `blobs` table with chunked storage:

```sql
CREATE TABLE cap_<name>__blobs (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  key TEXT,
  chunk_idx INTEGER,
  data TEXT,
  created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
  updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
);
```

### Empty Database Section

If a cap uses no persistent storage, include the heading with empty content. This signals explicitly that the cap is stateless.

## File System Layout

```
~/.claude/caps/
└── <cap_name>/
    ├── CAP.md
    └── CAP.md.bak-v<N>      # written only before a rewrite that would lose text
```

Each capability lives in its own directory. The directory name must match the `name` field in frontmatter.

### The round trip, and the backup

`CAP.md` is the document; the cap row is its edited form. Import reads the whole file — the modelled fields, the `## Purpose` text, the text before the first heading, and every other section (name plus text, in file order) — and the export writes all of it back. A change that touches only the prose is therefore an import, not a no-op.

Before the export replaces a file it could not reproduce, it copies the old bytes to `CAP.md.bak-<label>` in the same directory: `v<N>` for the revision the file carried, `unparsed` when the file does not parse. The copy is owner-only (0600), the label gets a `-2`, `-3`… suffix when that name is taken, and the newest three copies are kept. If the copy cannot be written, the rewrite does not happen — the file and the row stay as they are and the next start retries.

Two limits follow from the file being read back: the stored documentation is bounded at 1 MiB, and a line starting with `## ` is refused in the purpose, the preamble or an unmodelled section's text — it would read as a section boundary of its own.

`save_cap` accepts `purpose` as a given/absent pair: omitted keeps the stored text, an explicit empty value clears it. The section list and the preamble are set by the file, not by the tool.

## Parsing Rules

1. Frontmatter is extracted between the first pair of `---` lines
2. Sections are identified by `## <Name>` headings (case-sensitive)
3. Code blocks are extracted from within their section by matching ` ``` ` fences
4. The first code block in the Script section is the handler
5. The first code block in the Database section (if any) contains the schema
6. Unknown sections are preserved but not interpreted
7. Markdown formatting within sections is preserved verbatim

## Examples

### Minimal (Bash, no persistence)

````markdown
---
name: git_today
description: Today's commits across all branches.
---

## Purpose
Quick overview: what was committed today.

## Script

```bash
git log --all --since=midnight --pretty=format:'%h %an %s'
```
````

Frontmatter: two lines. Runtime is derived from the bash block. Scope defaults to `user`. Version defaults to `1`. Schema is omitted (no parameters). Database is omitted (stateless).

### With Persistence (REPL, adapter functions)

````markdown
---
name: reddit_topic_search
description: Search Reddit by topic, persist hits.
---

## Purpose
Searches a subreddit, persists hits for later aggregation.

## Script

```javascript
async ({ subreddit, topic }) => {
  const url = `https://reddit.com/r/${subreddit}/search.json?q=${encodeURIComponent(topic)}`;
  const posts = JSON.parse(sh(`curl -s '${url}'`)).data.children.map(c => c.data);
  for (const p of posts) {
    await store({
      capability: 'reddit_topic_search', action: 'upsert', table: 'hits',
      data: { post_id: p.id, subreddit, topic, score: p.score, title: p.title, seen_at: Date.now() }
    });
  }
  return { found: posts.length };
}
```

## Database

```sql
CREATE TABLE IF NOT EXISTS cap_reddit_topic_search__hits (
  id        INTEGER PRIMARY KEY AUTOINCREMENT,
  post_id   TEXT UNIQUE NOT NULL,
  subreddit TEXT NOT NULL,
  topic     TEXT NOT NULL,
  score     INTEGER,
  title     TEXT,
  seen_at   INTEGER NOT NULL,
  created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
  updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
);
```
````

Schema is derived from `{ subreddit, topic }` — both required strings. The script uses `store()` (generic), which the parser auto-detects as `requires: ["store"]`.

## What Doesn't Belong in the Format

- **Tests** — belong in the script itself or in a separate test harness
- **Dependencies** — caps use the runtime's built-in utilities; if more is needed, use a classic plugin/skill
- **Permissions** — derived from `runtime` and script content at parse time
- **Author** — source attribution is handled by runtime metadata, not the cap file

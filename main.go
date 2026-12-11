package main

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/carsteneu/yesmem/internal/briefing"
	"github.com/carsteneu/yesmem/internal/buildinfo"
	"github.com/carsteneu/yesmem/internal/config"
	"github.com/carsteneu/yesmem/internal/daemon"
	"github.com/carsteneu/yesmem/internal/extraction"
	"github.com/carsteneu/yesmem/internal/hooks"
	yesmcp "github.com/carsteneu/yesmem/internal/mcp"
	"github.com/carsteneu/yesmem/internal/setup"
	"github.com/carsteneu/yesmem/internal/storage"
	"github.com/carsteneu/yesmem/internal/terminals"
	"github.com/carsteneu/yesmem/internal/textutil"
)

// version is set at build time via: go build -ldflags "-X main.version=..."
var version = "dev"

func init() {
	buildinfo.Version = version

	// Auto-detect system language from $LANG (e.g. "de_DE.UTF-8" → "de")
	// Always includes "en" as fallback. Used for stopword filtering.
	if lang := os.Getenv("LANG"); len(lang) >= 2 {
		sysLang := strings.ToLower(lang[:2])
		if sysLang == "en" {
			briefing.SetLanguages([]string{"en"})
		} else {
			briefing.SetLanguages([]string{sysLang, "en"})
		}
	}
}

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}

	switch os.Args[1] {
	case "version":
		fmt.Printf("yesmem %s\n", version)
	case "mcp":
		runMCP()
	case "caps-mcp":
		runCapsMCP()
	case "micro-reminder":
		runMicroReminder()
	case "idle-tick":
		hooks.RunIdleTick(yesmemDataDir())
	case "daemon":
		runDaemon()
	case "briefing":
		runBriefing()
	case "briefing-hook":
		runBriefingHook()
	case "codemap-hook":
		runCodemapHook()
	case "install", "setup":
		interactive := hasFlag(os.Args[2:], "-i", "--interactive")
		if err := setup.Run(interactive); err != nil {
			log.Fatalf("install: %s", textutil.ErrorLine(err))
		}
	case "status":
		if err := setup.Status(yesmemDataDir()); err != nil {
			log.Fatalf("status: %s", textutil.ErrorLine(err))
		}
	case "regenerate-narratives":
		runRegenerateNarratives()
	case "bootstrap-persona":
		runBootstrapPersona()
	case "synthesize-persona":
		runSynthesizePersona()
	case "gap-review":
		runGapReview()
	case "hook-check":
		hooks.RunCheck(yesmemDataDir())
	case "hook-guard":
		hooks.RunGuard(yesmemDataDir())
	case "hook-learn":
		hooks.RunLearn(yesmemDataDir())
	case "hook-assist":
		hooks.RunAssist(yesmemDataDir())
	case "hook-failure":
		hooks.RunFailure(yesmemDataDir())
	case "hook-resolve":
		hooks.RunResolveCheck(yesmemDataDir())
	case "hook-think":
		hooks.RunThink(yesmemDataDir())
	case "save-terminals":
		runSaveTerminals()
	case "restart-terminals":
		runRestartTerminals()
	case "spawn-terminal":
		runSpawnTerminal()
	case "session-end":
		hooks.RunSessionEnd(yesmemDataDir())
	case "reextract":
		runReextract()
	case "quickstart":
		runQuickstart()
	case "resolve-stale":
		runResolveStale()
	case "restore-short-session-learnings":
		runRestoreShortSessionLearnings()
	case "restore-rulebased-learnings":
		runRestoreRuleBasedLearnings()
	case "pending-confirmation":
		runPendingConfirmation()
	case "embed-learnings":
		runEmbedLearnings()
	case "resolve-check":
		runResolveCheck()
	case "backfill-flavor":
		runBackfillFlavor()
	case "wiki-render":
		if err := runWikiRender(os.Args[2:]); err != nil {
			log.Fatalf("wiki-render: %s", textutil.ErrorLine(err))
		}
	case "proxy":
		runProxy()
	case "stop":
		runStop()
	case "restart":
		runRestart()
	case "reap-stale-mcp":
		runReapStaleMCP()
	case "claudemd":
		runClaudeMd()
	case "uninstall":
		if err := setup.Uninstall(); err != nil {
			log.Fatalf("uninstall: %s", textutil.ErrorLine(err))
		}
	case "add-docs":
		runAddDocs(os.Args[2:])
	case "sync-docs":
		runSyncDocs(os.Args[2:])
	case "list-docs":
		runListDocs(os.Args[2:])
	case "remove-docs":
		runRemoveDocs(os.Args[2:])
	case "export":
		runExport()
	case "import":
		runImport()
	case "cost":
		runCost()
	case "stats":
		runStats()
	case "benchmark":
		runBenchmark()
	case "trait-cleanup":
		runTraitCleanup()
	case "statusline":
		runStatusline()
	case "backup":
		runBackup()
	case "archive-sessions":
		runArchiveSessions()
	case "repair-attribution":
		runRepairAttribution()
	case "repair-messages-fts":
		runRepairMessagesFTS()
	case "volatile-sweep":
		runVolatileSweep()
	case "migrate-project":
		runMigrateProject()
	case "migrate-messages":
		runMigrateMessages()
	case "consolidate":
		runConsolidate()
	case "locomo-bench":
		runLocomoBench()
	case "check-update":
		runCheckUpdate()
	case "update":
		runUpdate()
	case "migrate":
		runMigrateCmd()
	case "config":
		runConfig(os.Args[2:])
	case "scratchpad":
		runScratchpad()
	case "verify-claims":
		runVerifyClaims(os.Args[2:])
	case "cap-store":
		runCapStoreCLI(os.Args[2:])
	case "store":
		runStore(os.Args[2:])
	case "query":
		runQuery(os.Args[2:])
	case "json":
		runJSON(os.Args[2:])
	case "cap-blob-put":
		runCapBlobPut()
	case "cap-blob-get":
		runCapBlobGet()
	case "worker":
		runWorker(os.Args[2:])
	case "llm-complete":
		runLLMComplete(os.Args[2:])
	case "spawn-agents":
		runSpawnAgents(os.Args[2:])
	case "agent-tty":
		runAgentTTY()
	case "relay":
		runRelay()
	case "cbm-gc":
		runCBMGc(os.Args[2:])
	case "clusters-gc":
		runClusterGC(os.Args[2:])
	default:
		fmt.Fprintf(os.Stderr, "Unknown command: %s\n", os.Args[1])
		printUsage()
		os.Exit(1)
	}
}

func runMCP() {
	// Capture the client pid as early as possible. If the client dies during
	// startup, a subreaper adopts this process and os.Getppid() then returns that
	// subreaper — a pid that never changes again, which would leave the parent
	// watch dormant and the helper alive forever. This read cannot cover a client
	// that died before main started; such a helper is treated as deliberately
	// detached and not watched.
	originPpid := os.Getppid()

	// Prevent MCP recursion deadlock: when the daemon spawns opencode
	// (which loads yesmem mcp), the child mcp must not reconnect to the
	// same daemon that is blocked waiting for opencode to finish.
	// YESMEM_ALLOW_CHILD_MCP=1 overrides: used for explicit agent calls (Telegram).
	if os.Getenv("YESMEM_DAEMON_CHILD") == "1" &&
		os.Getenv("YESMEM_ALLOW_CHILD_MCP") != "1" {
		os.Exit(0)
	}

	dataDir := yesmemDataDir()

	srv, err := yesmcp.New(dataDir)
	if err != nil {
		log.Fatalf("mcp server: %v", err)
	}
	if err := srv.ServeStdio(originPpid); err != nil {
		log.Fatalf("mcp server: %v", err)
	}
}

func runCapsMCP() {
	// Captured before anything that can block, for the same reason as in runMCP:
	// a dead client must be noticed, and a subreaper's pid never changes.
	originPpid := os.Getppid()

	// Same recursion guard as the yesmem server: a caps server spawned by the
	// daemon must not reconnect to the daemon that is waiting for its child.
	if os.Getenv("YESMEM_DAEMON_CHILD") == "1" &&
		os.Getenv("YESMEM_ALLOW_CHILD_MCP") != "1" {
		os.Exit(0)
	}

	srv, err := yesmcp.NewCapsServer(yesmemDataDir())
	if err != nil {
		log.Fatalf("caps mcp server: %v", err)
	}
	if err := srv.ServeStdio(originPpid); err != nil {
		log.Fatalf("caps mcp server: %v", err)
	}
}

func runDaemon() {
	runtime.GOMAXPROCS(4)

	home, _ := os.UserHomeDir()
	dataDir := yesmemDataDir()
	codexSessionsDir := filepath.Join(home, ".codex", "sessions")

	replace := false
	enableHTTP := false
	for _, arg := range os.Args[2:] {
		switch arg {
		case "--replace", "-r":
			replace = true
		case "--http":
			enableHTTP = true
		}
	}

	// Load app config for HTTP settings
	appCfg := config.Default()
	cfgPath := filepath.Join(dataDir, "config.yaml")
	if loaded, err := config.Load(cfgPath); err == nil {
		appCfg = loaded
	}

	// The Claude projects directory is a configuration value: the indexer and the
	// MEMORY.md sweep have to agree on where that is, and both resolve it here.
	projectsDir := appCfg.ClaudeProjectsDir()

	if err := daemon.Run(daemon.Config{
		DataDir:          dataDir,
		ProjectsDir:      projectsDir,
		CodexSessionsDir: codexSessionsDir,
		SessionSources:   []string{projectsDir, codexSessionsDir},
		Replace:          replace,
		HTTPEnabled:      enableHTTP || appCfg.HTTP.Enabled,
		HTTPListen:       appCfg.HTTP.Listen,
		PprofEnabled:     appCfg.Diagnostics.PprofEnabled(),
		PprofListen:      appCfg.Diagnostics.PprofListen,
		CapsDir:          appCfg.CapsDir,
		TerminalsSave: func() {
			if err := terminals.Save(dataDir); err != nil {
				log.Printf("[terminals] periodic save: %s", textutil.ErrorLine(err))
			}
		},
		LiveWindows: func() ([]daemon.LiveWindow, error) {
			ws, err := terminals.LiveWindows()
			if err != nil {
				return nil, err
			}
			out := make([]daemon.LiveWindow, 0, len(ws))
			for _, w := range ws {
				out = append(out, daemon.LiveWindow{XID: w.XID, Desktop: w.Workspace, Pid: w.Pid})
			}
			return out, nil
		},
	}); err != nil {
		log.Fatalf("daemon: %v", err)
	}
}

func yesmemDataDir() string {
	home, _ := os.UserHomeDir()
	dir := filepath.Join(home, ".claude", "yesmem")
	// ~/.claude itself can be 0777 (measured 18.10.2026; Claude Code creates it and
	// yesmem does not own it). The data directory inside it is 0700, so the
	// knowledge base is not reachable through the parent's mode. Documented only:
	// changing Claude Code's directory is not this tool's decision (YM-338).
	if err := os.MkdirAll(dir, 0o700); err != nil {
		log.Printf("yesmem data dir %q: %s", dir, textutil.ErrorLine(err))
	}
	// MkdirAll leaves the mode of a directory it did not create, so an existing
	// installation keeps its 0755 until this runs. The directory holds the
	// database, config.yaml with the API keys and auth_token (audit 16.10.2026,
	// YM-328). A mode it cannot set is reported, not fatal: unlike the database
	// and socket hardening, this path runs on every CLI call.
	if err := os.Chmod(dir, 0o700); err != nil {
		log.Printf("yesmem data dir %q: chmod: %s", dir, textutil.ErrorLine(err))
	}
	return dir
}

func printUsage() {
	fmt.Println("YesMem — Long-term memory for coding agents")
	fmt.Println()
	fmt.Println("Usage: yesmem <command>")
	fmt.Println()
	fmt.Println("Commands:")
	fmt.Println("  daemon          Run background indexer with file watching")
	fmt.Println("  mcp             Start MCP server (stdio)")
	fmt.Println("  caps-mcp        Start the caps MCP server (stdio) — every cap tool script as its own tool")
	fmt.Println("  briefing        Generate session briefing for hooks")
	fmt.Println("  micro-reminder  Output micro-reminder for UserPromptSubmit hook")
	fmt.Println("  idle-tick       Dynamic yesmem-usage reminder via daemon (replaces micro-reminder)")
	fmt.Println("  install         Interactive install wizard")
	fmt.Println("  regenerate-narratives  Re-generate all narratives with immersive prompt")
	fmt.Println("  bootstrap-persona     Run persona extraction [--force] [--limit N] [--all]")
	fmt.Println("  synthesize-persona    Force re-synthesis of persona directive (uses Opus)")
	fmt.Println("  reextract       Re-run extraction on existing sessions [--project P] [--last N] [--dry-run]")
	fmt.Println("  resolve-stale   List/resolve stale unfinished items [--dry-run]")
	fmt.Println("  restore-short-session-learnings  List/restore learnings wrongly superseded by a cleanup (session too short, junk) [--apply] [--ids 1,2,3]")
	fmt.Println("  restore-rulebased-learnings  List/restore user-owned learnings displaced by the rule-based dedup [--apply] [--ids 1,2,3] [--apply-no-displacer] [--no-displacer-ids 1,2,3] [--limit N]")
	fmt.Println("  pending-confirmation  List learnings from the retired pending_confirmation status [--project P] [--limit N] [--json]")
	fmt.Println("  resolve-check   Check commit message against open tasks (for git hooks)")
	fmt.Println("  backfill-flavor Backfill session_flavor for sessions without one [--last N] [--dry-run]")
	fmt.Println("  embed-learnings Bulk-embed learnings into vector store [--force] [--all] [--batch-size N]")
	fmt.Println("  proxy           Start infinite-thread proxy [--port N] [--threshold N] [--target URL]")
	fmt.Println("  stop [target]   Stop daemon/proxy/all (default: all)")
	fmt.Println("  restart         Stop all, clean up, start daemon fresh")
	fmt.Println("  reap-stale-mcp  Kill yesmem-mcp helpers that still map a replaced binary [--dry-run]")
	fmt.Println("  hook-check      PreToolUse hook: warn about known gotchas")
	fmt.Println("  hook-guard      PreToolUse hook: evaluate tool calls against RULES.md via LLM")
	fmt.Println("  hook-failure    PostToolUseFailure hook: learn gotcha + deep search (combined)")
	fmt.Println("  hook-learn      PostToolUseFailure hook: auto-learn gotchas (legacy, use hook-failure)")
	fmt.Println("  hook-assist     Deep search on Bash failures (legacy, use hook-failure)")
	fmt.Println("  claudemd        Regenerate CLAUDE.md ops files [--all] [--dry-run]")
	fmt.Println("  add-docs        Ingest documentation [--name N --path P|--file F] [--project P] [--dry-run]")
	fmt.Println("  sync-docs       Re-sync registered doc sources [--name N|--project P|--all] [--prune]")
	fmt.Println("  list-docs       List registered documentation sources [--project P]")
	fmt.Println("  remove-docs     Remove a doc source and its chunks [--name N] [--project P]")
	fmt.Println("  export [path]   Export learnings + persona to JSON (default: yesmem-export.json)")
	fmt.Println("  import <file> [--distrust-file-sources]  Import learnings from JSON export file")
	fmt.Println("  backup [path]   Back up database to timestamped file (default: backups/)")
	fmt.Println("  archive-sessions  Write archive documents for indexed sessions without one [--project P] [--dry-run]")
	fmt.Println("  repair-attribution  Repair learnings attributed to the wrong session [--apply] [--db F] [--opencode-db F] [--since D]")
	fmt.Println("  repair-messages-fts  Backfill missing messages_fts rows for message_search [--apply] [--db F] [--examples N]")
	fmt.Println("  migrate-project <from> <to>  Rename project across all tables [--no-backup]")
	fmt.Println("  migrate-messages            Move messages to separate messages.db + FTS5")
	fmt.Println("  cost            Show API cost summary")
	fmt.Println("  stats           Learning statistics per category/project [--project P] [--json]")
	fmt.Println("  benchmark       Embedding/search performance measurement [--project P] [--json]")
	fmt.Println("  trait-cleanup   Deduplicate persona traits via cosine similarity [--dry-run] [--threshold F]")
	fmt.Println("  consolidate     Iterative knowledge consolidation [--rule-based] [--rounds=N]")
	fmt.Println("  check-update    Check if a new version is available")
	fmt.Println("  update          Download and install the latest version")
	fmt.Println("  migrate         Run post-update DB/config migration")
	fmt.Println("  quickstart      Fast extraction of last N sessions [--last N]")
	fmt.Println("  uninstall       Remove all YesMem registrations")
	fmt.Println("  status          Show index status")
	fmt.Println("  verify-claims   Judge a DONE report against the repository [--repo P] [--report file|-|--project P --section S] [--base R] [--head R] [--profile P] [--policy P] [--budget D] [--report-session S] [--plan-thread T] [--strict] [--json]; --init writes the project profile .yesmem/verify.yaml after a passing proof run")
	fmt.Println("  save-terminals  Snapshot open terminal windows (positions + sessions)")
	fmt.Println("  restart-terminals  Reopen saved terminal windows after a reboot")
	fmt.Println("  spawn-terminal [dir]  Start a new terminal session as a managed (relayable) agent; default: current dir")
	fmt.Println("  version         Show version")
	fmt.Println("  cbm-gc [--dry-run]  Delete CBM index DBs of removed worktrees [--dry-run]")
	fmt.Println("  clusters-gc [--apply]  Delete learning clusters no live project maps to, clear dangling supersede edges (default: list)")
	fmt.Println()
	fmt.Println("Hooks (called by Claude Code, not directly):")
	fmt.Println("  briefing-hook   SessionStart hook (briefing generation)")
	fmt.Println("  hook-resolve    PostToolUse hook: auto-resolve tasks on commit")
	fmt.Println("  hook-think      Inner voice reminder for UserPromptSubmit/PreToolUse")
	fmt.Println("  statusline      Claude Code status bar (reads JSON from stdin)")
	fmt.Println("  session-end     Stop hook: session cleanup")
}

func runConsolidate() {
	dataDir := yesmemDataDir()
	store, err := storage.Open(filepath.Join(dataDir, "yesmem.db"))
	if err != nil {
		log.Fatalf("open store: %s", textutil.ErrorLine(err))
	}
	defer store.Close()

	maxRounds := 3
	ruleOnly := false
	for _, arg := range os.Args[2:] {
		switch arg {
		case "--rule-based":
			ruleOnly = true
		}
		if strings.HasPrefix(arg, "--rounds=") {
			fmt.Sscanf(arg, "--rounds=%d", &maxRounds)
		}
	}

	var ext *extraction.Extractor
	if !ruleOnly {
		cfg, _ := config.Load(filepath.Join(dataDir, "config.yaml"))
		if cfg == nil {
			cfg = config.Default()
		}
		apiKey := cfg.ResolvedAPIKey()
		if apiKey == "" {
			apiKey = daemon.ReadClaudeCodeAPIKey()
		}
		client, err := extraction.NewLLMClient(cfg.LLM.Provider, apiKey, cfg.ModelID(), cfg.LLM.ClaudeBinary, cfg.ResolvedOpenAIBaseURL())
		if err != nil {
			log.Printf("warn: no LLM client — falling back to rule-based only: %s", textutil.ErrorLine(err))
			ruleOnly = true
		} else {
			ext = extraction.NewExtractor(redacted(cfg, client), store)
		}
	}

	result := extraction.RunConsolidation(store, ext, nil, extraction.ConsolidateConfig{
		MaxRounds:     maxRounds,
		RuleBasedOnly: ruleOnly,
	})

	fmt.Printf("Consolidation: %d rounds, %d checked, %d superseded, %d bigram candidates, %d embedding comparisons (%d dimensions)\n",
		result.Rounds, result.TotalChecked, result.TotalSuperseded, result.BigramComparisons, result.EmbeddingComparisons, result.EmbeddingDimensions)
}

func hasFlag(args []string, flags ...string) bool {
	for _, arg := range args {
		for _, flag := range flags {
			if arg == flag {
				return true
			}
		}
	}
	return false
}

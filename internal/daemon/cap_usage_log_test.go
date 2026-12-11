package daemon

import (
	"encoding/json"
	"testing"
	"time"
)

// Cap liveness was only guessable from logs, so every execute_cap call has to
// land in the table — including the ones that fail before a handler runs.
func TestExecuteCap_LogsEveryCall(t *testing.T) {
	if testing.Short() {
		t.Skip("needs bash on PATH")
	}
	h, store := mustHandler(t)
	los35bUnsandboxed(t, h)

	h.handleExecuteCap(map[string]any{})
	h.handleExecuteCap(map[string]any{"name": "nonexistent_cap"})
	h.handleSaveCap(map[string]any{
		"name": "usage_cap", "description": "logs a call", "handler_bash": "echo ok", "scope": "user",
	})
	if resp := h.handleExecuteCap(map[string]any{"name": "usage_cap"}); resp.Error != "" {
		t.Fatalf("execute: %s", resp.Error)
	}

	calls, failures, last, err := store.CapUsageSince("usage_cap", time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatalf("since: %v", err)
	}
	if calls != 1 || failures != 0 {
		t.Fatalf("want the successful call logged, got %d calls / %d failures", calls, failures)
	}
	if last.IsZero() {
		t.Fatal("last use not recorded")
	}

	_, failures, _, err = store.CapUsageSince("nonexistent_cap", time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatalf("since: %v", err)
	}
	if failures != 1 {
		t.Fatalf("want the failed call logged, got %d failures", failures)
	}
}

// The liveness answer belongs to the inventory: without it a cleanup of dead
// caps still needs a log search.
func TestGetCaps_ReportsUsagePerCap(t *testing.T) {
	if testing.Short() {
		t.Skip("needs bash on PATH")
	}
	h, _ := mustHandler(t)
	los35bUnsandboxed(t, h)

	h.handleSaveCap(map[string]any{
		"name": "counted_cap", "description": "counts its calls", "handler_bash": "echo ok", "scope": "user",
	})
	if resp := h.handleExecuteCap(map[string]any{"name": "counted_cap"}); resp.Error != "" {
		t.Fatalf("execute: %s", resp.Error)
	}

	resp := h.handleGetCaps(map[string]any{"name": "counted_cap"})
	if resp.Error != "" {
		t.Fatalf("get_caps: %s", resp.Error)
	}
	var entries []capResult
	if err := json.Unmarshal([]byte(resp.Result), &entries); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("want 1 cap, got %d", len(entries))
	}
	if entries[0].Usage == nil {
		t.Fatal("no usage reported beside the cap")
	}
	if entries[0].Usage.Calls != 1 || entries[0].Usage.Failures != 0 {
		t.Fatalf("want 1 call / 0 failures, got %d / %d", entries[0].Usage.Calls, entries[0].Usage.Failures)
	}
}

// Cap arguments routinely carry tokens; the row keeps a hash and a length.
func TestExecuteCap_StoresArgumentHashNotPlaintext(t *testing.T) {
	if testing.Short() {
		t.Skip("needs bash on PATH")
	}
	h, store := mustHandler(t)
	los35bUnsandboxed(t, h)

	h.handleSaveCap(map[string]any{
		"name": "secret_cap", "description": "takes an argument", "handler_bash": "echo done", "scope": "user",
	})
	args := `{"token":"hunter2"}`
	if resp := h.handleExecuteCap(map[string]any{"name": "secret_cap", "args": args}); resp.Error != "" {
		t.Fatalf("execute: %s", resp.Error)
	}

	var hash, errText string
	var argLen int
	err := store.DB().QueryRow(`SELECT args_hash, args_len, COALESCE(error, '') FROM cap_usage
		WHERE cap_name = 'secret_cap' ORDER BY id DESC LIMIT 1`).Scan(&hash, &argLen, &errText)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if hash == "" || argLen != len(args) {
		t.Fatalf("want a hash and the argument length %d, got %q / %d", len(args), hash, argLen)
	}
	if hash == args || errText == args {
		t.Fatal("argument plaintext reached the row")
	}
}

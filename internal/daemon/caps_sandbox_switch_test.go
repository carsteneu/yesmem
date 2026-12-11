package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carsteneu/yesmem/internal/capfile"
	"github.com/carsteneu/yesmem/internal/config"
)

// caps.enforce_project_sandbox defaults to off, and then every site that used to
// refuse sandbox: none on a project-bound cap has to allow it. Each site is
// pinned on its own, so a half-wired switch shows up as a failing path instead of
// a passing suite.

func TestCapsSandboxSwitchOff_SaveCapAcceptsProjectBoundNone(t *testing.T) {
	h, _ := mustHandler(t)
	resp := h.handleSaveCap(map[string]any{
		"name":        "switch_off_save",
		"description": "runs unsandboxed",
		"scripts":     `[{"name":"x","kind":"handler","runtime":"bash","body":"echo hi","sandbox":"none"}]`,
		"scope":       "project",
		"project":     t.TempDir(),
	})
	if resp.Error != "" {
		t.Fatalf("lock off must accept a project-bound cap with sandbox=none: %s", resp.Error)
	}
}

func TestCapsSandboxSwitchOff_MoveCapAcceptsUnsandboxedScript(t *testing.T) {
	h, _ := mustHandler(t)
	proj := t.TempDir()

	resp := h.handleSaveCap(map[string]any{
		"name":        "switch_off_move",
		"description": "d",
		"scope":       "user",
		"scripts":     `[{"name":"run","kind":"handler","runtime":"bash","body":"echo hi","sandbox":"none"}]`,
	})
	if resp.Error != "" {
		t.Fatalf("seed save_cap: %s", resp.Error)
	}

	resp = h.handleMoveCap(map[string]any{"name": "switch_off_move", "to_project": proj})
	if resp.Error != "" {
		t.Fatalf("lock off must let move_cap bind an unsandboxed cap to a project: %s", resp.Error)
	}
}

func TestCapsSandboxSwitchOff_ExecuteCapRunsProjectBoundNone(t *testing.T) {
	if testing.Short() {
		t.Skip("needs bash on PATH")
	}
	isolateHome(t)
	h, _ := mustHandler(t)
	project := t.TempDir()
	los35bInsertCap(t, h, "switch_off_exec", project, "echo ran-when-lock-off", "none")

	resp := h.handleExecuteCap(map[string]any{"name": "switch_off_exec", "fn": "run", "args": "{}", "project": project})
	if resp.Error != "" {
		t.Fatalf("lock off must run a project-bound cap with sandbox=none: %s", resp.Error)
	}
	if !strings.Contains(string(resp.Result), "ran-when-lock-off") {
		t.Errorf("the body did not run, result = %s", resp.Result)
	}
}

func TestCapsSandboxSwitchOff_ScheduleCreateAcceptsProjectBoundNone(t *testing.T) {
	h, _ := mustHandler(t)
	h.scheduler = newScheduler(nil, nil)
	los35cSeedCap(t, h, "switch_off_bound", "/home/u/proj", "project", "none", "echo hi")

	resp := h.handleSchedule(map[string]any{
		"action":      "create",
		"name":        "switch_off_job",
		"cron":        "*/5 * * * *",
		"mode":        "bash",
		"cap_name":    "switch_off_bound",
		"script_name": "run",
		"sandbox":     "none",
		"project":     "/home/u/proj",
	})
	if resp.Error != "" {
		t.Fatalf("lock off must accept a sandbox=none job on a project-bound cap: %s", resp.Error)
	}
}

// The startup line has to say what the lock actually does: the run paths refuse
// an unsandboxed project-bound cap only while the switch is on. A line that
// promises a refusal the configuration will not deliver is a false security
// statement in the one place an operator reads at startup.
func TestCapsSandboxSwitch_LoadLogNamesTheActiveRule(t *testing.T) {
	h, _ := mustHandler(t)
	h.defaultSandboxProfile = ProfileNone
	h.sandboxDefaultSet = true
	los35bInsertCap(t, h, "switch_log_cap", t.TempDir(), "echo hi", "")

	offLog := los64bCaptureLog(t, func() { logSandboxProfilesOnLoad(h) })
	if !strings.Contains(offLog, "runs unsandboxed") {
		t.Errorf("lock off: the load line does not name the unsandboxed run:\n%s", offLog)
	}
	if strings.Contains(offLog, "the run paths refuse it") {
		t.Errorf("lock off: the load line still claims a refusal:\n%s", offLog)
	}

	h.capsSandboxLockEnabled = true
	onLog := los64bCaptureLog(t, func() { logSandboxProfilesOnLoad(h) })
	if !strings.Contains(onLog, "the run paths refuse it") {
		t.Errorf("lock on: the load line does not name the refusal:\n%s", onLog)
	}
}

// The switch reaches the handler through one assignment; a wrong yaml key or a
// lost line there would leave every per-site test green because they set the
// field directly. This walks the real path: config.yaml -> Load -> handler.
func TestCapsSandboxSwitchWiring_ConfigReachesTheHandler(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("caps:\n  enforce_project_sandbox: true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}

	h, _ := mustHandler(t)
	applyCapsSandboxPolicy(h, cfg)
	if !h.projectSandboxLockEnforced() {
		t.Error("caps.enforce_project_sandbox: true did not reach the handler")
	}
}

// The fire path decides the profile on its own (script, else job, else default),
// so it is a separate decision site from schedule create.
func TestCapsSandboxSwitchOff_FireJobBashRunsProjectBoundNone(t *testing.T) {
	h, _ := mustHandler(t)
	marker := filepath.Join(t.TempDir(), "ran")
	los35cSeedCap(t, h, "switch_off_fire", "/home/u/proj", "project", "none", "touch "+marker)

	job := &ScheduledJob{
		ID:         "switch-off-fire",
		Name:       "switch off fire",
		Mode:       "bash",
		CapName:    "switch_off_fire",
		ScriptName: "run",
		Project:    "/home/u/proj",
		Sandbox:    ProfileNone,
	}
	h.fireJobBash(job)

	if _, err := os.Stat(marker); err != nil {
		runs, readErr := h.store.GetBashJobRuns(job.ID, 1)
		t.Fatalf("lock off: the job did not run the project-bound cap (runs=%v err=%v): %v", runs, readErr, err)
	}
}

// The switch turns off the sandbox lock, not the validation of the value that
// names the profile. A save that carries an unreadable sandbox string stores a
// row ParseCapMeta refuses on the way back in, so every reader (listing, exec,
// repair) loses the cap. That refusal has to survive the switch.
func TestCapsSandboxSwitchOff_RejectsAnUnparsableSandboxValue(t *testing.T) {
	h, _ := mustHandler(t)
	resp := h.handleSaveCap(map[string]any{
		"name":        "switch_off_bad_profile",
		"description": "d",
		"scripts":     `[{"name":"x","kind":"handler","runtime":"bash","body":"echo hi","sandbox":"standart"}]`,
		"scope":       "project",
		"project":     t.TempDir(),
	})
	if resp.Error == "" {
		t.Fatal("a save with an unparsable sandbox value must be refused with the lock off")
	}
}

// The export is the round-trip leg: with the lock off, a sandbox: none on a
// project-bound row has to be written out as it is. Rewriting it to standard
// would change what the cap does after the next import.
func TestCapsSandboxSwitchOff_ExportKeepsSandboxNone(t *testing.T) {
	h, _ := mustHandler(t)
	project := t.TempDir()
	los35bInsertCap(t, h, "switch_off_export", project, "echo hi", "none")

	meta, _, err := h.loadCapMeta("switch_off_export", project)
	if err != nil {
		t.Fatalf("load cap: %v", err)
	}
	dir := t.TempDir()
	if err := WriteCapToDisk(meta, project, dir, h.store, h.configuredDefaultSandbox(), false); err != nil {
		t.Fatalf("write CAP.md: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "switch_off_export", "CAP.md"))
	if err != nil {
		t.Fatalf("read CAP.md: %v", err)
	}
	if !strings.Contains(string(data), "sandbox: none") {
		t.Errorf("export rewrote the script's sandbox line:\n%s", data)
	}
	if _, err := capfile.ParseWithOptions(data, capfile.Options{DefaultScope: "project"}); err != nil {
		t.Errorf("exported CAP.md does not parse with the lock off: %v", err)
	}
}

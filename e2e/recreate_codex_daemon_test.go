//go:build e2e

package e2e

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/fsnotify/fsnotify"
	"rex-tg/internal/agents"
	"rex-tg/internal/agents/codex"
	"rex-tg/internal/config"
	"rex-tg/internal/daemon"
	"rex-tg/internal/install"
	"rex-tg/internal/rex"
	"rex-tg/internal/store"
	"rex-tg/internal/telegram/tgtest"
)

const (
	realCodexRecreateOptIn         = "REX_TG_E2E_REAL_CODEX_RECREATE"
	codexExecHomeEnv               = "REX_TG_E2E_CODEX_EXEC_HOME"
	codexHookRouteFile             = ".rex-tg-e2e-hook-route.json"
	codexHookReceiptFile           = "codex-hook-receipts.jsonl"
	codexHookReceiptLimit          = 32 << 10
	codexRecreateTurnMarker        = "rex-tg-codex-recreate-second-turn"
	codexRecreateTurnPrompt        = codexRecreateTurnMarker + ". " + codexFixturePrompt
	codexModelMenuTitle            = "Meet GPT-6 Sol"
	codexTryNewModel               = "1. Try new model"
	codexUseExistingModel          = "2. Use existing model"
	codexModelMenuFooter           = "enter/esc confirm · ⌃c quit"
	codexRecreateStatusTitleSuffix = "recreate-second-turn. Reply with exactly rex-c…"
)

type codexHookRoute struct {
	Home     string `json:"home"`
	Profile  string `json:"profile"`
	Project  string `json:"project"`
	Target   string `json:"target"`
	Receipt  string `json:"receipt"`
	NativeID string `json:"native_id"`
}

type codexHookPayload struct {
	Event     string `json:"hook_event_name"`
	SessionID string `json:"session_id"`
}

type codexHookReceipt struct {
	HookEntered                   bool   `json:"hook_entered"`
	CodexHomeRouteValid           bool   `json:"codex_home_route_valid"`
	RexBlockPresent               bool   `json:"rex_block_present"`
	HookInputRead                 bool   `json:"hook_input_read"`
	HookPayloadJSON               bool   `json:"hook_payload_json"`
	HookEvent                     string `json:"hook_event"`
	HookSessionStart              bool   `json:"hook_session_start"`
	HookUserPromptSubmit          bool   `json:"hook_user_prompt_submit"`
	HookStop                      bool   `json:"hook_stop"`
	HookSessionIDMatchesSynthetic bool   `json:"hook_session_id_matches_synthetic"`
	HookCLIStarted                bool   `json:"hook_cli_started"`
	HookCLIExitKnown              bool   `json:"hook_cli_exit_known"`
	HookCLIExitCode               int    `json:"hook_cli_exit_code"`
	SpoolFileObserved             bool   `json:"spool_file_observed"`
	SpoolFileConsumed             bool   `json:"spool_file_consumed"`
}

type codexHookConfig struct {
	Hooks map[string][]codexHookGroup `json:"hooks"`
}

type codexHookGroup struct {
	Hooks []codexHookEntry `json:"hooks"`
}

type codexHookEntry struct {
	Type    string `json:"type"`
	Command string `json:"command"`
}

func init() {
	// The private Rex server sets this exact scratch HOME marker for the
	// managed-exec entry point in the running test binary.
	if len(os.Args) >= 4 && os.Args[1] == codex.ManagedExec {
		home := os.Getenv(codexExecHomeEnv)
		if home != "" && os.Args[2] == home && os.Args[3] == filepath.Join(home, "codex-home") {
			fmt.Fprintln(os.Stderr, codex.ExecManaged(os.Args[2:], os.Getenv))
			os.Exit(1)
		}
	}
	if len(os.Args) == 3 && os.Args[1] == "hook" && os.Args[2] == "codex" {
		codexHookTrampoline()
	}
}

func codexHookTrampoline() {
	profile := os.Getenv("CODEX_HOME")
	if !filepath.IsAbs(profile) || filepath.Clean(profile) != profile {
		fmt.Fprintln(os.Stderr, "Codex e2e hook has no canonical private CODEX_HOME")
		os.Exit(1)
	}
	data, err := os.ReadFile(filepath.Join(profile, codexHookRouteFile))
	if err != nil {
		fmt.Fprintln(os.Stderr, "read Codex e2e hook route:", err)
		os.Exit(1)
	}
	var route codexHookRoute
	if json.Unmarshal(data, &route) != nil {
		fmt.Fprintln(os.Stderr, "Codex e2e hook route did not match the verified scratch fixture")
		os.Exit(1)
	}
	routeScope := safeCodexHookReceiptScope(profile, route)
	routeValid := validCodexHookRoute(profile, route)
	receipt := codexHookReceipt{
		HookEntered: true, CodexHomeRouteValid: routeValid,
		RexBlockPresent: os.Getenv("REX_BLOCK") != "",
	}
	if !routeValid {
		if routeScope {
			writeCodexHookReceipt(route, receipt)
		}
		fmt.Fprintln(os.Stderr, "Codex e2e hook route did not match the verified scratch fixture")
		os.Exit(1)
	}
	payload, err := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
	receipt.HookInputRead = err == nil
	var hook codexHookPayload
	receipt.HookPayloadJSON = err == nil && json.Unmarshal(payload, &hook) == nil
	if receipt.HookPayloadJSON {
		receipt.HookEvent = codexHookEventName(hook.Event)
		receipt.HookSessionStart = hook.Event == "SessionStart"
		receipt.HookUserPromptSubmit = hook.Event == "UserPromptSubmit"
		receipt.HookStop = hook.Event == "Stop"
	}
	receipt.HookSessionIDMatchesSynthetic = receipt.HookPayloadJSON && route.NativeID != "" && hook.SessionID == route.NativeID
	if err != nil {
		if routeScope {
			writeCodexHookReceipt(route, receipt)
		}
		fmt.Fprintln(os.Stderr, "read Codex hook input:", err)
		os.Exit(1)
	}
	var probe *codexHookSpoolProbe
	if receipt.HookEvent != "unsupported" && receipt.HookSessionIDMatchesSynthetic {
		probe = newCodexHookSpoolProbe(route.Home, hook.Event, hook.SessionID, os.Getenv("REX_BLOCK"))
	}
	cmd := exec.Command(route.Target, "hook", "codex")
	cmd.Stdin = bytes.NewReader(payload)
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	err = cmd.Run()
	receipt.HookCLIStarted = cmd.Process != nil
	if cmd.ProcessState != nil {
		receipt.HookCLIExitKnown = true
		receipt.HookCLIExitCode = cmd.ProcessState.ExitCode()
	}
	if probe != nil {
		receipt.SpoolFileObserved, receipt.SpoolFileConsumed = probe.result(2 * time.Second)
	}
	if routeScope {
		writeCodexHookReceipt(route, receipt)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "dispatch Codex hook to the isolated rex-tg CLI:", err)
		os.Exit(1)
	}
	os.Exit(0)
}

func validCodexHookRoute(profile string, route codexHookRoute) bool {
	resolvedProfile, err := filepath.EvalSymlinks(profile)
	return safeCodexHookReceiptScope(profile, route) && err == nil && resolvedProfile == profile &&
		safeCodexHookTarget(route.Target)
}

func safeCodexHookReceiptScope(profile string, route codexHookRoute) bool {
	resolvedProfile, err := filepath.EvalSymlinks(profile)
	return err == nil && resolvedProfile == profile && safeCodexHookHome(route.Home) &&
		os.Getenv("HOME") == route.Home && route.Profile == filepath.Join(route.Home, "codex-home") &&
		profile == route.Profile && safeCodexHookProject(route.Home, route.Project) &&
		route.Receipt == codexHookReceiptPath(profile)
}

func codexHookReceiptPath(profile string) string {
	return filepath.Join(profile, codexHookReceiptFile)
}

func writeCodexHookReceipt(route codexHookRoute, receipt codexHookReceipt) {
	if !safeCodexHookReceiptScope(route.Profile, route) {
		return
	}
	path := codexHookReceiptPath(route.Profile)
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() || info.Size() >= codexHookReceiptLimit {
			return
		}
	} else if !os.IsNotExist(err) {
		return
	}
	data, err := json.Marshal(receipt)
	if err != nil || len(data)+1 > codexHookReceiptLimit {
		return
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || info.Size()+int64(len(data)+1) > codexHookReceiptLimit {
		return
	}
	_, _ = file.Write(append(data, '\n'))
}

func readCodexHookReceipts(path string) ([]codexHookReceipt, error) {
	info, err := os.Stat(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() > codexHookReceiptLimit {
		return nil, fmt.Errorf("receipt unavailable")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var receipts []codexHookReceipt
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		if len(line) == 0 {
			continue
		}
		var receipt codexHookReceipt
		if json.Unmarshal(line, &receipt) != nil {
			return nil, fmt.Errorf("receipt parse failed")
		}
		receipts = append(receipts, receipt)
	}
	return receipts, nil
}

func codexHookReceiptSummary(path string) string {
	receipts, err := readCodexHookReceipts(path)
	if err != nil {
		return "unavailable"
	}
	if len(receipts) == 0 {
		return "none (hook subprocess not observed)"
	}
	var summary []string
	for _, r := range receipts {
		summary = append(summary, fmt.Sprintf("event=%s entered=%t route=%t rex_block=%t stdin=%t json=%t session_start=%t user_prompt_submit=%t stop=%t id_matches=%t cli_started=%t cli_exit_known=%t cli_exit_code=%d spool_observed=%t spool_consumed=%t",
			r.HookEvent, r.HookEntered, r.CodexHomeRouteValid, r.RexBlockPresent, r.HookInputRead, r.HookPayloadJSON,
			r.HookSessionStart, r.HookUserPromptSubmit, r.HookStop, r.HookSessionIDMatchesSynthetic,
			r.HookCLIStarted, r.HookCLIExitKnown, r.HookCLIExitCode, r.SpoolFileObserved, r.SpoolFileConsumed))
	}
	return strings.Join(summary, "; ")
}

func codexHookEventName(event string) string {
	switch event {
	case "SessionStart", "UserPromptSubmit", "Stop", "PermissionRequest":
		return event
	default:
		return "unsupported"
	}
}

func codexHookReceiptEvent(receipt codexHookReceipt, event string) bool {
	switch event {
	case "SessionStart":
		return receipt.HookSessionStart
	case "UserPromptSubmit":
		return receipt.HookUserPromptSubmit
	case "Stop":
		return receipt.HookStop
	default:
		return false
	}
}

func codexHookReceiptFailure(receipt codexHookReceipt, nativeID string) string {
	switch {
	case !receipt.HookEntered:
		return "hook subprocess was not entered"
	case !receipt.CodexHomeRouteValid:
		return "private CODEX_HOME route was invalid"
	case !receipt.RexBlockPresent:
		return "REX_BLOCK was absent"
	case !receipt.HookInputRead || !receipt.HookPayloadJSON:
		return "hook stdin payload was not valid JSON"
	case !receipt.HookSessionIDMatchesSynthetic || nativeID == "":
		return "hook native ID did not match the synthetic Codex session"
	case !receipt.HookCLIStarted:
		return "isolated rex-tg hook CLI did not start"
	case !receipt.HookCLIExitKnown || receipt.HookCLIExitCode != 0:
		return fmt.Sprintf("isolated rex-tg hook CLI did not exit successfully: known=%t code=%d", receipt.HookCLIExitKnown, receipt.HookCLIExitCode)
	case !receipt.SpoolFileObserved:
		return "matching daemon spool receipt was not observed"
	case !receipt.SpoolFileConsumed:
		return "matching daemon spool receipt was not consumed"
	default:
		return ""
	}
}

func waitCodexHookEventReceipts(t *testing.T, path, nativeID string, timeout time.Duration) []codexHookReceipt {
	t.Helper()
	deadline := time.Now().Add(timeout)
	firstFailure := "UserPromptSubmit hook receipt was not observed"
	for time.Now().Before(deadline) {
		receipts, err := readCodexHookReceipts(path)
		if err != nil {
			firstFailure = fmt.Sprintf("hook receipt read failed: %v", err)
		} else {
			seen := map[string]bool{"UserPromptSubmit": false, "Stop": false}
			for _, receipt := range receipts {
				for event := range seen {
					if codexHookReceiptEvent(receipt, event) {
						seen[event] = true
						if failure := codexHookReceiptFailure(receipt, nativeID); failure != "" {
							t.Fatalf("Codex %s hook receipt failed: %s; sanitized receipts=%s", event, failure, codexHookReceiptSummary(path))
						}
					}
				}
			}
			switch {
			case !seen["UserPromptSubmit"]:
				firstFailure = "UserPromptSubmit hook receipt was not observed"
			case !seen["Stop"]:
				firstFailure = "Stop hook receipt was not observed after UserPromptSubmit"
			default:
				for _, receipt := range receipts {
					if codexHookReceiptEvent(receipt, "SessionStart") {
						if failure := codexHookReceiptFailure(receipt, nativeID); failure != "" {
							t.Fatalf("Codex SessionStart hook receipt failed: %s; sanitized receipts=%s", failure, codexHookReceiptSummary(path))
						}
					}
				}
				return receipts
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("first missing Codex hook predicate: %s; sanitized receipts=%s", firstFailure, codexHookReceiptSummary(path))
	return nil
}

func codexHookEventCount(receipts []codexHookReceipt, event string) int {
	count := 0
	for _, receipt := range receipts {
		if codexHookReceiptEvent(receipt, event) {
			count++
		}
	}
	return count
}

type codexHookSpoolProbe struct {
	dir, event, sessionID, block string
	watcher                      *fsnotify.Watcher
	observed                     map[string]bool
	consumed                     bool
}

func newCodexHookSpoolProbe(home, event, sessionID, block string) *codexHookSpoolProbe {
	dir := config.Default(home).SpoolDir()
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return nil
	}
	if err := watcher.Add(dir); err != nil {
		_ = watcher.Close()
		return nil
	}
	return &codexHookSpoolProbe{dir: dir, event: event, sessionID: sessionID, block: block,
		watcher: watcher, observed: make(map[string]bool)}
}

func (p *codexHookSpoolProbe) result(timeout time.Duration) (bool, bool) {
	defer p.watcher.Close()
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		p.scan()
		if p.consumed {
			return true, true
		}
		select {
		case event, ok := <-p.watcher.Events:
			if !ok {
				return len(p.observed) != 0, p.consumed
			}
			name := filepath.Base(event.Name)
			if strings.HasSuffix(name, ".json") && !strings.HasPrefix(name, ".") {
				p.observe(event.Name)
			}
		case <-ticker.C:
		case <-deadline.C:
			p.scan()
			return len(p.observed) != 0, p.consumed
		}
	}
}

func (p *codexHookSpoolProbe) scan() {
	entries, err := os.ReadDir(p.dir)
	if err != nil {
		return
	}
	for i, entry := range entries {
		if i >= 32 {
			break
		}
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".json") || strings.HasPrefix(name, ".") {
			continue
		}
		p.observe(filepath.Join(p.dir, name))
	}
	for path := range p.observed {
		if _, err := os.Stat(path); os.IsNotExist(err) {
			p.consumed = true
		}
	}
}

func (p *codexHookSpoolProbe) observe(path string) {
	if p.observed[path] {
		return
	}
	data, err := os.ReadFile(path)
	if err != nil || len(data) > 1<<20 {
		return
	}
	var report struct {
		Runtime string          `json:"runtime"`
		Event   string          `json:"event"`
		Block   string          `json:"rex_block"`
		Payload json.RawMessage `json:"payload"`
	}
	if json.Unmarshal(data, &report) != nil || report.Runtime != "codex" || report.Event != p.event || report.Block != p.block {
		return
	}
	var payload codexHookPayload
	if json.Unmarshal(report.Payload, &payload) != nil || payload.Event != p.event || payload.SessionID != p.sessionID {
		return
	}
	p.observed[path] = true
}

func writeCodexHookRoute(t *testing.T, route codexHookRoute) {
	t.Helper()
	data, err := json.Marshal(route)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(route.Profile, codexHookRouteFile)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write the fixture-scoped Codex hook route: %v", err)
	}
}

func safeCodexHookHome(home string) bool {
	if !filepath.IsAbs(home) || filepath.Clean(home) != home || filepath.Base(home) != "home" {
		return false
	}
	resolved, err := filepath.EvalSymlinks(home)
	return err == nil && resolved == home
}

func safeCodexHookProject(home, project string) bool {
	if !filepath.IsAbs(project) || filepath.Clean(project) != project || filepath.Base(project) != "project" ||
		filepath.Dir(project) != filepath.Dir(home) {
		return false
	}
	resolved, err := filepath.EvalSymlinks(project)
	return err == nil && resolved == project
}

func safeCodexHookTarget(path string) bool {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || filepath.Base(path) != "rex-tg" {
		return false
	}
	programDir := filepath.Dir(path)
	buildIndex := filepath.Base(programDir)
	if buildIndex == "" || strings.Trim(buildIndex, "0123456789") != "" ||
		!strings.HasPrefix(filepath.Base(filepath.Dir(programDir)), "rextg-e2e-bin-") {
		return false
	}
	resolved, resolveErr := filepath.EvalSymlinks(path)
	info, err := os.Stat(path)
	resolvedInfo, resolvedErr := os.Stat(resolved)
	return resolveErr == nil && resolvedErr == nil && err == nil && os.SameFile(info, resolvedInfo) &&
		info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0
}

func safeCodexHookInstallerBinary(path string) bool {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return false
	}
	executable, err := os.Executable()
	if err != nil {
		return false
	}
	resolved, err := filepath.EvalSymlinks(executable)
	if err != nil || resolved != path {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0
}

func verifyCodexFixtureHooks(t *testing.T, hooksPath, installerBinary, home, codexHome, project string) {
	t.Helper()
	if hooksPath != filepath.Join(codexHome, "hooks.json") || !safeCodexHookInstallerBinary(installerBinary) {
		t.Fatalf("refusing to trust hooks outside the running test binary and scratch CODEX_HOME: hooks=%q binary=%q", hooksPath, installerBinary)
	}
	if strings.ContainsAny(installerBinary, " \t\n'\"\\$`&;|<>()*?[]{}!#~") {
		t.Fatalf("test hook installer binary path requires unexpected shell quoting: %q", installerBinary)
	}
	var sources []string
	err := filepath.WalkDir(filepath.Dir(home), func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.Name() == "hooks.json" && !entry.IsDir() {
			sources = append(sources, path)
		}
		return nil
	})
	if err != nil || len(sources) != 1 || sources[0] != hooksPath {
		t.Fatalf("scratch Codex fixture must have one hook source at CODEX_HOME/hooks.json: sources=%q walk_err=%v", sources, err)
	}
	for _, path := range []string{filepath.Join(home, ".codex", "hooks.json"), filepath.Join(project, ".codex", "hooks.json")} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("refusing to trust with another scratch hook source at %q: %v", path, err)
		}
	}
	info, err := os.Lstat(hooksPath)
	if err != nil || !info.Mode().IsRegular() {
		t.Fatalf("scratch Codex hooks file is not a regular file: %v", err)
	}
	data, err := os.ReadFile(hooksPath)
	if err != nil {
		t.Fatalf("read only the scratch Codex hooks file: %v", err)
	}
	var config codexHookConfig
	if err := json.Unmarshal(data, &config); err != nil {
		t.Fatalf("decode scratch Codex hooks file: %v", err)
	}
	expectedCommand := installerBinary + " hook codex"
	events := []string{"SessionStart", "UserPromptSubmit", "Stop", "PermissionRequest"}
	if len(config.Hooks) != len(events) {
		t.Fatalf("scratch Codex hook source has unexpected events: got=%v want=%v", config.Hooks, events)
	}
	for _, event := range events {
		groups := config.Hooks[event]
		if len(groups) != 1 || len(groups[0].Hooks) != 1 {
			t.Fatalf("scratch Codex event %s does not have exactly one installed hook: %+v", event, groups)
		}
		entry := groups[0].Hooks[0]
		if entry.Type != "command" || entry.Command != expectedCommand {
			t.Fatalf("scratch Codex event %s has an unverified hook argv: type=%q command=%q want=%q", event, entry.Type, entry.Command, expectedCommand)
		}
	}
}

// TestRecreateCodexRealDaemonResumesNativeSessionInSameTopic verifies that
// the real daemon recreates a managed Codex TUI in a distinct PID, preserving
// the native Responses transcript and original Telegram topic without replay.
// All Codex network access is denied except the local Responses fixture.
//
//	REX_TG_E2E_REAL_CODEX_RECREATE=1 go test -tags=e2e ./e2e -run '^TestRecreateCodexRealDaemonResumesNativeSessionInSameTopic$' -timeout=150s
func TestRecreateCodexRealDaemonResumesNativeSessionInSameTopic(t *testing.T) {
	if os.Getenv(realCodexRecreateOptIn) != "1" {
		t.Skipf("set %s=1 to run the real Codex daemon recreation test", realCodexRecreateOptIn)
	}
	if runtime.GOOS != "darwin" {
		t.Skip("real Codex recreation requires macOS Seatbelt network isolation")
	}
	sandbox, err := exec.LookPath("sandbox-exec")
	if err != nil {
		t.Skip("sandbox-exec is unavailable; refusing to launch Codex without network isolation")
	}
	bin, err := exec.LookPath("codex")
	if err != nil {
		t.Skip("Codex CLI is not installed")
	}
	bin, err = filepath.Abs(bin)
	if err != nil {
		t.Fatal(err)
	}
	rexBin, err := exec.LookPath("rex")
	if err != nil {
		t.Skip("Rex CLI is not installed")
	}
	rexBin, err = filepath.Abs(rexBin)
	if err != nil {
		t.Fatal(err)
	}

	scratch, err := os.MkdirTemp("/tmp", "rextg-codex-")
	if err != nil {
		t.Fatalf("create short private Codex fixture directory: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(scratch) })
	scratch, err = filepath.EvalSymlinks(scratch)
	if err != nil {
		t.Fatal(err)
	}
	home, project := filepath.Join(scratch, "home"), filepath.Join(scratch, "project")
	codexHome := filepath.Join(home, "codex-home")
	for _, dir := range []string{home, project, codexHome} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	fixture := newCodexResponsesFixture(t)
	port := codexFixturePort(t, fixture)
	writeCodexProviderConfig(t, codexHome, port)
	nativeID := seedNativeCodexSession(t, sandbox, bin, home, codexHome, project, fixture, port)
	disableCodexTUIFixtureMCP(t, bin, home, codexHome, port)

	shim, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	shim, err = filepath.EvalSymlinks(shim)
	if err != nil {
		t.Fatal(err)
	}
	hook := program(t, "../cmd/rex-tg", "rex-tg")
	paths := install.DefaultPaths(home, shim)
	paths.CodexHooks = filepath.Join(codexHome, "hooks.json")
	if _, err := install.InstallCodex(paths); err != nil {
		t.Fatalf("install Codex hooks in the private CODEX_HOME: %v", err)
	}
	verifyCodexFixtureHooks(t, paths.CodexHooks, shim, home, codexHome, project)
	writeCodexHookRoute(t, codexHookRoute{
		Home: home, Profile: codexHome, Project: project, Target: hook,
		Receipt: codexHookReceiptPath(codexHome), NativeID: nativeID,
	})
	cfg := config.Default(home)
	cfg.Rex.CLI = rexBin
	cfg.Rex.NewSession = "codex-recreate-e2e"
	cfg.Rex.ScanInterval = config.Duration{Duration: 250 * time.Millisecond}
	cfg.InputSettings.JoinWindow = config.Duration{Duration: 100 * time.Millisecond}
	cfg.Agents.Codex.Launch = []string{codex.ManagedDirect, codexHome, bin}
	launch, err := codex.ResolveManagedLaunch(home, cfg.Agents.Codex.Launch)
	if err != nil {
		t.Fatalf("resolve the private managed Codex launch: %v", err)
	}
	transcript := findCodexNativeTranscript(t, codexHome, nativeID, project, launch)
	seedTranscript := inspectCodexFixtureTranscript(t, transcript, nativeID, project, codexFixturePrompt)
	if got := fixture.requests.Load(); got != 1 || !fixture.promptAccepted.Load() {
		t.Fatalf("native fixture seed was not exactly one accepted local prompt: requests=%d accepted=%t", got, fixture.promptAccepted.Load())
	}

	rx := startRexForRealCodex(t, sandbox, rexBin, scratch, home, codexHome, fixture)
	tg := tgtest.New(t)
	t.Cleanup(func() {
		if t.Failed() {
			logChat(t, tg, chatID)
		}
	})
	if err := os.MkdirAll(cfg.State.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	code, err := daemon.NewPairingCode(context.Background(), st, time.Now())
	closeErr := st.Close()
	if err != nil || closeErr != nil {
		t.Fatalf("prepare fake Telegram pairing: code error=%v, close error=%v", err, closeErr)
	}

	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() {
		runDone <- daemon.Run(ctx, daemon.Options{
			Config: cfg, Token: tg.Token(), Home: home,
			Logger: slog.New(slog.NewTextHandler(&tlog{t: t}, nil)), Rex: rx, Telegram: tg.Client(),
			Timing: daemon.Timing{
				Tick: 50 * time.Millisecond, Prep: 100 * time.Millisecond, TailPoll: 100 * time.Millisecond,
				Spool: 100 * time.Millisecond, NewAgentWait: 25 * time.Second, NewAgentPoll: 100 * time.Millisecond,
				RecreateExitWait: 12 * time.Second, LongPoll: time.Second,
			},
		})
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-runDone:
			if err != nil {
				t.Errorf("daemon stopped: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("daemon did not stop after cancellation")
		}
	})

	tg.PushMessage(chatID, 0, ownerID, "/start "+code)
	eventually(t, 8*time.Second, "fake Telegram pairing confirmation", func() bool {
		return botMessageContaining(tg, chatID, 0, "Paired") != nil
	})
	tg.PushMessage(chatID, 0, ownerID, "/new codex "+project)
	pane := waitManagedCodexPane(t, rx, launch, project, 30*time.Second, codexHookReviewReady, "the exact fixture-hook review menu")
	approveCodexFixtureHooks(t, rx, tg, pane, launch, project, paths.CodexHooks, shim, home, codexHome)
	pane = waitManagedCodexPane(t, rx, launch, project, 30*time.Second, codexPostTrustReady, "the neutral composer or exact model-only onboarding menu after fixture-hook trust")
	if screen := verifyManagedCodexPaneScreen(t, rx, pane, launch, project, home); codexExistingModelMenuReady(screen) {
		approveCodexExistingModel(t, rx, tg, pane, launch, project, home)
		pane = waitManagedCodexPane(t, rx, launch, project, 30*time.Second, codexEmptyComposerReady, "the neutral empty composer after the exact existing-model startup choice")
	} else if !codexEmptyComposerReady(screen) {
		t.Fatalf("refusing an unknown Codex post-trust prompt: screen=%q", redactCodexPaths(screen, home, project))
	}
	ensureCodexFixtureHasNoWarnings(t, rx, pane, launch, project, scratch)
	startupConv, startupPane, startupBound, startupErr := readCodexNativeHookBindingErr(cfg.DBPath(), nativeID)
	startupTopics := liveCodexFixtureTopics(tg)
	t.Logf("Codex startup snapshot after hook trust: live_topics=%v create_topic_calls=%d native_session_bound=%t pane_bound=%t snapshot_err=%v",
		startupTopics, len(tg.Calls("createForumTopic")), startupBound, startupPane.ID != 0, startupErr)
	if startupBound {
		t.Logf("Codex startup native-session evidence: runtime=%s native_id_matches=%t transcript_matches=%t cwd_matches=%t pane_source=%s pid_matches=%t block_matches=%t",
			startupConv.Runtime, startupConv.NativeID == nativeID, startupConv.Transcript == transcript, startupConv.CWD == project,
			startupPane.Source, startupPane.PID == pane.pid, startupPane.Block == pane.block)
	}

	// Switch the managed TUI to the genuine native Responses seed. The command
	// is entered once and only at the verified empty composer of this exact PID.
	screen, err := rx.Capture(ctx, pane.session, pane.block)
	if err != nil || !codexEmptyComposerReady(screen) {
		t.Fatalf("refusing to enter /resume without a verified empty Codex composer: ready=%t capture_err=%v screen=%q",
			codexEmptyComposerReady(screen), err, redactCodexPaths(screen, home, project))
	}
	proc, err := rx.Process(ctx, pane.session, pane.block)
	if err != nil || !proc.DirectExecutable(pane.pid, launch.Executable) || proc.Foreground.PID != pane.pid {
		t.Fatalf("refusing to enter /resume after the managed Codex target changed: process=%+v err=%v", proc, err)
	}
	resumeCommand := "/resume " + nativeID
	if err := rx.Paste(ctx, pane.session, pane.block, resumeCommand); err != nil {
		t.Fatalf("/resume paste outcome is unknown; will not retry: %v", err)
	}
	pasteDeadline := time.Now().Add(2 * time.Second)
	for {
		screen, err = rx.Capture(ctx, pane.session, pane.block)
		proc, processErr := rx.Process(ctx, pane.session, pane.block)
		if err == nil && processErr == nil && proc.Foreground.PID == pane.pid &&
			proc.DirectExecutable(pane.pid, launch.Executable) && strings.Contains(screen, nativeID) && strings.Contains(screen, "/resume") {
			break
		}
		if !time.Now().Before(pasteDeadline) {
			t.Fatalf("/resume was pasted but not submitted because its exact command screen was not verified: screen=%q capture_err=%v process_err=%v",
				redactCodexPaths(screen, home, project), err, processErr)
		}
		time.Sleep(25 * time.Millisecond)
	}
	if err := rx.SendKeys(ctx, pane.session, pane.block, "enter"); err != nil {
		t.Fatalf("/resume Enter outcome is unknown; will not retry: %v", err)
	}

	initialReceipts, err := readCodexHookReceipts(codexHookReceiptPath(codexHome))
	if err != nil {
		t.Fatalf("read sanitized Codex hook receipts immediately after native /resume: %v", err)
	}
	initialSessionStarts := codexHookEventCount(initialReceipts, "SessionStart")
	t.Logf("Codex native /resume hook evidence before the distinct turn: initial_SessionStart_receipts=%d sanitized_receipts=%s; zero means not observed, not passed",
		initialSessionStarts, codexHookReceiptSummary(codexHookReceiptPath(codexHome)))

	turnTranscript, turnRequests := submitCodexRecreateTurn(t, ctx, rx, pane, launch, project, nativeID, transcript, seedTranscript, fixture)
	captureCodexPostTurnWarning(t, ctx, rx, pane, launch, project, scratch)
	receipts := waitCodexHookEventReceipts(t, codexHookReceiptPath(codexHome), nativeID, 25*time.Second)
	sessionStarts := codexHookEventCount(receipts, "SessionStart")
	if sessionStarts == 0 {
		t.Log("Codex SessionStart evidence: no SessionStart hook subprocess receipt was observed; it is not claimed as passed and no hook was injected")
	}
	t.Logf("Codex second-turn hook evidence before topic linking: UserPromptSubmit=%d Stop=%d SessionStart=%d sanitized_receipts=%s",
		codexHookEventCount(receipts, "UserPromptSubmit"), codexHookEventCount(receipts, "Stop"), sessionStarts,
		codexHookReceiptSummary(codexHookReceiptPath(codexHome)))

	var hookConv store.Conversation
	var hookPane store.Pane
	bindingFailure := ""
	firstBindingFailure := ""
	deadline := time.Now().Add(25 * time.Second)
	for time.Now().Before(deadline) {
		var found bool
		hookConv, hookPane, found, err = readCodexNativeHookBindingErr(cfg.DBPath(), nativeID)
		switch {
		case err != nil:
			bindingFailure = fmt.Sprintf("native hook binding read failed: %v", err)
		case !found:
			bindingFailure = "native seed conversation or pane is not bound yet"
		case hookConv.Runtime != agents.Codex || hookConv.NativeID != nativeID:
			bindingFailure = fmt.Sprintf("native identity predicate failed: runtime=%q native_id_matches=%t", hookConv.Runtime, hookConv.NativeID == nativeID)
		case hookConv.Transcript != transcript || hookConv.CWD != project:
			bindingFailure = fmt.Sprintf("native transcript predicate failed: transcript_matches=%t cwd_matches=%t", hookConv.Transcript == transcript, hookConv.CWD == project)
		case hookPane.Source != store.SourceHook || hookPane.PID != pane.pid || hookPane.Session != pane.session || hookPane.Block != pane.block:
			bindingFailure = fmt.Sprintf("hook pane predicate failed: source=%q pid_matches=%t session_matches=%t block_matches=%t", hookPane.Source, hookPane.PID == pane.pid, hookPane.Session == pane.session, hookPane.Block == pane.block)
		case hookPane.State != "idle" && hookPane.State != "done":
			bindingFailure = fmt.Sprintf("pane state predicate failed: got %q (want idle or done)", hookPane.State)
		default:
			bindingFailure = ""
		}
		if firstBindingFailure == "" && bindingFailure != "" {
			firstBindingFailure = bindingFailure
		}
		if bindingFailure == "" {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if bindingFailure != "" {
		screen, _ = rx.Capture(ctx, pane.session, pane.block)
		t.Fatalf("Codex hook binding remained absent after the native second turn; first binding predicate failure: %s; native_id_matches=%t transcript_matches=%t seed_turn_preserved=%t second_turn_preserved=%t fixture_requests=%d; sanitized_receipts=%s; screen=%q",
			firstBindingFailure, hookConv.NativeID == nativeID, hookConv.Transcript == transcript,
			bytes.HasPrefix(turnTranscript, seedTranscript), bytes.Contains(turnTranscript, []byte(codexRecreateTurnMarker)), fixture.requests.Load(),
			codexHookReceiptSummary(codexHookReceiptPath(codexHome)), redactCodexPaths(screen, home, project))
	}
	proc, err = rx.Process(ctx, hookPane.Session, hookPane.Block)
	if err != nil || !proc.DirectExecutable(hookPane.PID, launch.Executable) || proc.Foreground.PID != hookPane.PID || proc.Foreground.CWD != project {
		t.Fatalf("initial Codex process is not the pinned direct Rex child: process=%+v pane=%+v err=%v", proc, hookPane, err)
	}
	screen, err = rx.Capture(ctx, hookPane.Session, hookPane.Block)
	if err != nil || !codexOfflineResumeReady(screen) {
		t.Fatalf("genuine Codex seed and distinct turn did not return to the exact replay-marker neutral composer: capture_err=%v screen=%q",
			err, redactCodexPaths(screen, home, project))
	}

	topic, autoLinked := waitCodexFixtureTopic(t, tg, 25*time.Second)
	if !autoLinked {
		t.Log("Codex second-turn evidence: no auto-linked topic appeared after checked UserPromptSubmit/Stop/spool receipts; opening its unique /agents card once")
		topic = openCodexFixturePaneTopic(t, tg, hookPane.ID, project)
	} else if len(startupTopics) == 0 {
		t.Log("Codex startup auto-topic evidence: no topic was present in the nonblocking startup snapshot; post-turn auto-link appeared separately")
	}
	creates := len(tg.Calls("createForumTopic"))
	if creates != 1 {
		t.Fatalf("fixture should establish exactly one original synthetic topic before /recreate, got %d create calls", creates)
	}
	if topics := liveCodexFixtureTopics(tg); len(topics) != 1 || topics[0] != topic {
		t.Fatalf("exact Codex seed should have one original live topic before /recreate: topic=%d live_topics=%v", topic, topics)
	}

	oldThread, oldConv, oldPane, err := readPiTopicBindingErr(cfg.DBPath(), topic)
	if err != nil {
		t.Fatalf("read the original topic's exact Codex seed binding: %v", err)
	}
	if oldThread.Status != store.ThreadLive || oldThread.MessageThreadID != topic || oldThread.CurrentConversationID != oldConv.ID ||
		oldConv.ID != hookConv.ID || oldConv.Runtime != agents.Codex || oldConv.NativeID != nativeID || oldConv.Transcript != transcript || oldConv.CWD != project ||
		oldPane.ID != hookPane.ID || oldPane.Source != store.SourceHook || oldPane.PID != pane.pid || oldPane.Session != pane.session || oldPane.Block != pane.block {
		t.Fatalf("original topic did not bind the exact native seed hook and same managed pane: thread=%+v conversation=%+v pane=%+v", oldThread, oldConv, oldPane)
	}
	beforeMessages := codexFixtureAnswerMessages(tg, topic)
	requestsBeforeRecreate := fixture.requests.Load()
	if requestsBeforeRecreate != turnRequests || requestsBeforeRecreate < 2 {
		t.Fatalf("fixture request count changed after the one settled native second turn and before /recreate: turn=%d before_recreate=%d", turnRequests, requestsBeforeRecreate)
	}
	preRecreateBlocks, err := rx.Blocks(ctx, oldPane.Session)
	if err != nil || len(preRecreateBlocks) != 1 || preRecreateBlocks[0].ID != oldPane.Block {
		t.Fatalf("refusing /recreate without the isolated Rex session's exact original block baseline: blocks=%+v err=%v", preRecreateBlocks, err)
	}
	recreateHookBaseline, err := readCodexHookReceipts(codexHookReceiptPath(codexHome))
	if err != nil {
		t.Fatalf("read sanitized Codex hook receipts before /recreate: %v", err)
	}
	preRecreateTranscript := inspectCodexFixtureTranscript(t, transcript, nativeID, project, codexFixturePrompt, codexRecreateTurnPrompt)
	if !bytes.HasPrefix(preRecreateTranscript, seedTranscript) || !bytes.HasPrefix(turnTranscript, seedTranscript) {
		t.Fatal("pre-recreate native transcript lost the exact seed history")
	}
	t.Logf("Codex native history bound in original topic %d: native_id=%s transcript_matches=%t pid=%d; seed and distinct second prompt each occur once; fixture requests=%d",
		topic, nativeID, oldConv.Transcript == transcript, oldPane.PID, requestsBeforeRecreate)

	tg.PushMessage(chatID, topic, ownerID, "/recreate")
	quitScreen, quitErr := waitForManagedCodexQuit(t, rx, oldPane, launch, project, 18*time.Second)
	if quitErr != nil {
		t.Fatalf("first Codex /quit evidence predicate failed: %v", quitErr)
	}
	lines := strings.Split(strings.TrimRight(quitScreen, "\r\n"), "\n")
	if len(lines) > 8 {
		lines = lines[len(lines)-8:]
	}
	t.Logf("daemon Codex /quit selector before Enter: %q", redactCodexPaths(strings.Join(lines, "\n"), home, project))

	eventually(t, 45*time.Second, "Codex to acknowledge exact resume in the original Telegram topic", func() bool {
		if rejected := botMessageContaining(tg, chatID, topic, "⛔ "); rejected != nil {
			evidence := captureCodexRecreateFailureEvidence(ctx, rx, cfg.DBPath(), codexHookReceiptPath(codexHome),
				launch, oldPane, oldConv.ID, preRecreateBlocks, recreateHookBaseline,
				nativeID, transcript, project, topic, home, scratch)
			if evidence.Classification == "native history and composer were restored, but no replacement hook receipt arrived before any new turn" &&
				evidence.ReplacementManagedProcess && evidence.NativeHistoryComposerReady {
				verifyCodexStatusWithoutModelTurn(t, ctx, rx,
					managedCodexPane{session: oldPane.Session, block: evidence.ReplacementBlock, pid: evidence.ReplacementProcessPID},
					launch, project, nativeID, transcript, fixture, tg, topic, codexHookReceiptPath(codexHome), recreateHookBaseline, true, home)
			}
			evidenceJSON, marshalErr := json.Marshal(evidence)
			if marshalErr != nil {
				t.Fatalf("managed Codex /recreate stopped: %s; replacement evidence marshal failed: %v; evidence=%+v", rejected.Text, marshalErr, evidence)
			}
			t.Fatalf("managed Codex /recreate stopped: %s; replacement evidence before any new turn: %s", rejected.Text, evidenceJSON)
		}
		return botMessageContaining(tg, chatID, topic, "Codex resumed the same session in a new tab") != nil
	})

	thread, conv, paneAfter, err := readPiTopicBindingErr(cfg.DBPath(), topic)
	if err != nil {
		t.Fatal(err)
	}
	if thread.ID != oldThread.ID || thread.Status != store.ThreadLive || thread.MessageThreadID != topic || thread.CurrentConversationID != oldConv.ID {
		t.Fatalf("/recreate changed the original topic binding: before=%+v after=%+v", oldThread, thread)
	}
	if conv.ID != oldConv.ID || conv.NativeID != nativeID || conv.Transcript != transcript || conv.CWD != project || conv.Runtime != agents.Codex {
		t.Fatalf("/recreate changed the exact native conversation: before=%+v after=%+v", oldConv, conv)
	}
	if paneAfter.PID <= 0 || paneAfter.PID == oldPane.PID || paneAfter.Session != oldPane.Session || paneAfter.Block == oldPane.Block || paneAfter.Source != store.SourceVerifiedStatus {
		t.Fatalf("resume did not bind a new status-verified PID and block in the same Rex session: before=%+v after=%+v", oldPane, paneAfter)
	}
	proc, err = rx.Process(ctx, paneAfter.Session, paneAfter.Block)
	if err != nil || !proc.DirectExecutable(paneAfter.PID, launch.Executable) || proc.Foreground.PID != paneAfter.PID || proc.Foreground.CWD != project {
		t.Fatalf("resumed Codex is not the exact direct managed child: process=%+v pane=%+v err=%v", proc, paneAfter, err)
	}
	oldProc, err := rx.Process(ctx, oldPane.Session, oldPane.Block)
	if err != nil || oldProc.LastExit == nil || oldProc.LastExit.Code != 0 || oldProc.Foreground.PID != 0 {
		t.Fatalf("original Codex process did not exit cleanly in its retained pane: process=%+v err=%v", oldProc, err)
	}
	composerReady := false
	var lastActiveScreen string
	var lastPaneReadErr error
	composerDeadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(composerDeadline) {
		checkCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		currentProc, processErr := rx.Process(checkCtx, paneAfter.Session, paneAfter.Block)
		if processErr == nil && currentProc.DirectExecutable(paneAfter.PID, launch.Executable) &&
			currentProc.Foreground.PID == paneAfter.PID && currentProc.Foreground.CWD == project {
			screen, captureErr := rx.Capture(checkCtx, paneAfter.Session, paneAfter.Block)
			if captureErr == nil {
				lastActiveScreen = screen
				if codexRecreateStatusComposerReady(screen, project) {
					composerReady = true
					cancel()
					break
				}
			} else {
				lastPaneReadErr = captureErr
			}
		} else if processErr != nil {
			lastPaneReadErr = processErr
		} else {
			lastPaneReadErr = fmt.Errorf("replacement PID, executable, or CWD changed")
		}
		cancel()
		time.Sleep(100 * time.Millisecond)
	}
	after := inspectCodexFixtureTranscript(t, conv.Transcript, nativeID, project, codexFixturePrompt, codexRecreateTurnPrompt)
	if !bytes.HasPrefix(after, preRecreateTranscript) {
		t.Errorf("Codex /recreate did not preserve the complete native transcript, including the seed and distinct second turn")
	}
	if got := fixture.requests.Load(); got != requestsBeforeRecreate {
		t.Errorf("/recreate replayed or resubmitted a fixture prompt: requests before=%d after=%d", requestsBeforeRecreate, got)
	}
	if got := codexFixtureAnswerMessages(tg, topic); got != beforeMessages {
		t.Errorf("/recreate replayed the native answer into the original topic: answer messages before=%d after=%d", beforeMessages, got)
	}
	if topics := tg.Topics(chatID); len(topics) != 1 || topics[0].ThreadID != topic || len(tg.Calls("createForumTopic")) != creates {
		t.Errorf("/recreate did not keep only the original Telegram topic %d: topics=%+v create_calls=%d", topic, topics, len(tg.Calls("createForumTopic")))
	}
	afterReceipts, receiptErr := readCodexHookReceipts(codexHookReceiptPath(codexHome))
	if receiptErr != nil {
		t.Errorf("read Codex hook receipts after /recreate: %v", receiptErr)
	} else if !codexHookReceiptsEqual(afterReceipts, recreateHookBaseline) {
		t.Errorf("/recreate produced a Codex hook receipt: before=%d after=%d", len(recreateHookBaseline), len(afterReceipts))
	}
	if composerReady {
		verifyCodexStatusWithoutModelTurn(t, ctx, rx, managedCodexPane{session: paneAfter.Session, block: paneAfter.Block, pid: paneAfter.PID},
			launch, project, nativeID, transcript, fixture, tg, topic, codexHookReceiptPath(codexHome), recreateHookBaseline, true, home)
	} else {
		t.Logf("resumed Codex did not reach the exact active empty/CWD/title composer; last active tail=%q pane_read_error=%s",
			boundedCodexFailureScreen(lastActiveScreen, home, project, scratch), boundedCodexDiagnosticError(lastPaneReadErr, home, project, scratch))
		t.Errorf("timed out after 20s waiting for resumed Codex's exact active empty/CWD/title composer")
	}
	t.Logf("real daemon recreated Codex in the original topic %d and native session %s with transcript unchanged and PID %d -> %d; fixture requests remained %d",
		topic, nativeID, oldPane.PID, paneAfter.PID, fixture.requests.Load())
}

func verifyCodexStatusWithoutModelTurn(t *testing.T, ctx context.Context, rx *rex.Client, pane managedCodexPane,
	launch codex.ManagedLaunch, project, nativeID, transcript string, fixture *codexResponsesFixture,
	tg *tgtest.Server, topic int64, hookReceiptPath string, noHookBaseline []codexHookReceipt, requireNoHookBaseline bool, home string) {
	t.Helper()
	if pane.session == "" || pane.block == "" || pane.pid <= 0 || !codexNativeUUID(nativeID) {
		t.Fatalf("refusing /status without an exact replacement pane and full native UUID: pane=%+v native_uuid=%t", pane, codexNativeUUID(nativeID))
	}

	beforeTranscript := inspectCodexFixtureTranscript(t, transcript, nativeID, project, codexFixturePrompt, codexRecreateTurnPrompt)
	beforeRequests := fixture.requests.Load()
	beforeMessages := codexFixtureAnswerMessages(tg, topic)
	beforeReceipts, err := readCodexHookReceipts(hookReceiptPath)
	if err != nil {
		t.Fatalf("read hook receipts before native /status: %v", err)
	}
	if requireNoHookBaseline && !codexHookReceiptsEqual(beforeReceipts, noHookBaseline) {
		t.Fatalf("no-hook checkpoint changed before native /status: baseline_receipts=%d current_receipts=%d", len(noHookBaseline), len(beforeReceipts))
	}

	readOwnedPane := func() (rex.Process, string, error) {
		checkCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		proc, processErr := rx.Process(checkCtx, pane.session, pane.block)
		if processErr != nil {
			return proc, "", processErr
		}
		if !proc.DirectExecutable(pane.pid, launch.Executable) || proc.Foreground.PID != pane.pid || proc.Foreground.CWD != project {
			return proc, "", fmt.Errorf("replacement PID, executable, or CWD changed")
		}
		screen, captureErr := rx.Capture(checkCtx, pane.session, pane.block)
		return proc, screen, captureErr
	}

	proc, beforeScreen, err := readOwnedPane()
	if err != nil || !codexRecreateStatusComposerReady(beforeScreen, project) {
		t.Fatalf("refusing native /status outside the exact replacement's neutral empty composer: process=%+v err=%v screen=%q",
			proc, err, redactCodexPaths(beforeScreen, home, project))
	}
	statusCtx, cancelStatus := context.WithTimeout(ctx, 2*time.Second)
	statuses, err := rx.ProgramStatus(statusCtx, pane.session, pane.block)
	cancelStatus()
	idle := false
	for _, status := range statuses {
		if status.Owner != nil && status.Owner.PID == pane.pid && status.State == "idle" {
			idle = true
			break
		}
	}
	if err != nil || !idle {
		t.Fatalf("refusing native /status because the exact resumed Codex process is not idle: statuses=%+v err=%v", statuses, err)
	}
	previousStatusCards := codexStatusSessionCount(beforeScreen, nativeID)
	if err := rx.Paste(ctx, pane.session, pane.block, "/status"); err != nil {
		t.Fatalf("native /status paste outcome is unknown; will not retry: %v", err)
	}

	var menuScreen string
	menuDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(menuDeadline) {
		proc, menuScreen, err = readOwnedPane()
		if err != nil {
			t.Fatalf("replacement changed before native /status menu selection: process=%+v err=%v screen=%q",
				proc, err, redactCodexPaths(menuScreen, home, project))
		}
		if codexStatusMenuSelected(menuScreen, project, beforeScreen) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !codexStatusMenuSelected(menuScreen, project, beforeScreen) || codexStatusSessionCount(menuScreen, nativeID) != previousStatusCards {
		t.Fatalf("refusing Enter without the exact selected /status menu on the same replacement pane: selected=%t status_cards_before=%d menu_screen=%q",
			codexStatusMenuSelected(menuScreen, project, beforeScreen), previousStatusCards, redactCodexPaths(menuScreen, home, project))
	}
	proc, menuScreen, err = readOwnedPane()
	if err != nil || !codexStatusMenuSelected(menuScreen, project, beforeScreen) {
		t.Fatalf("refusing the single /status Enter because the exact menu or replacement pane changed: process=%+v selected=%t err=%v screen=%q",
			proc, codexStatusMenuSelected(menuScreen, project, beforeScreen), err, redactCodexPaths(menuScreen, home, project))
	}
	if err := rx.SendKeys(ctx, pane.session, pane.block, "enter"); err != nil {
		t.Fatalf("native /status Enter outcome is unknown; will not retry: %v", err)
	}

	var statusScreen string
	statusDeadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(statusDeadline) {
		proc, statusScreen, err = readOwnedPane()
		if err != nil {
			t.Fatalf("replacement changed while capturing native /status: process=%+v err=%v screen=%q",
				proc, err, redactCodexPaths(statusScreen, home, project))
		}
		if codexStatusSessionCount(statusScreen, nativeID) > previousStatusCards {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if codexStatusSessionCount(statusScreen, nativeID) <= previousStatusCards {
		t.Fatalf("native /status did not emit a new full Session UUID card: expected=%s previous_cards=%d screen=%q",
			nativeID, previousStatusCards, redactCodexPaths(statusScreen, home, project))
	}
	time.Sleep(350 * time.Millisecond)
	proc, statusScreen, err = readOwnedPane()
	if err != nil || codexStatusSessionCount(statusScreen, nativeID) <= previousStatusCards {
		t.Fatalf("native /status card or exact replacement pane changed during the quiet check: process=%+v err=%v screen=%q",
			proc, err, redactCodexPaths(statusScreen, home, project))
	}
	afterTranscript := inspectCodexFixtureTranscript(t, transcript, nativeID, project, codexFixturePrompt, codexRecreateTurnPrompt)
	afterReceipts, err := readCodexHookReceipts(hookReceiptPath)
	if err != nil {
		t.Fatalf("read hook receipts after native /status: %v", err)
	}
	if !bytes.Equal(beforeTranscript, afterTranscript) {
		t.Fatal("native /status changed the fixture transcript; refusing to claim a no-model-turn result")
	}
	if got := fixture.requests.Load(); got != beforeRequests {
		t.Fatalf("native /status caused another fixture model request: before=%d after=%d", beforeRequests, got)
	}
	if got := codexFixtureAnswerMessages(tg, topic); got != beforeMessages {
		t.Fatalf("native /status caused another fixture answer message: before=%d after=%d", beforeMessages, got)
	}
	if !codexHookReceiptsEqual(beforeReceipts, afterReceipts) {
		t.Fatalf("native /status caused a hook receipt: before=%d after=%d", len(beforeReceipts), len(afterReceipts))
	}
	t.Logf("native /status evidence only: replacement_pid=%d selected_exact_menu=true new_full_session_uuid=%s exact_match=true transcript_unchanged=true fixture_requests=%d fixture_answer_messages=%d hook_receipts_unchanged=true; automatic restore remains a separate adoption result",
		pane.pid, nativeID, fixture.requests.Load(), codexFixtureAnswerMessages(tg, topic))
}

func codexStatusMenuSelected(screen, cwd, neutral string) bool {
	if !codexRecreateStatusComposerReady(neutral, cwd) {
		return false
	}
	neutralLines := strings.Split(strings.TrimRight(strings.ReplaceAll(neutral, "\r", ""), " \t\r\n"), "\n")
	footer := neutralLines[len(neutralLines)-3 : len(neutralLines)-1]
	expected := []string{"", "› /status", ""}
	expected = append(expected, footer...)
	lines := strings.Split(strings.TrimRight(strings.ReplaceAll(screen, "\r", ""), " \t\r\n"), "\n")
	if len(lines) < len(expected)+2 {
		return false
	}
	menuStart := len(lines) - len(expected) - 2
	if !codexStatusMenuRowsMatch(lines[menuStart], lines[menuStart+1]) {
		return false
	}
	for i, want := range expected {
		if lines[menuStart+2+i] != want {
			return false
		}
	}
	tailStart := len(lines) - 12
	if tailStart < 0 {
		tailStart = 0
	}
	tail := strings.Join(lines[tailStart:], "\n")
	lower := strings.ToLower(tail)
	return !strings.Contains(tail, "⚠") && !strings.Contains(lower, "warning") &&
		!strings.Contains(lower, "enter to select") && !strings.Contains(lower, "enter to confirm") &&
		!strings.Contains(lower, "esc to cancel") && !strings.Contains(lower, "permission needed")
}

func codexStatusMenuRowsMatch(status, statusline string) bool {
	const (
		statusCommand     = "› /status"
		statuslineCommand = "  /statusline"
		statusDescription = "show current session configuration and token usage"
		statuslineDesc    = "configure which items appear in the status line"
		descriptionColumn = 15
	)
	if !codexStatusMenuCommandPrefix(status, statusCommand) ||
		!codexStatusMenuCommandPrefix(statusline, statuslineCommand) ||
		strings.Join(strings.Fields(status), " ") != statusCommand+" "+statusDescription ||
		strings.Join(strings.Fields(statusline), " ") != "/statusline "+statuslineDesc {
		return false
	}
	statusColumn := strings.Index(status, "show")
	statuslineColumn := strings.Index(statusline, "configure")
	return statusColumn >= 0 && statuslineColumn >= 0 &&
		utf8.RuneCountInString(status[:statusColumn]) == descriptionColumn &&
		utf8.RuneCountInString(statusline[:statuslineColumn]) == descriptionColumn
}

func codexStatusMenuCommandPrefix(line, command string) bool {
	if !strings.HasPrefix(line, command) || len(line) == len(command) {
		return false
	}
	r, _ := utf8.DecodeRuneInString(line[len(command):])
	return unicode.IsSpace(r)
}

func codexStatusSessionCount(screen, nativeID string) int {
	count := 0
	for _, line := range strings.Split(strings.ReplaceAll(screen, "\r", ""), "\n") {
		label := strings.Index(line, "Session:")
		if label < 0 {
			continue
		}
		value := strings.TrimSpace(strings.TrimRight(strings.TrimSpace(line[label+len("Session:"):]), "│ "))
		if value == nativeID {
			count++
		}
	}
	return count
}

func codexNativeUUID(value string) bool {
	if len(value) != 36 {
		return false
	}
	for i, r := range value {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if r != '-' {
				return false
			}
			continue
		}
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')) {
			return false
		}
	}
	return true
}

func codexHookReceiptsEqual(a, b []codexHookReceipt) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

type codexHookReceiptCounts struct {
	SessionStart     int `json:"session_start"`
	UserPromptSubmit int `json:"user_prompt_submit"`
	Stop             int `json:"stop"`
}

type codexRecreateFailureEvidence struct {
	Classification string `json:"classification"`

	OriginalBlockStillPresent bool   `json:"original_block_still_present"`
	ReplacementBlockCount     int    `json:"replacement_block_count"`
	ReplacementBlock          string `json:"replacement_block,omitempty"`
	ReplacementWindow         string `json:"replacement_window,omitempty"`
	ReplacementBlockUnique    bool   `json:"replacement_block_unique"`
	ReplacementWindowDistinct bool   `json:"replacement_window_distinct"`
	ReplacementProcessPID     int    `json:"replacement_process_pid,omitempty"`
	ReplacementProcessRead    bool   `json:"replacement_process_read"`
	ReplacementLastExit       bool   `json:"replacement_last_exit"`
	ReplacementLastExitCode   int    `json:"replacement_last_exit_code,omitempty"`
	ReplacementDirectCodex    bool   `json:"replacement_direct_codex"`
	ReplacementPIDIsNew       bool   `json:"replacement_pid_is_new"`
	ReplacementCWDMatches     bool   `json:"replacement_cwd_matches"`
	ReplacementManagedProcess bool   `json:"replacement_managed_process"`
	ProcessError              string `json:"process_error,omitempty"`
	ScreenCaptured            bool   `json:"screen_captured"`
	ScreenError               string `json:"screen_error,omitempty"`
	FinalScreen               string `json:"final_screen,omitempty"`

	NativeHistoryComposerReady bool `json:"native_history_composer_ready"`
	EmptyComposerReady         bool `json:"empty_composer_ready"`
	SeedAnswerVisible          bool `json:"seed_answer_visible"`
	SignInPrompt               bool `json:"sign_in_prompt"`
	HookTrustMenu              bool `json:"hook_trust_menu"`
	ExistingModelMenu          bool `json:"existing_model_menu"`
	StartupGuardVisible        bool `json:"startup_guard_visible"`

	NativeConversationFound          bool   `json:"native_conversation_found"`
	NativeConversationMatches        bool   `json:"native_conversation_matches"`
	NativePaneBound                  bool   `json:"native_pane_bound"`
	NativePaneSourceHook             bool   `json:"native_pane_source_hook"`
	NativePaneSessionMatches         bool   `json:"native_pane_session_matches"`
	NativePaneBlockMatches           bool   `json:"native_pane_block_matches"`
	NativePanePIDMatches             bool   `json:"native_pane_pid_matches"`
	NativeReplacementBindingComplete bool   `json:"native_replacement_binding_complete"`
	NativeStoreError                 string `json:"native_store_error,omitempty"`
	OriginalTopicBindingUnchanged    bool   `json:"original_topic_binding_unchanged"`
	OriginalTopicPaneUnchanged       bool   `json:"original_topic_pane_unchanged"`
	TopicStatus                      string `json:"topic_status,omitempty"`
	TopicStoreError                  string `json:"topic_store_error,omitempty"`

	HookReceiptsCapturedBeforeNewTurn bool                   `json:"hook_receipts_captured_before_new_turn"`
	NoNewTurnInjected                 bool                   `json:"no_new_turn_injected"`
	HookReceiptBaseline               codexHookReceiptCounts `json:"hook_receipt_baseline"`
	HookReceiptSnapshot               codexHookReceiptCounts `json:"hook_receipt_snapshot"`
	ReplacementHookReceiptDelta       codexHookReceiptCounts `json:"replacement_hook_receipt_delta"`
	ReplacementHookReceiptObserved    bool                   `json:"replacement_hook_receipt_observed"`
	HookReceiptSummary                string                 `json:"hook_receipt_summary,omitempty"`
	HookReceiptError                  string                 `json:"hook_receipt_error,omitempty"`
}

func captureCodexRecreateFailureEvidence(ctx context.Context, rx *rex.Client, db, hookReceiptPath string,
	launch codex.ManagedLaunch, oldPane store.Pane, oldConversationID int64, preRecreateBlocks []rex.Block,
	hookBaseline []codexHookReceipt, nativeID, transcript, project string, topic int64, home, scratch string) codexRecreateFailureEvidence {
	evidence := codexRecreateFailureEvidence{
		HookReceiptsCapturedBeforeNewTurn: true,
		NoNewTurnInjected:                 true,
		HookReceiptBaseline:               codexReceiptCounts(hookBaseline),
	}

	checkCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	preExisting := make(map[string]bool, len(preRecreateBlocks))
	oldWindow := ""
	for _, block := range preRecreateBlocks {
		preExisting[block.ID] = true
		if block.ID == oldPane.Block {
			oldWindow = block.WindowID
		}
	}
	blocks, err := rx.Blocks(checkCtx, oldPane.Session)
	if err != nil {
		evidence.ProcessError = boundedCodexDiagnosticError(err, home, scratch)
	} else {
		var replacements []rex.Block
		for _, block := range blocks {
			if block.ID == oldPane.Block {
				evidence.OriginalBlockStillPresent = true
			}
			if !preExisting[block.ID] {
				replacements = append(replacements, block)
			}
		}
		evidence.ReplacementBlockCount = len(replacements)
		evidence.ReplacementBlockUnique = len(replacements) == 1
		if evidence.ReplacementBlockUnique {
			block := replacements[0]
			evidence.ReplacementBlock = block.ID
			evidence.ReplacementWindow = block.WindowID
			evidence.ReplacementWindowDistinct = oldWindow != "" && block.WindowID != "" && oldWindow != block.WindowID
			proc, processErr := rx.Process(checkCtx, oldPane.Session, block.ID)
			if processErr != nil {
				evidence.ProcessError = boundedCodexDiagnosticError(processErr, home, scratch)
			} else {
				evidence.ReplacementProcessRead = true
				evidence.ReplacementProcessPID = proc.Foreground.PID
				evidence.ReplacementDirectCodex = proc.DirectExecutable(proc.Foreground.PID, launch.Executable)
				evidence.ReplacementPIDIsNew = proc.Foreground.PID > 0 && proc.Foreground.PID != oldPane.PID
				evidence.ReplacementCWDMatches = proc.Foreground.CWD == project
				evidence.ReplacementManagedProcess = evidence.ReplacementDirectCodex && evidence.ReplacementPIDIsNew && evidence.ReplacementCWDMatches
				if proc.LastExit != nil {
					evidence.ReplacementLastExit = true
					evidence.ReplacementLastExitCode = proc.LastExit.Code
				}
			}
			screen, captureErr := rx.Capture(checkCtx, oldPane.Session, block.ID)
			if captureErr != nil {
				evidence.ScreenError = boundedCodexDiagnosticError(captureErr, home, scratch)
			} else {
				evidence.ScreenCaptured = true
				evidence.FinalScreen = boundedCodexFailureScreen(screen, home, scratch)
				evidence.NativeHistoryComposerReady = codexOfflineResumeReady(screen)
				evidence.EmptyComposerReady = codexEmptyComposerReady(screen)
				evidence.SeedAnswerVisible = strings.Contains(screen, codexFixtureAnswer)
				lower := strings.ToLower(screen)
				evidence.SignInPrompt = strings.Contains(lower, "sign in") || strings.Contains(lower, "sign-in") ||
					strings.Contains(lower, "log in") || strings.Contains(lower, "authentication")
				evidence.HookTrustMenu = codexHookReviewReady(screen)
				evidence.ExistingModelMenu = codexExistingModelMenuReady(screen)
				evidence.StartupGuardVisible = strings.Contains(screen, "⚠") || strings.Contains(lower, "warning") ||
					strings.Contains(lower, "permission needed") || strings.Contains(lower, "approval required") || codexQuitScreenHasAlert(lower)
			}
		}
	}

	conv, pane, paneFound, storeErr := readCodexNativeHookBindingErr(db, nativeID)
	evidence.NativeConversationFound = conv.ID != 0
	evidence.NativeConversationMatches = evidence.NativeConversationFound && conv.Runtime == agents.Codex &&
		conv.NativeID == nativeID && conv.Transcript == transcript && conv.CWD == project
	evidence.NativePaneBound = paneFound
	if paneFound {
		evidence.NativePaneSourceHook = pane.Source == store.SourceHook
		evidence.NativePaneSessionMatches = pane.Session == oldPane.Session
		evidence.NativePaneBlockMatches = pane.Block != "" && pane.Block == evidence.ReplacementBlock
		evidence.NativePanePIDMatches = pane.PID > 0 && pane.PID == evidence.ReplacementProcessPID
	}
	evidence.NativeReplacementBindingComplete = evidence.NativeConversationMatches && evidence.NativePaneBound &&
		evidence.NativePaneSourceHook && evidence.NativePaneSessionMatches && evidence.NativePaneBlockMatches && evidence.NativePanePIDMatches
	if storeErr != nil {
		evidence.NativeStoreError = boundedCodexDiagnosticError(storeErr, home, scratch)
	}

	thread, topicConv, topicPane, topicErr := readPiTopicBindingErr(db, topic)
	if topicErr != nil {
		evidence.TopicStoreError = boundedCodexDiagnosticError(topicErr, home, scratch)
	} else {
		evidence.TopicStatus = thread.Status
		evidence.OriginalTopicBindingUnchanged = thread.CurrentConversationID == oldConversationID && topicConv.ID == oldConversationID
		evidence.OriginalTopicPaneUnchanged = topicPane.ID == oldPane.ID && topicPane.Session == oldPane.Session &&
			topicPane.Block == oldPane.Block && topicPane.PID == oldPane.PID
	}

	finalReceipts, receiptErr := readCodexHookReceipts(hookReceiptPath)
	if receiptErr != nil {
		evidence.HookReceiptError = boundedCodexDiagnosticError(receiptErr, home, scratch)
	} else {
		evidence.HookReceiptSnapshot = codexReceiptCounts(finalReceipts)
		evidence.ReplacementHookReceiptDelta = codexReceiptCountDelta(evidence.HookReceiptSnapshot, evidence.HookReceiptBaseline)
		evidence.ReplacementHookReceiptObserved = evidence.ReplacementHookReceiptDelta.SessionStart > 0 ||
			evidence.ReplacementHookReceiptDelta.UserPromptSubmit > 0 || evidence.ReplacementHookReceiptDelta.Stop > 0
		evidence.HookReceiptSummary = boundedCodexDiagnosticText(codexHookReceiptSummary(hookReceiptPath), 1200)
	}

	switch {
	case !evidence.ReplacementBlockUnique:
		evidence.Classification = "replacement block was not uniquely identified in the isolated Rex session"
	case evidence.SignInPrompt:
		evidence.Classification = "cold resume startup reached a sign-in or authentication screen"
	case evidence.HookTrustMenu || evidence.ExistingModelMenu:
		evidence.Classification = "cold resume startup stopped at a Codex startup menu"
	case evidence.StartupGuardVisible:
		evidence.Classification = "cold resume startup stopped at a visible warning or permission guard"
	case evidence.NativeHistoryComposerReady && !evidence.ReplacementHookReceiptObserved:
		evidence.Classification = "native history and composer were restored, but no replacement hook receipt arrived before any new turn"
	case !evidence.NativeHistoryComposerReady:
		evidence.Classification = "cold resume startup did not reach the verified native-history composer"
	case evidence.NativeReplacementBindingComplete:
		evidence.Classification = "native history, replacement hooks, and store binding were observed; another adoption predicate prevented confirmation"
	default:
		evidence.Classification = "native history and replacement hook evidence were incomplete; inspect the captured binding and provenance predicates"
	}
	return evidence
}

func codexReceiptCounts(receipts []codexHookReceipt) codexHookReceiptCounts {
	return codexHookReceiptCounts{
		SessionStart:     codexHookEventCount(receipts, "SessionStart"),
		UserPromptSubmit: codexHookEventCount(receipts, "UserPromptSubmit"),
		Stop:             codexHookEventCount(receipts, "Stop"),
	}
}

func codexReceiptCountDelta(current, baseline codexHookReceiptCounts) codexHookReceiptCounts {
	return codexHookReceiptCounts{
		SessionStart:     max(current.SessionStart-baseline.SessionStart, 0),
		UserPromptSubmit: max(current.UserPromptSubmit-baseline.UserPromptSubmit, 0),
		Stop:             max(current.Stop-baseline.Stop, 0),
	}
}

func boundedCodexFailureScreen(screen string, paths ...string) string {
	screen = strings.ReplaceAll(screen, "\r", "")
	lines := strings.Split(strings.TrimSpace(screen), "\n")
	if len(lines) > 20 {
		lines = lines[len(lines)-20:]
	}
	screen = redactCodexPaths(strings.Join(lines, "\n"), paths...)
	var clean strings.Builder
	for _, r := range screen {
		if r == '\n' || r == '\t' || !unicode.IsControl(r) {
			clean.WriteRune(r)
		}
	}
	return boundedCodexDiagnosticText(strings.TrimSpace(clean.String()), 2400)
}

func boundedCodexDiagnosticText(text string, maxRunes int) string {
	runes := []rune(strings.TrimSpace(text))
	if len(runes) > maxRunes {
		return "…" + string(runes[len(runes)-maxRunes:])
	}
	return string(runes)
}

func boundedCodexDiagnosticError(err error, paths ...string) string {
	if err == nil {
		return ""
	}
	return boundedCodexDiagnosticText(redactCodexPaths(err.Error(), paths...), 300)
}

func captureCodexPostTurnWarning(t *testing.T, ctx context.Context, rx *rex.Client, pane managedCodexPane,
	launch codex.ManagedLaunch, project, scratch string) {
	t.Helper()
	readOwnedScreen := func() (rex.Process, string, error, error) {
		checkCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		proc, processErr := rx.Process(checkCtx, pane.session, pane.block)
		screen, captureErr := rx.Capture(checkCtx, pane.session, pane.block)
		if processErr == nil && (!proc.DirectExecutable(pane.pid, launch.Executable) || proc.Foreground.PID != pane.pid || proc.Foreground.CWD != project) {
			return proc, screen, fmt.Errorf("managed Codex PID, executable, or CWD changed"), captureErr
		}
		return proc, screen, processErr, captureErr
	}

	proc, screen, processErr, captureErr := readOwnedScreen()
	if processErr != nil || captureErr != nil {
		t.Fatalf("refusing post-turn Codex warning inspection outside the exact managed pane: process=%+v process_err=%v capture_err=%v screen=%q",
			proc, processErr, captureErr, redactCodexPaths(screen, scratch))
	}
	warning := strings.Contains(screen, "⚠") || strings.Contains(strings.ToLower(screen), "warning")
	if !warning {
		return
	}
	if !strings.Contains(screen, "⚠ 1 warning") || !strings.Contains(strings.ToLower(screen), "f2 to view") {
		t.Fatalf("unexpected Codex warning footer at the post-turn checkpoint; refusing to send a key to an unverified warning: screen=%q",
			redactCodexPaths(screen, scratch))
	}

	// Recheck ownership and the exact single-warning footer immediately before
	// opening its diagnostic. F2 only opens the detail view; this test never
	// dismisses or otherwise handles the warning.
	proc, before, processErr, captureErr := readOwnedScreen()
	if processErr != nil || captureErr != nil || !strings.Contains(before, "⚠ 1 warning") || !strings.Contains(strings.ToLower(before), "f2 to view") {
		t.Fatalf("refusing F2 because the exact post-turn warning or managed pane changed: process=%+v process_err=%v capture_err=%v screen=%q",
			proc, processErr, captureErr, redactCodexPaths(before, scratch))
	}
	if err := rx.SendKeys(ctx, pane.session, pane.block, "F2"); err != nil {
		t.Fatalf("Codex F2 diagnostic key outcome is unknown; will not retry: %v; warning_footer=%q",
			err, redactCodexPaths(before, scratch))
	}

	deadline := time.Now().Add(2 * time.Second)
	var diagnostic string
	for time.Now().Before(deadline) {
		proc, diagnostic, processErr, captureErr = readOwnedScreen()
		if processErr != nil || captureErr != nil {
			t.Fatalf("Codex process changed while capturing its F2 warning diagnostic: process=%+v process_err=%v capture_err=%v screen=%q",
				proc, processErr, captureErr, redactCodexPaths(diagnostic, scratch))
		}
		if diagnostic != before {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("Codex reported a warning after the native second turn; the test stopped before /recreate. F2 diagnostic (source/details as reported)=%q; original footer=%q",
		redactCodexPaths(diagnostic, scratch), redactCodexPaths(before, scratch))
}

func submitCodexRecreateTurn(t *testing.T, ctx context.Context, rx *rex.Client, pane managedCodexPane, launch codex.ManagedLaunch,
	project, nativeID, transcript string, seedTranscript []byte, fixture *codexResponsesFixture) ([]byte, int32) {
	t.Helper()
	if got := fixture.requests.Load(); got != 1 || !fixture.promptAccepted.Load() {
		t.Fatalf("refusing the distinct Codex turn because the local fixture is not at its exact seed baseline: requests=%d accepted=%t", got, fixture.promptAccepted.Load())
	}
	seedNow := inspectCodexFixtureTranscript(t, transcript, nativeID, project, codexFixturePrompt)
	if !bytes.Equal(seedNow, seedTranscript) {
		t.Fatal("refusing the distinct Codex turn because the verified native seed transcript changed before input")
	}
	guard := func(requireMarker bool) string {
		checkCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		process, processErr := rx.Process(checkCtx, pane.session, pane.block)
		screen, captureErr := rx.Capture(checkCtx, pane.session, pane.block)
		if processErr != nil || !process.DirectExecutable(pane.pid, launch.Executable) || process.Foreground.PID != pane.pid || process.Foreground.CWD != project {
			return fmt.Sprintf("the exact direct Codex foreground changed: process=%+v err=%v", process, processErr)
		}
		if captureErr != nil {
			return fmt.Sprintf("the exact Codex pane capture failed: %v", captureErr)
		}
		if requireMarker {
			if !strings.Contains(screen, codexRecreateTurnMarker) {
				return "the pasted second-turn marker is not visible"
			}
		} else {
			if !codexOfflineResumeReady(screen) {
				return "the resumed seed is not at its exact replay-marker neutral composer"
			}
			if strings.Contains(screen, codexRecreateTurnMarker) {
				return "the distinct test prompt is already visible before this single paste"
			}
			statuses, statusErr := rx.ProgramStatus(checkCtx, pane.session, pane.block)
			if statusErr != nil {
				return fmt.Sprintf("the exact Codex program status is unavailable: %v", statusErr)
			}
			idle := false
			for _, status := range statuses {
				if status.Owner != nil && status.Owner.PID == pane.pid && status.State == "idle" {
					idle = true
					break
				}
			}
			if !idle {
				return "the exact resumed Codex process is not idle at its composer"
			}
		}
		return ""
	}
	if reason := guard(false); reason != "" {
		t.Fatalf("refusing to paste the distinct Codex turn because target stability was not proven: %s; no second-turn prompt was pasted", reason)
	}
	if err := rx.Paste(ctx, pane.session, pane.block, codexRecreateTurnPrompt); err != nil {
		t.Fatalf("distinct Codex turn paste outcome is unknown; will not retry: %v", err)
	}
	pasteDeadline := time.Now().Add(2 * time.Second)
	for {
		if reason := guard(true); reason == "" {
			break
		}
		if !time.Now().Before(pasteDeadline) {
			t.Fatalf("distinct Codex turn was pasted but not submitted because the exact prompt marker or pinned pane was not verified; no Enter sent: %s",
				guard(true))
		}
		time.Sleep(25 * time.Millisecond)
	}
	if reason := guard(true); reason != "" {
		t.Fatalf("distinct Codex turn was pasted but not submitted because the target recheck failed; no Enter sent: %s", reason)
	}
	if err := rx.SendKeys(ctx, pane.session, pane.block, "enter"); err != nil {
		t.Fatalf("distinct Codex turn Enter outcome is unknown; will not retry: %v", err)
	}
	eventually(t, 35*time.Second, "the distinct localhost fixture turn and the same Codex PID at its neutral composer", func() bool {
		if fixture.requests.Load() < 2 {
			return false
		}
		checkCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		process, processErr := rx.Process(checkCtx, pane.session, pane.block)
		screen, captureErr := rx.Capture(checkCtx, pane.session, pane.block)
		if processErr != nil || !process.DirectExecutable(pane.pid, launch.Executable) || process.Foreground.PID != pane.pid || process.Foreground.CWD != project {
			t.Fatalf("Codex target changed while completing the one local second turn: process=%+v err=%v", process, processErr)
		}
		return captureErr == nil && codexOfflineResumeReady(screen)
	})
	turnTranscript := inspectCodexFixtureTranscript(t, transcript, nativeID, project, codexFixturePrompt, codexRecreateTurnPrompt)
	if !bytes.HasPrefix(turnTranscript, seedTranscript) || len(turnTranscript) <= len(seedTranscript) {
		t.Fatal("same native Codex transcript did not append the one distinct turn after the verified seed history")
	}
	turnRequests := fixture.requests.Load()
	if turnRequests < 2 {
		t.Fatalf("distinct native turn did not produce another accepted local fixture request: got %d, seed request count was 1", turnRequests)
	}
	time.Sleep(300 * time.Millisecond)
	if got := fixture.requests.Load(); got != turnRequests {
		t.Fatalf("fixture request count changed after the native second turn settled: settled=%d after_quiet_window=%d", turnRequests, got)
	}
	t.Logf("Codex native transcript gained exactly the distinct second prompt after its seed: seed_turns=1 second_turns=1 settled_fixture_requests=%d", turnRequests)
	return turnTranscript, turnRequests
}

type managedCodexPane struct {
	session string
	block   string
	pid     int
}

func waitManagedCodexPane(t *testing.T, rx *rex.Client, launch codex.ManagedLaunch, project string, timeout time.Duration, screenReady func(string) bool, screenDescription string) managedCodexPane {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var sessionCount, blockCount int
	var last rex.Process
	var lastScreen, lastCaptureErr string
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		sessions, err := rx.Sessions(ctx)
		cancel()
		if err == nil {
			sessionCount = len(sessions)
			if len(sessions) == 1 {
				ctx, cancel = context.WithTimeout(context.Background(), 2*time.Second)
				blocks, blockErr := rx.Blocks(ctx, sessions[0].ID)
				cancel()
				if blockErr == nil {
					blockCount = len(blocks)
					if len(blocks) == 1 {
						ctx, cancel = context.WithTimeout(context.Background(), 2*time.Second)
						last, err = rx.Process(ctx, sessions[0].ID, blocks[0].ID)
						cancel()
						if err == nil && last.Foreground.PID > 0 && last.DirectExecutable(last.Foreground.PID, launch.Executable) && last.Foreground.CWD == project {
							ctx, cancel = context.WithTimeout(context.Background(), 2*time.Second)
							screen, captureErr := rx.Capture(ctx, sessions[0].ID, blocks[0].ID)
							cancel()
							if captureErr == nil {
								lastScreen, lastCaptureErr = screen, "none"
							} else {
								lastCaptureErr = captureErr.Error()
							}
							if captureErr == nil && screenReady(screen) {
								return managedCodexPane{session: sessions[0].ID, block: blocks[0].ID, pid: last.Foreground.PID}
							}
						}
					}
				}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("first managed Codex pane predicate failed: want one exact direct Codex child at %s; sessions=%d blocks=%d foreground_pid=%d executable_matches=%t cwd_matches_project=%t screen=%q capture_error=%s",
		screenDescription, sessionCount, blockCount, last.Foreground.PID, last.DirectExecutable(last.Foreground.PID, launch.Executable),
		last.Foreground.CWD == project, redactCodexPaths(lastScreen, project), safeError(lastCaptureErr))
	return managedCodexPane{}
}

func codexHookReviewReady(screen string) bool {
	for _, want := range []string{
		"Hooks need review", "4 hooks are new or changed.",
		"Hooks can run outside the sandbox after you trust them.",
		"› 1. Review hooks", "2. Trust all and continue",
		"3. Continue without trusting (hooks won't run)", "enter confirm · esc skip",
	} {
		if !strings.Contains(screen, want) {
			return false
		}
	}
	return true
}

func codexExistingModelMenuReady(screen string) bool {
	lines := strings.Split(strings.ReplaceAll(screen, "\r", ""), "\n")
	start, titleCount := -1, 0
	for i, line := range lines {
		if strings.TrimSpace(line) == codexModelMenuTitle {
			start, titleCount = i, titleCount+1
		}
	}
	if titleCount != 1 {
		return false
	}
	var choices []string
	var cursors []bool
	footerCount := 0
	for _, line := range lines[start+1:] {
		line = strings.TrimSpace(line)
		if line == codexModelMenuFooter {
			footerCount++
			break
		}
		if choice, cursor, ok := codexStartupChoice(line); ok {
			choices = append(choices, choice)
			cursors = append(cursors, cursor)
		}
	}
	return footerCount == 1 && len(choices) == 2 &&
		choices[0] == codexTryNewModel && cursors[0] &&
		choices[1] == codexUseExistingModel && !cursors[1]
}

func codexStartupChoice(line string) (string, bool, bool) {
	if strings.HasPrefix(line, "› ") {
		return strings.TrimSpace(strings.TrimPrefix(line, "› ")), true, true
	}
	if len(line) >= 3 && line[0] >= '0' && line[0] <= '9' && line[1] == '.' && line[2] == ' ' {
		return line, false, true
	}
	return "", false, false
}

func codexPostTrustReady(screen string) bool {
	return codexEmptyComposerReady(screen) || codexExistingModelMenuReady(screen)
}

func verifyManagedCodexPaneScreen(t *testing.T, rx *rex.Client, pane managedCodexPane, launch codex.ManagedLaunch, project, home string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	proc, processErr := rx.Process(ctx, pane.session, pane.block)
	screen, captureErr := rx.Capture(ctx, pane.session, pane.block)
	if processErr != nil || !proc.DirectExecutable(pane.pid, launch.Executable) || proc.Foreground.PID != pane.pid || proc.Foreground.CWD != project || captureErr != nil {
		t.Fatalf("refusing a Codex startup action outside the exact managed scratch pane: process=%+v process_err=%v capture_err=%v screen=%q",
			proc, processErr, captureErr, redactCodexPaths(screen, home, project))
	}
	return screen
}

func approveCodexExistingModel(t *testing.T, rx *rex.Client, tg *tgtest.Server, pane managedCodexPane, launch codex.ManagedLaunch, project, home string) {
	t.Helper()
	if screen := verifyManagedCodexPaneScreen(t, rx, pane, launch, project, home); !codexExistingModelMenuReady(screen) {
		t.Fatalf("refusing the existing-model startup choice without the exact native two-choice menu: screen=%q", redactCodexPaths(screen, home, project))
	}
	var question *tgtest.Message
	eventually(t, 5*time.Second, "the daemon's exact Codex existing-model startup question", func() bool {
		question = botMessageContaining(tg, chatID, 0, codexModelMenuTitle)
		return question != nil
	})
	if question.Markup == nil || len(question.Markup.InlineKeyboard) != 2 ||
		len(question.Markup.InlineKeyboard[0]) != 1 || question.Markup.InlineKeyboard[0][0].Text != codexTryNewModel || question.Markup.InlineKeyboard[0][0].CallbackData == "" ||
		len(question.Markup.InlineKeyboard[1]) != 1 || question.Markup.InlineKeyboard[1][0].Text != codexUseExistingModel || question.Markup.InlineKeyboard[1][0].CallbackData == "" {
		t.Fatalf("Codex existing-model question did not forward the exact two native choices: message=%+v", question)
	}
	callback := question.Markup.InlineKeyboard[1][0].CallbackData
	if screen := verifyManagedCodexPaneScreen(t, rx, pane, launch, project, home); !codexExistingModelMenuReady(screen) {
		t.Fatalf("refusing the existing-model startup callback after the native menu changed: screen=%q", redactCodexPaths(screen, home, project))
	}
	tg.PushCallback(chatID, 0, ownerID, question.ID, callback)
	eventually(t, 5*time.Second, "Codex to acknowledge the exact existing-model startup choice", func() bool {
		current := botMessageContaining(tg, chatID, 0, codexModelMenuTitle)
		return current != nil && strings.Contains(current.Text, "✅ Answered: "+codexUseExistingModel) && current.Markup == nil
	})
}

func approveCodexFixtureHooks(t *testing.T, rx *rex.Client, tg *tgtest.Server, pane managedCodexPane, launch codex.ManagedLaunch,
	project, hooksPath, installerBinary, home, codexHome string) {
	t.Helper()
	verifyCodexFixtureHooks(t, hooksPath, installerBinary, home, codexHome, project)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	proc, processErr := rx.Process(ctx, pane.session, pane.block)
	screen, captureErr := rx.Capture(ctx, pane.session, pane.block)
	cancel()
	if processErr != nil || !proc.DirectExecutable(pane.pid, launch.Executable) || proc.Foreground.PID != pane.pid || proc.Foreground.CWD != project ||
		captureErr != nil || !codexHookReviewReady(screen) {
		t.Fatalf("refusing to trust hooks without the exact managed Codex review screen and foreground PID: process=%+v process_err=%v capture_err=%v screen=%q",
			proc, processErr, captureErr, redactCodexPaths(screen, home, project))
	}

	var review *tgtest.Message
	eventually(t, 5*time.Second, "the daemon's exact Codex hook-review question", func() bool {
		review = botMessageContaining(tg, chatID, 0, "Hooks need review")
		return review != nil
	})
	if !strings.Contains(review.Text, "4 hooks are new or changed.") || !strings.Contains(review.Text, "Hooks can run outside the sandbox after you trust them.") ||
		review.Markup == nil || len(review.Markup.InlineKeyboard) != 3 {
		t.Fatalf("Codex hook-review question did not match the verified fixture screen: message=%+v", review)
	}
	wantButtons := []string{"1. Review hooks", "2. Trust all and continue", "3. Continue without trusting (hooks won't run)"}
	var trustCallback string
	for i, row := range review.Markup.InlineKeyboard {
		if len(row) != 1 || row[0].Text != wantButtons[i] || row[0].CallbackData == "" {
			t.Fatalf("Codex hook-review choices differ from the verified fixture UI: row=%d got=%+v want=%q", i, row, wantButtons[i])
		}
		if i == 1 {
			trustCallback = row[0].CallbackData
		}
	}

	// The test's explicit opt-in and exact hook-file checks scope this UI action
	// to the four fixture-owned commands. The daemon rechecks this same pane
	// and screen before it sends the selected answer to Codex.
	verifyCodexFixtureHooks(t, hooksPath, installerBinary, home, codexHome, project)
	ctx, cancel = context.WithTimeout(context.Background(), 2*time.Second)
	proc, processErr = rx.Process(ctx, pane.session, pane.block)
	screen, captureErr = rx.Capture(ctx, pane.session, pane.block)
	cancel()
	if processErr != nil || !proc.DirectExecutable(pane.pid, launch.Executable) || proc.Foreground.PID != pane.pid || proc.Foreground.CWD != project ||
		captureErr != nil || !codexHookReviewReady(screen) {
		t.Fatalf("refusing to select hook trust after the verified pane or review UI changed: process=%+v process_err=%v capture_err=%v screen=%q",
			proc, processErr, captureErr, redactCodexPaths(screen, home, project))
	}
	tg.PushCallback(chatID, 0, ownerID, review.ID, trustCallback)
	eventually(t, 5*time.Second, "Codex to acknowledge the fixture-owned hook trust choice", func() bool {
		current := botMessageContaining(tg, chatID, 0, "Hooks need review")
		return current != nil && strings.Contains(current.Text, "✅ Answered: 2. Trust all and continue") && current.Markup == nil
	})
}

func TestCodexRecreateStatusComposerReadyRequiresExactWrappedTitle(t *testing.T) {
	const cwd = "/tmp/project"
	valid := "› Ask Codex to do anything\n\n  GPT-5.5 default · " + cwd + " · rex-tg-codex-\n  " + codexRecreateStatusTitleSuffix + "\n  ← for agents · ? for shortcuts"
	if !codexRecreateStatusComposerReady(valid, cwd) {
		t.Fatalf("rejected the exact CWD and allowlisted wrapped-title composer: %q", valid)
	}
	for name, screen := range map[string]string{
		"wrong CWD":                  strings.Replace(valid, cwd, "/tmp/other", 1),
		"unallowlisted title suffix": strings.Replace(valid, codexRecreateStatusTitleSuffix, "unrelated title", 1),
		"unwrapped title":            strings.Replace(valid, "\n  "+codexRecreateStatusTitleSuffix, " "+codexRecreateStatusTitleSuffix, 1),
		"invalid title fragment":     strings.Replace(valid, "rex-tg-codex-", "rex-tg-codex-#", 1),
	} {
		if codexRecreateStatusComposerReady(screen, cwd) {
			t.Errorf("accepted %s: %q", name, screen)
		}
	}
}

func TestCodexEmptyComposerReadyMultilineFixture(t *testing.T) {
	screen := "Codex\n› Ask Codex to do anything\n\n  project · default · /tmp/project\n  ← for agents · ? for shortcuts\n \t\r\n"
	if !codexEmptyComposerReady(screen) {
		t.Fatalf("valid multiline Codex composer fixture was rejected: %q", screen)
	}
}

func TestCodexQuitScreenMatchesObservedSelectedComposer(t *testing.T) {
	const cwd = "/tmp/project"
	observed := "Worked for <1s • 09:27\n\n› /quit  exit Codex\n\n› /quit\n\n  GPT-5.5 default · " + cwd +
		" · rex-tg-codex-\n  recreate-second-turn. Reply with exactly rex-c…"
	legacy := "Worked for <1s • 09:27\n\n› /quit  exit Codex\n\n› /quit\n\n  gpt-5-codex default · /tmp/\n  project"
	for name, screen := range map[string]string{"observed title-wrapped composer": observed, "known no-title wrapped cwd": legacy} {
		if !codexQuitScreenMatches(screen, cwd) {
			t.Errorf("rejected %s: %q", name, screen)
		}
	}
	for name, screen := range map[string]string{
		"wrong selection":     strings.Replace(observed, "› /quit  exit Codex", "› /clear  clear the conversation", 1),
		"wrong composer":      strings.Replace(observed, "› /quit\n\n", "› /clear\n\n", 1),
		"wrong cwd":           strings.Replace(observed, "default · "+cwd, "default · /tmp/other", 1),
		"invalid title":       strings.Replace(observed, "rex-tg-codex-", "rex-tg-codex-#", 1),
		"warning":             "warning: attention required\n" + observed,
		"warning symbol":      "⚠ attention required\n" + observed,
		"alert":               "Would you like to run the following command?\n" + observed,
		"extra controls":      observed + "\n  More choices",
		"duplicate selection": observed + "\n› /quit  exit Codex",
	} {
		if codexQuitScreenMatches(screen, cwd) {
			t.Errorf("accepted unsafe %s: %q", name, screen)
		}
	}
}

func ensureCodexFixtureHasNoWarnings(t *testing.T, rx *rex.Client, pane managedCodexPane, launch codex.ManagedLaunch, project, scratch string) {
	t.Helper()
	deadline := time.Now().Add(25 * time.Second)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		proc, processErr := rx.Process(ctx, pane.session, pane.block)
		screen, captureErr := rx.Capture(ctx, pane.session, pane.block)
		cancel()
		if processErr != nil || !proc.DirectExecutable(pane.pid, launch.Executable) || proc.Foreground.PID != pane.pid || proc.Foreground.CWD != project || captureErr != nil {
			t.Fatalf("refusing Codex warning check outside the exact managed pane: process=%+v process_err=%v capture_err=%v screen=%q",
				proc, processErr, captureErr, redactCodexPaths(screen, scratch))
		}
		if strings.Contains(screen, "⚠") || strings.Contains(strings.ToLower(screen), "warning") {
			t.Fatalf("Codex fixture warning remains after disabling the isolated codex_tui MCP client; refusing to dismiss or ignore it: screen=%q",
				redactCodexPaths(screen, scratch))
		}
		if !time.Now().Before(deadline) {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func codexEmptyComposerReady(screen string) bool {
	if screen == "" {
		return false
	}
	lower := strings.ToLower(screen)
	for _, blocked := range []string{"resuming session", "esc to interrupt", "sign in", "trust", "setup", "authentication", "update available"} {
		if strings.Contains(lower, blocked) {
			return false
		}
	}
	lines := strings.Split(strings.TrimRight(screen, " \t\r\n"), "\n")
	if len(lines) < 4 || lines[len(lines)-4] != "› Ask Codex to do anything" || lines[len(lines)-3] != "" ||
		!codexLocationLineForE2E(lines[len(lines)-2]) || lines[len(lines)-1] != "  ← for agents · ? for shortcuts" {
		return false
	}
	return true
}

func codexRecreateStatusComposerReady(screen, cwd string) bool {
	if screen == "" || cwd == "" || !strings.HasPrefix(cwd, "/") {
		return false
	}
	lower := strings.ToLower(screen)
	for _, blocked := range []string{"resuming session", "esc to interrupt", "sign in", "trust", "setup", "authentication", "update available", "warning"} {
		if strings.Contains(lower, blocked) {
			return false
		}
	}
	if strings.Contains(screen, "⚠") {
		return false
	}
	lines := strings.Split(strings.TrimRight(screen, " \t\r\n"), "\n")
	if len(lines) < 5 || lines[len(lines)-5] != "› Ask Codex to do anything" || lines[len(lines)-4] != "" ||
		lines[len(lines)-1] != "  ← for agents · ? for shortcuts" {
		return false
	}

	title, hasTitle, ok := codexStatusLineForE2E(lines[len(lines)-3], cwd)
	continuationLine := lines[len(lines)-2]
	if !ok || !hasTitle || !codexTitleFragmentForE2E(title) || !strings.HasPrefix(continuationLine, "  ") {
		return false
	}
	continuation := strings.TrimPrefix(continuationLine, "  ")
	if continuation == continuationLine || !codexTitleFragmentForE2E(continuation) ||
		utf8.RuneCountInString(title)+utf8.RuneCountInString(continuation) > 120 {
		return false
	}
	return strings.HasSuffix(title+continuation, codexRecreateStatusTitleSuffix)
}

func waitCodexFixtureTopic(t *testing.T, tg *tgtest.Server, timeout time.Duration) (int64, bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		topics := liveCodexFixtureTopics(tg)
		if len(topics) > 1 {
			t.Fatalf("initial Codex /new created multiple live topics: %+v", tg.Topics(chatID))
		}
		if len(topics) == 1 && botMessageContaining(tg, chatID, topics[0], "Linked:") != nil {
			return topics[0], true
		}
		time.Sleep(100 * time.Millisecond)
	}
	topics := liveCodexFixtureTopics(tg)
	if len(topics) > 1 {
		t.Fatalf("initial Codex /new created multiple live topics: %+v", tg.Topics(chatID))
	}
	if len(topics) == 1 {
		t.Fatalf("Codex topic %d was created but its link card did not arrive: topics=%+v", topics[0], tg.Topics(chatID))
	}
	return 0, false
}

func liveCodexFixtureTopics(tg *tgtest.Server) []int64 {
	var topics []int64
	for _, item := range tg.Topics(chatID) {
		if !item.Deleted {
			topics = append(topics, item.ThreadID)
		}
	}
	return topics
}

func openCodexFixturePaneTopic(t *testing.T, tg *tgtest.Server, paneID int64, project string) int64 {
	t.Helper()
	if topics := liveCodexFixtureTopics(tg); len(topics) != 0 {
		t.Fatalf("refusing to open a second topic for the exact Codex session: topics=%v", topics)
	}
	before := len(tg.Messages(chatID))
	tg.PushMessage(chatID, 0, ownerID, "/agents")
	var board tgtest.Message
	eventually(t, 8*time.Second, "/agents to show the exact synthetic Codex pane", func() bool {
		messages := tg.Messages(chatID)
		for _, message := range messages[min(before, len(messages)):] {
			if message.FromBot && message.Markup != nil {
				board = message
				return true
			}
		}
		return false
	})

	wantCallback := fmt.Sprintf("o:%d", paneID)
	var cardCount int
	var targetText string
	for _, row := range board.Markup.InlineKeyboard {
		for _, button := range row {
			if strings.HasPrefix(button.CallbackData, "o:") {
				cardCount++
				if button.CallbackData == wantCallback {
					targetText = button.Text
				}
			}
		}
	}
	if board.ID == 0 || cardCount != 1 || targetText == "" || !strings.Contains(board.Text, "Active agents (1)") ||
		!strings.Contains(strings.ToLower(board.Text), "codex") || !strings.Contains(board.Text, filepath.Base(project)) {
		t.Fatalf("/agents did not show one verified card for the exact synthetic Codex pane %d: text=%q card_count=%d target_text=%q markup=%+v",
			paneID, board.Text, cardCount, targetText, board.Markup)
	}

	// This exact unique card is the only action that may create the original
	// Telegram topic when startup did not auto-link the synthetic session.
	tg.PushCallback(chatID, 0, ownerID, board.ID, wantCallback)
	topic, linked := waitCodexFixtureTopic(t, tg, 20*time.Second)
	if !linked {
		t.Fatalf("opening the unique /agents card for pane %d did not create its topic", paneID)
	}
	t.Logf("opened the exact synthetic Codex session from its unique /agents card: pane_id=%d button=%q topic=%d", paneID, targetText, topic)
	return topic
}

func readCodexNativeHookBindingErr(db, nativeID string) (store.Conversation, store.Pane, bool, error) {
	ctx := context.Background()
	st, err := store.OpenReadOnly(db)
	if err != nil {
		return store.Conversation{}, store.Pane{}, false, err
	}
	defer st.Close()
	conv, found, err := st.ConversationByNative(ctx, agents.Codex, nativeID)
	if err != nil || !found {
		return conv, store.Pane{}, false, err
	}
	pane, found, err := st.PaneByConversation(ctx, conv.ID)
	if err != nil || !found {
		return conv, pane, false, err
	}
	return conv, pane, true, nil
}

func codexFixtureAnswerMessages(tg *tgtest.Server, topic int64) int {
	count := 0
	for _, message := range tg.Messages(chatID) {
		if message.FromBot && !message.Deleted && message.ThreadID == topic && strings.Contains(message.Text, codexFixtureAnswer) {
			count++
		}
	}
	return count
}

func findCodexNativeTranscript(t *testing.T, profile, nativeID, cwd string, launch codex.ManagedLaunch) string {
	t.Helper()
	root := filepath.Join(profile, "sessions")
	var match string
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			if os.IsNotExist(walkErr) {
				return nil
			}
			return walkErr
		}
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), "rollout-") || !strings.HasSuffix(entry.Name(), ".jsonl") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		header, err := codex.New().ReadHeader(bytes.NewReader(data))
		if err == nil && header.SessionID == nativeID && header.CWD == cwd && launch.MatchesTranscript(nativeID, path) {
			if match != "" {
				return fmt.Errorf("native Codex id has more than one canonical transcript")
			}
			match = path
		}
		return nil
	})
	if err != nil {
		t.Fatalf("scan private Codex session tree: %v", err)
	}
	if match == "" {
		t.Fatalf("native Codex session %s has no canonical transcript in the private CODEX_HOME", nativeID)
	}
	return match
}

func inspectCodexFixtureTranscript(t *testing.T, path, nativeID, cwd string, expectedPrompts ...string) []byte {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	header, err := codex.New().ReadHeader(bytes.NewReader(body))
	if err != nil || header.SessionID != nativeID || header.CWD != cwd {
		t.Fatalf("Codex native session header identity mismatch: id_matches=%t cwd_matches=%t err=%v", header.SessionID == nativeID, header.CWD == cwd, err)
	}
	counts := make(map[string]int, len(expectedPrompts))
	for _, prompt := range expectedPrompts {
		counts[prompt] = 0
	}
	scanner := bufio.NewScanner(bytes.NewReader(body))
	scanner.Buffer(make([]byte, 4096), 16<<20)
	adapter := codex.New()
	var promptCount int
	var unexpectedPrompt bool
	var answerPresent bool
	var offset int64
	for lineNumber := 1; scanner.Scan(); lineNumber++ {
		line := scanner.Bytes()
		events, err := adapter.ParseLine(line, agents.LineContext{SessionID: nativeID, CWD: cwd, Offset: offset})
		if err != nil {
			t.Fatalf("decode Codex native transcript line %d: %v", lineNumber, err)
		}
		for _, event := range events {
			if event.Kind == agents.UserPrompt {
				promptCount++
				if _, expected := counts[event.Text]; expected {
					counts[event.Text]++
				} else {
					unexpectedPrompt = true
				}
			}
			if event.Kind == agents.AssistantText && event.Phase == agents.Final && strings.Contains(event.Text, codexFixtureAnswer) {
				answerPresent = true
			}
		}
		offset += int64(len(line) + 1)
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("read Codex native transcript: %v", err)
	}
	allExpectedOnce := len(expectedPrompts) > 0 && promptCount == len(expectedPrompts) && !unexpectedPrompt
	for _, count := range counts {
		allExpectedOnce = allExpectedOnce && count == 1
	}
	if !allExpectedOnce || !answerPresent {
		t.Fatalf("native Codex transcript prompt evidence mismatch: user_prompt_events=%d expected_distinct_prompts=%d each_present_once=%t unexpected_prompt=%t final_answer_present=%t",
			promptCount, len(expectedPrompts), allExpectedOnce && !unexpectedPrompt, unexpectedPrompt, answerPresent)
	}
	return body
}

func waitForManagedCodexQuit(t *testing.T, rx *rex.Client, pane store.Pane, launch codex.ManagedLaunch, cwd string, timeout time.Duration) (string, error) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var lastScreen string
	var lastErr error
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		screen, captureErr := rx.Capture(ctx, pane.Session, pane.Block)
		proc, processErr := rx.Process(ctx, pane.Session, pane.Block)
		cancel()
		if captureErr == nil {
			lastScreen = screen
		}
		if processErr != nil {
			lastErr = processErr
		} else if proc.Foreground.PID != pane.PID || !proc.DirectExecutable(pane.PID, launch.Executable) {
			lastErr = fmt.Errorf("Codex foreground changed before the exact /quit selector: pid=%d want=%d", proc.Foreground.PID, pane.PID)
		} else if captureErr == nil && codexQuitScreenMatches(screen, cwd) {
			return screen, nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return "", fmt.Errorf("exact Codex /quit screen was not observed before the bounded wait: last_screen=%q capture_error=%v process_error=%v", lastScreen, safeError(fmt.Sprint(lastErr)), lastErr)
}

func codexQuitScreenMatches(screen, cwd string) bool {
	lower := strings.ToLower(screen)
	if screen == "" || cwd == "" || !strings.HasPrefix(cwd, "/") || strings.Contains(screen, "⚠") ||
		strings.Contains(lower, "warning") || codexQuitScreenHasAlert(lower) {
		return false
	}
	lines := strings.Split(strings.TrimRight(screen, " \t\r\n"), "\n")
	selected := -1
	for i, line := range lines {
		if line == "› /quit  exit Codex" {
			if selected >= 0 {
				return false
			}
			selected = i
		}
	}
	if selected < 0 || selected+4 >= len(lines) || lines[selected+1] != "" || lines[selected+2] != "› /quit" || lines[selected+3] != "" {
		return false
	}

	status := lines[selected+4]
	if title, hasTitle, ok := codexStatusLineForE2E(status, cwd); ok && hasTitle {
		if !codexTitleFragmentForE2E(title) {
			return false
		}
		if selected+5 == len(lines) {
			return true
		}
		if selected+6 != len(lines) || !strings.HasPrefix(lines[selected+5], "  ") {
			return false
		}
		continuation := strings.TrimPrefix(lines[selected+5], "  ")
		return continuation != lines[selected+5] && codexTitleFragmentForE2E(continuation) &&
			utf8.RuneCountInString(title)+utf8.RuneCountInString(continuation) <= 120
	}

	if !codexLocationLineForE2E(status) {
		return false
	}
	_, location, _ := strings.Cut(strings.TrimSpace(status), " default · ")
	var shown strings.Builder
	shown.WriteString(location)
	for _, line := range lines[selected+5:] {
		if !strings.HasPrefix(line, "  ") {
			return false
		}
		shown.WriteString(strings.TrimPrefix(line, "  "))
	}
	return shown.String() == cwd
}

func codexQuitScreenHasAlert(lower string) bool {
	for _, marker := range []string{
		"would you like to run the following command?", "press enter to confirm", "enter to confirm",
		"esc to cancel", "enter to select", "permission needed", "allow command?", "[y] yes",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func codexStatusLineForE2E(line, cwd string) (string, bool, bool) {
	const prefix = "  GPT-5.5 default · "
	if !strings.HasPrefix(line, prefix) {
		return "", false, false
	}
	status := strings.TrimPrefix(line, prefix)
	if status == cwd {
		return "", false, true
	}
	if !strings.HasPrefix(status, cwd+" · ") {
		return "", false, false
	}
	title := strings.TrimPrefix(status, cwd+" · ")
	return title, title != "", title != ""
}

func codexTitleFragmentForE2E(title string) bool {
	if title == "" || strings.TrimSpace(title) != title || utf8.RuneCountInString(title) > 78 || strings.Contains(title, " · ") {
		return false
	}
	hasName := false
	for i, r := range title {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			hasName = true
			continue
		}
		if strings.ContainsRune(" .,:;?!'()/_-", r) || r == '…' && i == len(title)-len("…") {
			continue
		}
		return false
	}
	return hasName
}

func codexLocationLineForE2E(line string) bool {
	_, location, ok := strings.Cut(strings.TrimSpace(line), " default · ")
	return strings.HasPrefix(line, "  ") && ok && strings.HasPrefix(location, "/")
}

func startRexForRealCodex(t *testing.T, sandbox, rexBin, scratch, home, codexHome string, fixture *codexResponsesFixture) *rex.Client {
	t.Helper()
	socketDir, err := os.MkdirTemp("/tmp", "rextg-codex-")
	if err != nil {
		t.Fatalf("create short isolated Rex socket directory: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })
	socketDir, err = filepath.EvalSymlinks(socketDir)
	if err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(socketDir, "rex.sock")
	addr := "unix://" + sock
	_, port, err := net.SplitHostPort(fixture.server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	realHome, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	policy := fmt.Sprintf(`(version 1)
(allow default)
(deny network-outbound)
(allow network-outbound (remote tcp %q))
(allow network-outbound (remote unix-socket (path %q)))
(deny mach-lookup (global-name "com.apple.SecurityServer") (global-name "com.apple.securityd") (global-name "com.apple.securityd.xpc"))
(deny file-read* (subpath %q) (subpath %q) (literal %q))
(deny file-write* (subpath %q))
`, "localhost:"+port, sock, filepath.Join(realHome, "Library", "Keychains"), filepath.Join(realHome, ".codex"), filepath.Join(realHome, ".codex", "auth.json"), realHome)
	emptyCfg := filepath.Join(scratch, "rex-init.lua")
	if err := os.WriteFile(emptyCfg, nil, 0600); err != nil {
		t.Fatalf("write empty isolated Rex config: %v", err)
	}
	stateDir := filepath.Join(scratch, "rex-state")
	server := exec.Command(sandbox, "-p", policy, rexBin, "server", "run", "--listen", addr,
		"--state-dir", stateDir, "--restore=false", "--config", emptyCfg)
	server.Env = []string{
		"HOME=" + home, "CODEX_HOME=" + codexHome, codexExecHomeEnv + "=" + home,
		"PATH=/opt/homebrew/bin:/usr/bin:/bin:/usr/sbin:/sbin",
		"TERM=xterm-256color", "SHELL=/bin/sh", "ZDOTDIR=" + home,
		"TMPDIR=" + os.TempDir(),
	}
	var output bytes.Buffer
	server.Stdout, server.Stderr = &output, &output
	server.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := server.Start(); err != nil {
		t.Fatalf("start network-sandboxed isolated Rex server: %v", err)
	}
	done := make(chan struct{})
	go func() { _ = server.Wait(); close(done) }()
	t.Cleanup(func() {
		_ = syscall.Kill(-server.Process.Pid, syscall.SIGTERM)
		select {
		case <-done:
		case <-time.After(4 * time.Second):
			_ = syscall.Kill(-server.Process.Pid, syscall.SIGKILL)
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				t.Errorf("isolated Rex server process %d did not exit after SIGKILL", server.Process.Pid)
			}
		}
		if t.Failed() {
			t.Logf("isolated Rex server output:\n%s", redactCodexPaths(output.String(), home, scratch))
		}
	})
	rx := rex.New(rexBin, rex.WithServer(addr))
	eventually(t, 10*time.Second, "owned isolated Rex socket with no restored sessions", func() bool {
		select {
		case <-done:
			t.Fatalf("isolated Rex server exited before readiness: %s", redactCodexPaths(output.String(), home, scratch))
		default:
		}
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer cancel()
		who, err := rx.Whoami(ctx)
		return err == nil && who.PID == server.Process.Pid && strings.HasSuffix(who.Endpoint, sock) && who.SessionCount == 0
	})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		who, err := rx.Whoami(ctx)
		if err != nil || who.PID != server.Process.Pid || !strings.HasSuffix(who.Endpoint, sock) {
			return
		}
		sessions, err := rx.Sessions(ctx)
		if err != nil {
			t.Errorf("enumerate owned Codex test sessions for cleanup: %v", err)
			return
		}
		for _, session := range sessions {
			if session.ID == "" {
				t.Errorf("refusing to close an owned Codex test session with an empty ID")
				continue
			}
			cmd := exec.CommandContext(ctx, rexBin, "--autostart=false", "-S", addr, "kill", session.ID)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("close owned Codex test session %s: %v: %s", session.ID, err, strings.TrimSpace(string(out)))
			}
		}
	})
	return rx
}

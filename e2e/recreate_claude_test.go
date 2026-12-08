//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/fsnotify/fsnotify"
	"rex-tg/internal/agents"
	"rex-tg/internal/agents/claude"
	"rex-tg/internal/config"
	"rex-tg/internal/daemon"
	"rex-tg/internal/install"
	"rex-tg/internal/registry"
	"rex-tg/internal/rex"
	"rex-tg/internal/store"
	"rex-tg/internal/telegram/tgtest"
)

const (
	realClaudeOptIn       = "REX_TG_E2E_REAL_CLAUDE"
	claudeNativeBinEnv    = "REX_TG_E2E_CLAUDE_BIN"
	claudeExecHomeEnv     = "REX_TG_E2E_CLAUDE_EXEC_HOME"
	claudeHookRouteFile   = ".rex-tg-e2e-hook-route.json"
	claudeHookReceiptFile = "claude-hook-receipts.jsonl"
	claudeFixturePrompt   = "Reply with the isolated fixture marker."
	claudeFixtureReply    = "Claude answered from the local fixture."
)

type claudeHookRoute struct {
	Home    string `json:"home"`
	Profile string `json:"profile"`
	Project string `json:"project"`
	Target  string `json:"target"`
	Receipt string `json:"receipt"`
}

type claudeHookPayload struct {
	Event          string `json:"hook_event_name"`
	NativeID       string `json:"session_id"`
	CWD            string `json:"cwd"`
	TranscriptPath string `json:"transcript_path"`
}

type claudeHookReceipt struct {
	HomeMatchesFixture                  bool   `json:"home_matches_fixture"`
	RexBlockPresent                     bool   `json:"rex_block_present"`
	HookRoutePresent                    bool   `json:"hook_route_present"`
	HookTargetConfigured                bool   `json:"hook_target_configured"`
	HookInputRead                       bool   `json:"hook_input_read"`
	HookPayloadJSON                     bool   `json:"hook_payload_json"`
	HookSessionStart                    bool   `json:"hook_session_start"`
	HookNativeIDValid                   bool   `json:"hook_native_id_valid"`
	HookCWDPresent                      bool   `json:"hook_cwd_present"`
	HookCWDMatchesProject               bool   `json:"hook_cwd_matches_project"`
	HookCWDAbsolute                     bool   `json:"hook_cwd_absolute"`
	HookTranscriptPresent               bool   `json:"hook_transcript_present"`
	HookTranscriptAbsolute              bool   `json:"hook_transcript_absolute"`
	HookTranscriptProfileMatches        bool   `json:"hook_transcript_profile_matches"`
	HookTranscriptProjectDirectoryMatch bool   `json:"hook_transcript_project_directory_matches"`
	HookTranscriptBasenameMatchesID     bool   `json:"hook_transcript_basename_matches_id"`
	HookTranscriptExistsAtHook          bool   `json:"hook_transcript_exists_at_hook"`
	HookTranscriptCanonicalAtHook       bool   `json:"hook_transcript_canonical_at_hook"`
	HookTranscriptMatchesID             bool   `json:"hook_transcript_matches_id"`
	HookUserPromptSubmit                bool   `json:"hook_user_prompt_submit"`
	HookStop                            bool   `json:"hook_stop"`
	HookNativeID                        string `json:"hook_native_id,omitempty"`
	ExecAttempted                       bool   `json:"exec_attempted"`
	CLIStarted                          bool   `json:"cli_started"`
	CLIExitedSuccessfully               bool   `json:"cli_exited_successfully"`
	CLIExecFailed                       bool   `json:"cli_exec_failed"`
}

func init() {
	// Managed Claude pins and re-execs the running binary. Only the private
	// Rex server sets this test-specific HOME marker for the exec entry point.
	if len(os.Args) >= 3 && os.Args[1] == claude.ManagedExec &&
		os.Getenv(claudeExecHomeEnv) != "" && os.Args[2] == filepath.Join(os.Getenv(claudeExecHomeEnv), ".claude") {
		fmt.Fprintln(os.Stderr, claude.ExecManaged(os.Args[2:], os.Getenv))
		os.Exit(1)
	}
	// Hook dispatch uses a route file in the isolated profile, not a Claude
	// settings env value that managed exec intentionally does not inherit.
	if len(os.Args) == 3 && os.Args[1] == "hook" && os.Args[2] == "claude" {
		claudeHookTrampoline()
	}
}

func claudeHookTrampoline() {
	profiles := []string{os.Getenv("CLAUDE_CONFIG_DIR")}
	if home := os.Getenv("HOME"); home != "" {
		profiles = append(profiles, filepath.Join(home, ".claude"))
	}
	for _, profile := range profiles {
		if !filepath.IsAbs(profile) || filepath.Clean(profile) != profile {
			continue
		}
		data, err := os.ReadFile(filepath.Join(profile, claudeHookRouteFile))
		if err != nil {
			continue
		}
		var route claudeHookRoute
		if json.Unmarshal(data, &route) != nil {
			continue
		}
		payload, readOK := readClaudeHookInput()
		var hook claudeHookPayload
		payloadOK := readOK && json.Unmarshal(payload, &hook) == nil
		routeValid := validClaudeHookRoute(profile, route)
		var transcriptEvidence claudeTranscriptEvidence
		if routeValid && payloadOK {
			transcriptEvidence = inspectClaudeTranscriptEvidence(route.Profile, hook.CWD, hook.NativeID, hook.TranscriptPath)
		}
		receipt := claudeHookReceipt{
			HomeMatchesFixture:                  os.Getenv("HOME") == route.Home,
			RexBlockPresent:                     os.Getenv("REX_BLOCK") != "",
			HookRoutePresent:                    true,
			HookTargetConfigured:                safeClaudeHookTarget(route.Target),
			HookInputRead:                       readOK,
			HookPayloadJSON:                     payloadOK,
			HookSessionStart:                    payloadOK && hook.Event == "SessionStart",
			HookNativeIDValid:                   payloadOK && claude.ValidNativeSessionID(hook.NativeID),
			HookCWDPresent:                      payloadOK && hook.CWD != "",
			HookCWDMatchesProject:               payloadOK && hook.CWD == route.Project,
			HookCWDAbsolute:                     payloadOK && transcriptEvidence.CWDAbsolute,
			HookTranscriptPresent:               payloadOK && hook.TranscriptPath != "",
			HookTranscriptAbsolute:              payloadOK && transcriptEvidence.TranscriptAbsolute,
			HookTranscriptProfileMatches:        payloadOK && transcriptEvidence.TranscriptProfileMatches,
			HookTranscriptProjectDirectoryMatch: payloadOK && transcriptEvidence.TranscriptProjectDirectoryMatches,
			HookTranscriptBasenameMatchesID:     payloadOK && transcriptEvidence.TranscriptBasenameMatchesNativeID,
			HookTranscriptExistsAtHook:          payloadOK && transcriptEvidence.TranscriptExists,
			HookTranscriptCanonicalAtHook:       payloadOK && transcriptEvidence.TranscriptCanonical,
			HookTranscriptMatchesID:             routeValid && payloadOK && (claude.ManagedLaunch{Profile: route.Profile}).MatchesTranscript(hook.CWD, hook.NativeID, hook.TranscriptPath),
			HookUserPromptSubmit:                payloadOK && hook.Event == "UserPromptSubmit",
			HookStop:                            payloadOK && hook.Event == "Stop",
			HookNativeID:                        hook.NativeID,
		}
		valid := routeValid && receipt.RexBlockPresent && receipt.HookTargetConfigured
		receipt.ExecAttempted = valid
		if !valid {
			writeClaudeHookReceipt(route, receipt)
			os.Exit(1)
		}
		cmd := exec.Command(route.Target, "hook", "claude")
		cmd.Stdin = bytes.NewReader(payload)
		cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
		err = cmd.Run()
		receipt.CLIStarted = cmd.Process != nil
		receipt.CLIExitedSuccessfully = err == nil
		receipt.CLIExecFailed = err != nil
		writeClaudeHookReceipt(route, receipt)
		if err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
}

func readClaudeHookInput() ([]byte, bool) {
	type result struct {
		data []byte
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		data, err := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
		ch <- result{data: data, err: err}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			return nil, false
		}
		return r.data, true
	case <-time.After(2 * time.Second):
		return nil, false
	}
}

func validClaudeHookRoute(profile string, route claudeHookRoute) bool {
	return safeClaudeHookHome(route.Home) && os.Getenv("HOME") == route.Home &&
		route.Profile == filepath.Join(route.Home, ".claude") && profile == route.Profile &&
		safeClaudeHookProject(route.Home, route.Project) && route.Receipt == claudeHookReceiptPath(route.Home)
}

func safeClaudeHookHome(home string) bool {
	if !filepath.IsAbs(home) || filepath.Clean(home) != home || filepath.Base(home) != "home" {
		return false
	}
	resolved, err := filepath.EvalSymlinks(home)
	return err == nil && resolved == home
}

func safeClaudeHookProject(home, project string) bool {
	if !filepath.IsAbs(project) || filepath.Clean(project) != project || filepath.Base(project) != "project" ||
		filepath.Dir(project) != filepath.Dir(home) {
		return false
	}
	resolved, err := filepath.EvalSymlinks(project)
	return err == nil && resolved == project
}

func safeClaudeHookTarget(path string) bool {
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

func writeClaudeHookReceipt(route claudeHookRoute, receipt claudeHookReceipt) {
	if !safeClaudeHookHome(route.Home) || route.Receipt != claudeHookReceiptPath(route.Home) {
		return
	}
	data, err := json.Marshal(receipt)
	if err != nil {
		return
	}
	f, err := os.OpenFile(route.Receipt, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	_, _ = f.Write(append(data, '\n'))
	_ = f.Close()
}

func readClaudeHookReceipts(path string) ([]claudeHookReceipt, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var receipts []claudeHookReceipt
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		if len(line) == 0 {
			continue
		}
		var receipt claudeHookReceipt
		if err := json.Unmarshal(line, &receipt); err != nil {
			return nil, err
		}
		receipts = append(receipts, receipt)
	}
	return receipts, nil
}

func claudeHookReceiptSummary(path string) string {
	receipts, err := readClaudeHookReceipts(path)
	if err != nil {
		return "unavailable (receipt read or parse error)"
	}
	if len(receipts) == 0 {
		return "none (receipt file absent)"
	}
	summary := make([]string, 0, len(receipts))
	for _, r := range receipts {
		switch {
		case r.HookSessionStart:
			summary = append(summary, fmt.Sprintf("SessionStart(id_valid=%t,cwd_project=%t,transcript_shape=%t,exists=%t,cli_ok=%t)",
				r.HookNativeIDValid, r.HookCWDMatchesProject, r.HookTranscriptProjectDirectoryMatch && r.HookTranscriptBasenameMatchesID, r.HookTranscriptExistsAtHook, r.CLIExitedSuccessfully))
		case r.HookUserPromptSubmit:
			summary = append(summary, fmt.Sprintf("UserPromptSubmit(id_valid=%t,cwd_project=%t,cli_ok=%t)",
				r.HookNativeIDValid, r.HookCWDMatchesProject, r.CLIExitedSuccessfully))
		case r.HookStop:
			summary = append(summary, fmt.Sprintf("Stop(id_valid=%t,cwd_project=%t,cli_ok=%t)",
				r.HookNativeIDValid, r.HookCWDMatchesProject, r.CLIExitedSuccessfully))
		default:
			summary = append(summary, "other hook event")
		}
	}
	return strings.Join(summary, "; ")
}

func claudeHookEventForNativeSession(path, nativeID string, event string) bool {
	receipts, err := readClaudeHookReceipts(path)
	if err != nil {
		return false
	}
	for _, r := range receipts {
		if r.HookNativeID != nativeID || !r.CLIExitedSuccessfully {
			continue
		}
		switch event {
		case "SessionStart":
			if r.HookSessionStart {
				return true
			}
		case "UserPromptSubmit":
			if r.HookUserPromptSubmit {
				return true
			}
		case "Stop":
			if r.HookStop {
				return true
			}
		}
	}
	return false
}

func claudeHookFirstTranscriptFailure(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return "unavailable"
	}
	var receipts []claudeHookReceipt
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		if len(line) == 0 {
			continue
		}
		var receipt claudeHookReceipt
		if json.Unmarshal(line, &receipt) != nil {
			return "invalid receipt"
		}
		receipts = append(receipts, receipt)
	}
	for _, receipt := range receipts {
		if receipt.HookSessionStart {
			return firstClaudeTranscriptFailure(receipt.HookNativeIDValid, receipt.HookCWDAbsolute,
				receipt.HookTranscriptAbsolute, receipt.HookTranscriptProfileMatches,
				receipt.HookTranscriptProjectDirectoryMatch, receipt.HookTranscriptBasenameMatchesID,
				receipt.HookTranscriptExistsAtHook, receipt.HookTranscriptCanonicalAtHook)
		}
	}
	return "no SessionStart receipt"
}

func firstClaudeTranscriptFailure(nativeIDValid, cwdAbsolute, transcriptAbsolute, profileMatches,
	projectDirectoryMatches, basenameMatchesID, transcriptExists, transcriptCanonical bool) string {
	switch {
	case !nativeIDValid:
		return "valid native UUID session ID"
	case !cwdAbsolute:
		return "absolute hook CWD"
	case !transcriptAbsolute:
		return "absolute transcript path"
	case !profileMatches:
		return "transcript under the expected .claude/projects profile"
	case !projectDirectoryMatches:
		return "transcript project directory matches the CWD-derived Claude folder"
	case !basenameMatchesID:
		return "transcript basename matches the native UUID"
	case transcriptExists && !transcriptCanonical:
		return "existing transcript resolves to its canonical path"
	default:
		return "none"
	}
}

type claudeTranscriptEvidence struct {
	CWDAbsolute                       bool
	TranscriptAbsolute                bool
	TranscriptProfileMatches          bool
	TranscriptProjectDirectoryMatches bool
	TranscriptBasenameMatchesNativeID bool
	TranscriptExists                  bool
	TranscriptCanonical               bool
	ProjectDirectoryObserved          bool
	ProjectDirectoryNameDiffers       bool
}

func inspectClaudeTranscriptEvidence(profile, cwd, nativeID, transcript string) claudeTranscriptEvidence {
	evidence := claudeTranscriptEvidence{
		CWDAbsolute:        filepath.IsAbs(cwd),
		TranscriptAbsolute: filepath.IsAbs(transcript),
	}
	if !filepath.IsAbs(profile) || filepath.Clean(profile) != profile || !evidence.TranscriptAbsolute ||
		filepath.Clean(transcript) != transcript {
		return evidence
	}
	rel, err := filepath.Rel(profile, transcript)
	if err != nil {
		return evidence
	}
	parts := strings.Split(rel, string(filepath.Separator))
	evidence.TranscriptProfileMatches = len(parts) >= 2 && parts[0] == "projects" && parts[1] != ".."
	expectedProjectDir := claudeProjectDirForEvidence(cwd)
	evidence.TranscriptProjectDirectoryMatches = filepath.Dir(transcript) ==
		filepath.Join(profile, "projects", expectedProjectDir)
	evidence.TranscriptBasenameMatchesNativeID = filepath.Base(transcript) == nativeID+".jsonl"
	if !evidence.TranscriptProfileMatches {
		return evidence
	}
	projectDir := filepath.Dir(transcript)
	if info, err := os.Stat(projectDir); err == nil && info.IsDir() {
		evidence.ProjectDirectoryObserved = true
		evidence.ProjectDirectoryNameDiffers = filepath.Base(projectDir) != expectedProjectDir
	}
	if _, err := os.Stat(transcript); err == nil {
		evidence.TranscriptExists = true
	}
	resolved, err := filepath.EvalSymlinks(transcript)
	evidence.TranscriptCanonical = err == nil && resolved == transcript
	return evidence
}

// This test-only encoder mirrors Claude's project-directory spelling to compare
// native hook paths without exposing the actual CWD or folder name in logs.
func claudeProjectDirForEvidence(cwd string) string {
	var b strings.Builder
	for _, unit := range utf16.Encode([]rune(cwd)) {
		if unit < 128 && (unit >= 'a' && unit <= 'z' || unit >= 'A' && unit <= 'Z' || unit >= '0' && unit <= '9') {
			b.WriteByte(byte(unit))
		} else {
			b.WriteByte('-')
		}
	}
	return b.String()
}

type claudeSpoolReceipt struct {
	FileObserved        bool
	Parsed              bool
	PayloadJSON         bool
	SessionStart        bool
	NativeIDValid       bool
	RexSessionPresent   bool
	RexBlockPresent     bool
	CWDMatchesProject   bool
	TranscriptMatchesID bool
	Consumed            bool
}

type claudeSpoolObserver struct {
	dir, profile, project string
	watcher               *fsnotify.Watcher
	stop                  chan struct{}
	done                  chan struct{}
	closeOnce             sync.Once
	mu                    sync.Mutex
	receipt               claudeSpoolReceipt
	reportPath            string
	rexSession            string
	rexBlock              string
	nativeSessionID       string
	transcriptPath        string
}

func watchClaudeSpool(t *testing.T, dir, profile, project string) *claudeSpoolObserver {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("create isolated hook spool folder: %v", err)
	}
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		t.Fatalf("watch isolated hook spool folder: %v", err)
	}
	if err := watcher.Add(dir); err != nil {
		_ = watcher.Close()
		t.Fatalf("watch isolated hook spool folder: %v", err)
	}
	o := &claudeSpoolObserver{
		dir: dir, profile: profile, project: project, watcher: watcher,
		stop: make(chan struct{}), done: make(chan struct{}),
	}
	go o.run()
	t.Cleanup(o.Close)
	return o
}

func (o *claudeSpoolObserver) run() {
	defer close(o.done)
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	o.scan()
	for {
		select {
		case <-o.stop:
			return
		case event, ok := <-o.watcher.Events:
			if !ok {
				return
			}
			if strings.HasSuffix(event.Name, ".json") && !strings.HasPrefix(filepath.Base(event.Name), ".") {
				o.mu.Lock()
				o.receipt.FileObserved = true
				o.mu.Unlock()
			}
			o.scan()
		case _, ok := <-o.watcher.Errors:
			if !ok {
				return
			}
			o.scan()
		case <-ticker.C:
			o.scan()
		}
	}
}

func (o *claudeSpoolObserver) scan() {
	entries, err := os.ReadDir(o.dir)
	if err != nil {
		return
	}
	present := make(map[string]bool)
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".json") || strings.HasPrefix(name, ".") {
			continue
		}
		path := filepath.Join(o.dir, name)
		present[path] = true
		o.mu.Lock()
		o.receipt.FileObserved = true
		o.mu.Unlock()
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		rep, err := registry.ParseSpool(data)
		if err != nil || rep.Runtime != agents.Claude || rep.Event != "SessionStart" {
			continue
		}
		var payload claudeHookPayload
		payloadOK := json.Unmarshal(rep.Payload, &payload) == nil
		o.mu.Lock()
		if o.reportPath == "" {
			o.reportPath = path
			o.rexSession = rep.RexSession
			o.rexBlock = rep.RexBlock
			o.nativeSessionID = payload.NativeID
			o.transcriptPath = payload.TranscriptPath
		}
		o.receipt.Parsed = true
		o.receipt.PayloadJSON = payloadOK
		o.receipt.SessionStart = payloadOK && payload.Event == "SessionStart"
		o.receipt.NativeIDValid = payloadOK && claude.ValidNativeSessionID(payload.NativeID)
		o.receipt.RexSessionPresent = rep.RexSession != ""
		o.receipt.RexBlockPresent = rep.RexBlock != ""
		o.receipt.CWDMatchesProject = payloadOK && payload.CWD == o.project
		o.receipt.TranscriptMatchesID = payloadOK && (claude.ManagedLaunch{Profile: o.profile}).MatchesTranscript(payload.CWD, payload.NativeID, payload.TranscriptPath)
		o.mu.Unlock()
	}
	o.mu.Lock()
	if o.reportPath != "" && !present[o.reportPath] {
		o.receipt.Consumed = true
	}
	o.mu.Unlock()
}

func (o *claudeSpoolObserver) snapshot() claudeSpoolReceipt {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.receipt
}

func (o *claudeSpoolObserver) nativeID() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.nativeSessionID
}

func (o *claudeSpoolObserver) transcript() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.transcriptPath
}

func (o *claudeSpoolObserver) rexTarget() (string, string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.rexSession, o.rexBlock
}

func (o *claudeSpoolObserver) Close() {
	o.closeOnce.Do(func() {
		close(o.stop)
		_ = o.watcher.Close()
		<-o.done
	})
}

type claudeRegistryReceipt struct {
	DatabaseReadable        bool
	NativeConversationFound bool
	PaneBound               bool
	TopicLinked             bool
	PaneID                  int64
	PaneSession             string
	PaneBlock               string
	PanePID                 int
}

func claudeRegistryBinding(path, nativeID string) claudeRegistryReceipt {
	var result claudeRegistryReceipt
	if nativeID == "" {
		return result
	}
	st, err := store.OpenReadOnly(path)
	if err != nil {
		return result
	}
	defer st.Close()
	ctx := context.Background()
	conv, found, err := st.ConversationByNative(ctx, agents.Claude, nativeID)
	if err != nil {
		return result
	}
	result.DatabaseReadable = true
	result.NativeConversationFound = found
	if !found {
		return result
	}
	pane, found, err := st.PaneByConversation(ctx, conv.ID)
	if err != nil {
		return result
	}
	result.PaneBound = found
	if found {
		result.PaneID, result.PaneSession, result.PaneBlock, result.PanePID = pane.ID, pane.Session, pane.Block, pane.PID
	}
	_, result.TopicLinked, _ = st.ThreadLinkByConversation(ctx, conv.ID)
	return result
}

type claudeFixturePane struct {
	session, block string
	process        rex.Process
	detected       bool
	runtime        agents.Runtime
	screenBytes    int
	idle           bool
}

func claudeFixtureReadyState(state string) bool {
	return state == "idle" || state == "done"
}

func claudeRules(cfg config.Config) registry.Rules {
	return registry.Rules{
		PiArgv0: cfg.Agents.PiArgv0, ClaudeArgv0: cfg.Agents.ClaudeArgv0,
		ClaudeExecGlob: cfg.Agents.ClaudeExecGlob, CodexNames: cfg.Agents.CodexNames,
	}
}

func waitClaudeFixturePane(t *testing.T, rx *rex.Client, launch claude.ManagedLaunch, project string, rules registry.Rules, timeout time.Duration) claudeFixturePane {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last claudeFixturePane
	var sessionCount, blockCount int
	var processErr, captureErr, statusErr string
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
						last.session, last.block = sessions[0].ID, blocks[0].ID
						ctx, cancel = context.WithTimeout(context.Background(), 2*time.Second)
						last.process, err = rx.Process(ctx, last.session, last.block)
						cancel()
						if err != nil {
							processErr = "unavailable"
						} else {
							last.runtime, last.detected = registry.Detect(rules, last.process.Foreground)
							ctx, cancel = context.WithTimeout(context.Background(), 2*time.Second)
							screen, err := rx.Capture(ctx, last.session, last.block)
							cancel()
							if err != nil {
								captureErr = "unavailable"
							} else {
								last.screenBytes = len(screen)
								if last.screenBytes == 0 {
									captureErr = "empty"
								}
								ctx, cancel = context.WithTimeout(context.Background(), 2*time.Second)
								statuses, err := rx.ProgramStatus(ctx, last.session, last.block)
								cancel()
								if err != nil {
									statusErr = "unavailable"
								} else {
									for _, status := range statuses {
										if status.Owner != nil && status.Owner.PID == last.process.Foreground.PID && status.State == "idle" {
											last.idle = true
											break
										}
									}
									if !last.idle {
										statusErr = "not idle for pinned PID"
									}
								}
							}
							if last.process.DirectExecutable(last.process.Foreground.PID, launch.Executable) &&
								last.process.Foreground.CWD == project && last.detected && last.runtime == agents.Claude &&
								last.screenBytes > 0 && last.idle {
								return last
							}
						}
					}
				}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("first Claude fixture gate: no unique ready owned pane; sessions=%d blocks=%d foreground_pid=%d executable_matches=%t cwd_matches_project=%t detect_claude=%t screen_bytes=%d idle_for_pid=%t process_error=%s capture_error=%s status_error=%s",
		sessionCount, blockCount, last.process.Foreground.PID, last.process.DirectExecutable(last.process.Foreground.PID, launch.Executable),
		last.process.Foreground.CWD == project, last.detected && last.runtime == agents.Claude,
		last.screenBytes, last.idle, safeError(processErr), safeError(captureErr), safeError(statusErr))
	return claudeFixturePane{}
}

func safeError(value string) string {
	if value == "" {
		return "none"
	}
	return value
}

func claudeFixturePanePinned(ctx context.Context, rx *rex.Client, pane claudeFixturePane, pid int, launch claude.ManagedLaunch, project string, rules registry.Rules) bool {
	proc, err := rx.Process(ctx, pane.session, pane.block)
	if err != nil || !proc.DirectExecutable(pid, launch.Executable) || proc.Foreground.CWD != project {
		return false
	}
	runtime, detected := registry.Detect(rules, proc.Foreground)
	return detected && runtime == agents.Claude
}

func waitClaudeHookReceipt(t *testing.T, path, nativeID, event string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if receipt, found := claudeHookReceiptForNativeSession(path, nativeID, event); found {
			if !receipt.CLIExitedSuccessfully {
				t.Fatalf("first Claude hook gate failed: %s was received but the local rex-tg hook CLI failed; hook receipts=%s",
					event, claudeHookReceiptSummary(path))
			}
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("first Claude hook gate failed: no %s receipt for the reported native session; hook receipts=%s",
		event, claudeHookReceiptSummary(path))
}

func claudeHookReceiptForNativeSession(path, nativeID string, event string) (claudeHookReceipt, bool) {
	receipts, err := readClaudeHookReceipts(path)
	if err != nil {
		return claudeHookReceipt{}, false
	}
	for _, receipt := range receipts {
		if receipt.HookNativeID != nativeID {
			continue
		}
		switch event {
		case "SessionStart":
			if receipt.HookSessionStart {
				return receipt, true
			}
		case "UserPromptSubmit":
			if receipt.HookUserPromptSubmit {
				return receipt, true
			}
		case "Stop":
			if receipt.HookStop {
				return receipt, true
			}
		}
	}
	return claudeHookReceipt{}, false
}

func claudeHookReceiptPath(home string) string {
	return filepath.Join(filepath.Dir(home), claudeHookReceiptFile)
}

func claudeFixtureTopic(t *testing.T, tg *tgtest.Server, paneID int64) int64 {
	t.Helper()
	thread := func() (int64, bool) {
		var id int64
		for _, topic := range tg.Topics(chatID) {
			if topic.Deleted {
				continue
			}
			if id != 0 {
				t.Fatalf("fixture expected one topic, found multiple live topics: %+v", tg.Topics(chatID))
			}
			id = topic.ThreadID
		}
		return id, id != 0
	}
	if id, ok := thread(); ok {
		eventually(t, 10*time.Second, "Claude topic link card", func() bool {
			return botMessageContaining(tg, chatID, id, "Linked:") != nil
		})
		return id
	}

	before := len(tg.Messages(chatID))
	tg.PushMessage(chatID, 0, ownerID, "/agents")
	var board tgtest.Message
	var openButton string
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		messages := tg.Messages(chatID)
		for _, message := range messages[min(before, len(messages)):] {
			if !message.FromBot || message.Markup == nil {
				continue
			}
			for _, row := range message.Markup.InlineKeyboard {
				for _, button := range row {
					if button.CallbackData == fmt.Sprintf("o:%d", paneID) {
						board, openButton = message, button.CallbackData
						break
					}
				}
			}
			if openButton != "" {
				break
			}
		}
		if openButton != "" {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if openButton == "" {
		t.Fatalf("/agents did not offer the exact synthetic pane %d; board_messages=%d", paneID, len(tg.Messages(chatID))-before)
	}
	if id, ok := thread(); ok {
		eventually(t, 10*time.Second, "Claude topic link card", func() bool {
			return botMessageContaining(tg, chatID, id, "Linked:") != nil
		})
		return id
	}
	tg.PushCallback(chatID, 0, ownerID, board.ID, openButton)
	eventually(t, 20*time.Second, "the topic opened from the exact /agents pane", func() bool {
		_, ok := thread()
		return ok
	})
	id, ok := thread()
	if !ok {
		t.Fatal("/agents callback did not open a Telegram topic")
	}
	eventually(t, 10*time.Second, "Claude topic link card", func() bool {
		return botMessageContaining(tg, chatID, id, "Linked:") != nil
	})
	return id
}

// TestRecreateClaudeResumesExactConversationInSameTopic uses macOS Seatbelt
// to limit the private Rex server and Claude to the local model fixture.
// On Claude Code v2.1.337 the first startup SessionStart did not link a topic;
// the test records that pre-prompt state and drives one turn only from a
// verified neutral composer before checking exact-session recreation.
//
//	REX_TG_E2E_REAL_CLAUDE=1 REX_TG_E2E_CLAUDE_BIN="$HOME/.local/bin/claude" \
//	  go test -tags=e2e ./e2e -run '^TestRecreateClaudeResumesExactConversationInSameTopic$' -timeout=140s
func TestRecreateClaudeResumesExactConversationInSameTopic(t *testing.T) {
	if os.Getenv(realClaudeOptIn) != "1" {
		t.Skipf("set %s=1 and %s to a trusted absolute native Claude executable", realClaudeOptIn, claudeNativeBinEnv)
	}
	if runtime.GOOS != "darwin" {
		t.Skip("real Claude fixture requires the macOS sandbox")
	}
	bin := os.Getenv(claudeNativeBinEnv)
	if !filepath.IsAbs(bin) {
		t.Fatalf("%s must name an absolute native Claude executable", claudeNativeBinEnv)
	}
	scratch, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home, project := filepath.Join(scratch, "home"), filepath.Join(scratch, "project")
	for _, dir := range []string{home, project, filepath.Join(home, ".claude")} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	fixture := newClaudeHTTPFixture(t)
	installClaudeForE2E(t, home, project, fixture.server.URL)
	cfg := config.Default(home)
	cfg.Rex.CLI = rexBin
	cfg.Rex.ScanInterval = config.Duration{Duration: 250 * time.Millisecond}
	cfg.InputSettings.JoinWindow = config.Duration{Duration: 100 * time.Millisecond}
	cfg.Agents.Claude.Launch = []string{claude.ManagedDirect, filepath.Join(home, ".claude"), bin}
	launch, err := claude.ResolveManagedLaunch(home, cfg.Agents.Claude.Launch)
	if err != nil {
		t.Fatalf("resolve isolated managed launch: %v", err)
	}
	cfg.Agents.ClaudeExecGlob = []string{launch.Executable}
	spoolObserver := watchClaudeSpool(t, cfg.SpoolDir(), launch.Profile, project)
	t.Cleanup(func() {
		spoolObserver.Close()
		receiptPath := claudeHookReceiptPath(home)
		evidence := inspectClaudeTranscriptEvidence(launch.Profile, project, spoolObserver.nativeID(), spoolObserver.transcript())
		t.Logf("Claude transcript identity evidence (safe booleans only): cwd_bytes=%d hook_first_failure=%q hook_receipts=%s after_test=%+v",
			len(project), claudeHookFirstTranscriptFailure(receiptPath), claudeHookReceiptSummary(receiptPath), evidence)
	})
	rx := startRexForRealClaude(t, scratch, home, fixture.server)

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
				Spool: 100 * time.Millisecond, NewAgentWait: 22 * time.Second, NewAgentPoll: 100 * time.Millisecond,
				RecreateExitWait: 10 * time.Second, LongPoll: time.Second,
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
	tg.PushMessage(chatID, 0, ownerID, "/new claude "+project)
	rules := claudeRules(cfg)
	fixturePane := waitClaudeFixturePane(t, rx, launch, project, rules, 25*time.Second)
	initialPID := fixturePane.process.Foreground.PID
	receiptPath := claudeHookReceiptPath(home)
	prePromptReceipts, err := readClaudeHookReceipts(receiptPath)
	if err != nil {
		t.Fatalf("read isolated Claude hook receipts before the first prompt: %v", err)
	}
	prePromptNativeID := spoolObserver.nativeID()
	var startupReceipt claudeHookReceipt
	startupReceiptFound := false
	for _, receipt := range prePromptReceipts {
		if receipt.HookSessionStart {
			prePromptNativeID = receipt.HookNativeID
			startupReceipt, startupReceiptFound = claudeHookReceiptForNativeSession(receiptPath, prePromptNativeID, "SessionStart")
			break
		}
	}
	prePromptRegistry := claudeRegistryBinding(cfg.DBPath(), prePromptNativeID)
	t.Logf("Claude first-turn pre-prompt evidence: SessionStart_receipt=%t SessionStart_cli_ok=%t native_session_known=%t first_hook_failure=%q hook_receipts=%s spool=%+v registry=%+v",
		startupReceiptFound, startupReceipt.CLIExitedSuccessfully, prePromptNativeID != "",
		claudeHookFirstTranscriptFailure(receiptPath), claudeHookReceiptSummary(receiptPath), spoolObserver.snapshot(), prePromptRegistry)
	if startupReceiptFound && !startupReceipt.CLIExitedSuccessfully {
		t.Fatalf("the initial Claude SessionStart hook reported failure before any prompt: %s", claudeHookReceiptSummary(receiptPath))
	}
	for _, receipt := range prePromptReceipts {
		if receipt.HookUserPromptSubmit {
			t.Fatalf("Claude already reported a user prompt before the test's fixed local turn; refusing to send it again: %s", claudeHookReceiptSummary(receiptPath))
		}
	}
	if requests := fixture.snapshot(); claudeFixturePromptRequestCount(requests) != 0 {
		t.Fatalf("the localhost model fixture already saw a request with the fixture prompt before the test prompt; refusing to submit another: %s", summarizeClaudeFixtureRequests(requests))
	}

	checkInputTarget := func(requireNeutral bool) string {
		checkCtx, checkCancel := context.WithTimeout(ctx, 2*time.Second)
		defer checkCancel()
		sessions, err := rx.Sessions(checkCtx)
		if err != nil || len(sessions) != 1 || sessions[0].ID != fixturePane.session {
			return "the private Rex server no longer has exactly the original scratch session"
		}
		blocks, err := rx.Blocks(checkCtx, fixturePane.session)
		if err != nil || len(blocks) != 1 || blocks[0].ID != fixturePane.block {
			return "the scratch session no longer has exactly the original pane"
		}
		if requireNeutral {
			screen, err := rx.Capture(checkCtx, fixturePane.session, fixturePane.block)
			if err != nil || strings.TrimSpace(screen) == "" {
				return "the current Claude screen is unavailable or empty"
			}
			if !strings.Contains(screen, "❯") {
				return "the neutral Claude composer marker is not visible"
			}
			if strings.Contains(screen, claudeFixturePrompt) {
				return "the fixed fixture prompt is already present on screen"
			}
			lowerScreen := strings.ToLower(screen)
			for _, blocked := range []string{"sign in", "trust this folder", "permission request", "esc to interrupt", "press enter to continue"} {
				if strings.Contains(lowerScreen, blocked) {
					return "Claude is showing an authentication, trust, permission, or non-neutral screen"
				}
			}
			statuses, err := rx.ProgramStatus(checkCtx, fixturePane.session, fixturePane.block)
			if err != nil {
				return "the current Claude status is unavailable"
			}
			idle := false
			for _, status := range statuses {
				if status.Owner != nil && status.Owner.PID == initialPID && status.State == "idle" {
					idle = true
					break
				}
			}
			if !idle {
				return "the exact Claude process is not idle at its composer"
			}
		}
		if !claudeFixturePanePinned(checkCtx, rx, fixturePane, initialPID, launch, project, rules) {
			return "the original direct Claude child or scratch project foreground changed"
		}
		return ""
	}
	if reason := checkInputTarget(true); reason != "" {
		t.Fatalf("refusing to type the fixed fixture prompt because initial input stability was not proven: %s; no prompt was pasted", reason)
	}
	if err := rx.Paste(ctx, fixturePane.session, fixturePane.block, claudeFixturePrompt); err != nil {
		t.Fatalf("fixture prompt paste outcome is unknown; will not retry: %v", err)
	}
	if reason := checkInputTarget(false); reason != "" {
		t.Fatalf("fixture prompt was pasted but not submitted because the target recheck failed: %s", reason)
	}
	if err := rx.SendKeys(ctx, fixturePane.session, fixturePane.block, "enter"); err != nil {
		t.Fatalf("fixture prompt Enter outcome is unknown; will not retry: %v", err)
	}
	eventually(t, 25*time.Second, "an accepted local fixture request containing the fixed prompt marker", func() bool {
		return claudeAcceptedFixturePromptRequestCount(fixture.snapshot()) > 0
	})
	var nativeID string
	eventually(t, 12*time.Second, "Claude's UserPromptSubmit hook receipt for the local turn", func() bool {
		receipts, err := readClaudeHookReceipts(receiptPath)
		if err != nil {
			return false
		}
		for _, receipt := range receipts {
			if receipt.HookUserPromptSubmit {
				if !receipt.CLIExitedSuccessfully {
					t.Fatalf("Claude UserPromptSubmit hook CLI failed: %s", claudeHookReceiptSummary(receiptPath))
				}
				nativeID = receipt.HookNativeID
				return true
			}
		}
		return false
	})
	if !claude.ValidNativeSessionID(nativeID) {
		t.Fatalf("the local Claude turn did not report a valid native session ID; hook receipts=%s", claudeHookReceiptSummary(receiptPath))
	}
	waitClaudeHookReceipt(t, receiptPath, nativeID, "UserPromptSubmit", 5*time.Second)
	waitClaudeHookReceipt(t, receiptPath, nativeID, "Stop", 20*time.Second)
	if !claudeHookEventForNativeSession(receiptPath, nativeID, "UserPromptSubmit") || !claudeHookEventForNativeSession(receiptPath, nativeID, "Stop") {
		t.Fatalf("the local Claude turn lacks successful prompt/stop hook receipts: %s", claudeHookReceiptSummary(receiptPath))
	}
	if spoolID := spoolObserver.nativeID(); spoolID != "" && spoolID != nativeID {
		t.Fatalf("the observed Claude startup spool changed native identity: spool_id_matches_prompt_id=%t", spoolID == nativeID)
	}
	transcript := filepath.Join(launch.Profile, "projects", claudeProjectDirForEvidence(project), nativeID+".jsonl")
	if observed := spoolObserver.transcript(); observed != "" {
		transcript = observed
	}
	eventually(t, 15*time.Second, "the exact native Claude transcript to contain the fixture exchange", func() bool {
		if !launch.MatchesTranscript(project, nativeID, transcript) {
			return false
		}
		body, err := os.ReadFile(transcript)
		if err != nil {
			return false
		}
		evidence, err := inspectClaudeNativeTranscript(body)
		if err == nil && evidence.FixtureUserTurns > 1 {
			t.Fatalf("native Claude transcript records %d real user turns for the single pasted fixture prompt; refusing to treat repeated terminal input as a transport retry", evidence.FixtureUserTurns)
		}
		return err == nil && evidence.FixtureUserTurns == 1 && evidence.FixtureAnswerPresent
	})

	var topic int64
	var promptBinding claudeRegistryReceipt
	eventually(t, 10*time.Second, "the native Claude prompt hook to bind the exact scratch pane", func() bool {
		promptBinding = claudeRegistryBinding(cfg.DBPath(), nativeID)
		return promptBinding.DatabaseReadable && promptBinding.NativeConversationFound && promptBinding.PaneBound
	})
	if promptBinding.PaneSession != fixturePane.session || promptBinding.PaneBlock != fixturePane.block || promptBinding.PanePID != initialPID {
		t.Fatalf("the prompt hook bound a different Rex pane than the verified scratch foreground: pane=%+v", promptBinding)
	}
	topic = claudeFixtureTopic(t, tg, promptBinding.PaneID)
	beforeCreates := len(tg.Calls("createForumTopic"))
	var oldThread store.Thread
	var oldConv store.Conversation
	var oldPane store.Pane
	bindingFailure := ""
	deadline := time.Now().Add(6 * time.Second)
	for {
		var readErr error
		oldThread, oldConv, oldPane, readErr = readPiTopicBindingErr(cfg.DBPath(), topic)
		switch {
		case readErr != nil:
			bindingFailure = fmt.Sprintf("topic binding read failed: %v", readErr)
		case oldThread.Status != store.ThreadLive:
			bindingFailure = fmt.Sprintf("thread state predicate failed: got %q", oldThread.Status)
		case oldPane.Source != store.SourceHook:
			bindingFailure = fmt.Sprintf("pane Source predicate failed: got %q", oldPane.Source)
		case !claudeFixtureReadyState(oldPane.State):
			bindingFailure = fmt.Sprintf("pane state predicate failed: got %q (want idle or done)", oldPane.State)
		default:
			bindingFailure = ""
		}
		if bindingFailure == "" {
			break
		}
		if !time.Now().Before(deadline) {
			t.Fatalf("timed out waiting for the original Claude pane binding: %s", bindingFailure)
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Logf("Claude recreate binding predicates: thread_state=%q pane_source=%q pane_state=%q", oldThread.Status, oldPane.Source, oldPane.State)
	if oldConv.Runtime != agents.Claude || oldConv.CWD != project || oldConv.NativeID != nativeID || oldConv.Transcript != transcript || oldPane.PID != initialPID {
		t.Fatalf("invalid initial managed Claude binding: conversation=%+v pane=%+v", oldConv, oldPane)
	}
	proc, err := rx.Process(ctx, oldPane.Session, oldPane.Block)
	if err != nil || !proc.DirectExecutable(oldPane.PID, launch.Executable) {
		t.Fatalf("original Claude was not the exact direct Rex child: process=%+v pane=%+v err=%v", proc, oldPane, err)
	}
	if screen, err := rx.Capture(ctx, oldPane.Session, oldPane.Block); err == nil {
		t.Logf("Claude screen before /recreate: %q", screen)
	}
	before := readClaudeFixtureTranscript(t, transcript)
	requestBaseline := fixture.snapshot()
	if claudeAcceptedFixturePromptRequestCount(requestBaseline) == 0 {
		t.Fatalf("no accepted local model request contained the fixed fixture prompt marker: %s", summarizeClaudeFixtureRequests(requestBaseline))
	}
	t.Logf("Claude local model requests before /recreate (sanitized): %s", summarizeClaudeFixtureRequests(requestBaseline))
	tg.PushMessage(chatID, topic, ownerID, "/recreate")
	eventually(t, 43*time.Second, "Claude to acknowledge exact resume in the original Telegram topic", func() bool {
		if rejected := botMessageContaining(tg, chatID, topic, "⛔ "); rejected != nil {
			t.Fatalf("managed Claude /recreate stopped: %s", rejected.Text)
		}
		return botMessageContaining(tg, chatID, topic, "Claude Code resumed the same session in a new tab") != nil
	})

	thread, conv, pane, err := readPiTopicBindingErr(cfg.DBPath(), topic)
	if err != nil {
		t.Fatal(err)
	}
	if thread.ID != oldThread.ID || thread.Status != store.ThreadLive || thread.ID == 0 || thread.MessageThreadID != topic || thread.CurrentConversationID != oldConv.ID {
		t.Fatalf("/recreate changed the topic binding: before=%+v after=%+v", oldThread, thread)
	}
	if conv.NativeID != oldConv.NativeID || conv.Transcript != oldConv.Transcript || conv.CWD != oldConv.CWD {
		t.Fatalf("/recreate changed native history: before=%+v after=%+v", oldConv, conv)
	}
	if pane.PID <= 0 || pane.PID == oldPane.PID || pane.Session != oldPane.Session || pane.Block == oldPane.Block || pane.Source != store.SourceHook {
		t.Fatalf("wanted a new hook-bound PID and block in the same Rex session: before=%+v after=%+v", oldPane, pane)
	}
	proc, err = rx.Process(ctx, pane.Session, pane.Block)
	if err != nil || !proc.DirectExecutable(pane.PID, launch.Executable) {
		t.Fatalf("resumed Claude was not the exact direct Rex child: process=%+v pane=%+v err=%v", proc, pane, err)
	}
	oldProc, err := rx.Process(ctx, oldPane.Session, oldPane.Block)
	if err != nil || oldProc.LastExit == nil || oldProc.LastExit.Code != 0 || oldProc.Foreground.PID != 0 {
		t.Fatalf("original Claude did not exit cleanly in its retained pane: process=%+v err=%v", oldProc, err)
	}
	eventually(t, 15*time.Second, "resumed Claude to return to idle without another user turn", func() bool {
		statuses, err := rx.ProgramStatus(ctx, pane.Session, pane.Block)
		if err != nil {
			return false
		}
		for _, status := range statuses {
			if status.Owner != nil && status.Owner.PID == pane.PID && claudeFixtureReadyState(status.State) {
				return true
			}
		}
		return false
	})
	after := readClaudeFixtureTranscript(t, conv.Transcript)
	if !bytes.HasPrefix(after, before) {
		t.Fatal("Claude resume did not preserve the original transcript bytes")
	}
	if topics := tg.Topics(chatID); len(topics) != 1 || topics[0].ThreadID != topic || len(tg.Calls("createForumTopic")) != beforeCreates {
		t.Fatalf("/recreate did not keep only the original Telegram topic %d: %+v", topic, topics)
	}
	requestsAfterRecreate := fixture.snapshot()
	if err := validateClaudeFixtureRequestsAfterRecreate(requestBaseline, requestsAfterRecreate); err != nil {
		t.Fatalf("local model requests after /recreate are not a verified harmless ancillary request or identical transport retry: %v; requests=%s",
			err, summarizeClaudeFixtureRequests(requestsAfterRecreate))
	}
	t.Logf("Claude local model requests after /recreate (sanitized): %s", summarizeClaudeFixtureRequests(requestsAfterRecreate))
	t.Logf("same topic %d and native session %s (%s), Claude PID %d -> %d", topic, conv.NativeID, conv.Transcript, oldPane.PID, pane.PID)
}

type claudeNativeTranscriptEvidence struct {
	FixtureUserTurns     int
	FixtureAnswerPresent bool
}

type claudeNativeTranscriptRecord struct {
	Type    string `json:"type"`
	Message struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

func inspectClaudeNativeTranscript(body []byte) (claudeNativeTranscriptEvidence, error) {
	var evidence claudeNativeTranscriptEvidence
	fixturePromptSeen := false
	for lineNumber, line := range bytes.Split(body, []byte{'\n'}) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var record claudeNativeTranscriptRecord
		if err := json.Unmarshal(line, &record); err != nil {
			return evidence, fmt.Errorf("decode native transcript record %d: %w", lineNumber+1, err)
		}
		text, complete := claudeContentText(record.Message.Content)
		if record.Type == "user" && record.Message.Role == "user" && complete && text == claudeFixturePrompt {
			evidence.FixtureUserTurns++
			fixturePromptSeen = true
		}
		if fixturePromptSeen && record.Type == "assistant" && record.Message.Role == "assistant" && strings.Contains(text, claudeFixtureReply) {
			evidence.FixtureAnswerPresent = true
		}
	}
	return evidence, nil
}

func readClaudeFixtureTranscript(t *testing.T, path string) []byte {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	evidence, err := inspectClaudeNativeTranscript(body)
	if err != nil {
		t.Fatalf("inspect native transcript %q: %v", path, err)
	}
	if evidence.FixtureUserTurns != 1 || !evidence.FixtureAnswerPresent {
		t.Fatalf("native transcript %q has %d exact user turns for the fixture prompt (want 1), fixture answer present=%t",
			path, evidence.FixtureUserTurns, evidence.FixtureAnswerPresent)
	}
	return body
}

func installClaudeForE2E(t *testing.T, home, project, fixtureURL string) {
	t.Helper()
	shim, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	shim, err = filepath.EvalSymlinks(shim)
	if err != nil {
		t.Fatal(err)
	}
	paths := install.DefaultPaths(home, shim)
	hook := program(t, "../cmd/rex-tg", "rex-tg")
	const fixtureKey = "sk-ant-" + "not-a-real-rex-fixture-key"
	writeClaudeFixtureJSON(t, paths.ClaudeSettings, map[string]any{
		"model": "claude-sonnet-4-6",
		"env": map[string]string{
			"ANTHROPIC_BASE_URL": fixtureURL, "ANTHROPIC_API_KEY": fixtureKey,
			"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1", "DISABLE_AUTOUPDATER": "1",
		},
	})
	if _, err := install.InstallClaude(paths); err != nil {
		t.Fatalf("install current hooks in the isolated Claude profile: %v", err)
	}
	route := claudeHookRoute{
		Home: home, Profile: filepath.Join(home, ".claude"), Project: project, Target: hook,
		Receipt: claudeHookReceiptPath(home),
	}
	writeClaudeFixtureJSON(t, filepath.Join(route.Profile, claudeHookRouteFile), route)
	// With CLAUDE_CONFIG_DIR set, Claude reads onboarding from inside that
	// directory and records approval using the last twenty key characters.
	writeClaudeFixtureJSON(t, filepath.Join(home, ".claude", ".claude.json"), map[string]any{
		"hasCompletedOnboarding": true, "theme": "dark", "autoUpdates": false,
		"customApiKeyResponses": map[string][]string{"approved": {fixtureKey[len(fixtureKey)-20:]}},
		"projects":              map[string]any{project: map[string]bool{"hasTrustDialogAccepted": true, "hasCompletedProjectOnboarding": true}},
	})
}

func writeClaudeFixtureJSON(t *testing.T, path string, v any) {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func startRexForRealClaude(t *testing.T, scratch, home string, fixture *httptest.Server) *rex.Client {
	t.Helper()
	if _, err := os.Stat(rexBin); err != nil {
		t.Fatalf("Rex CLI is not installed: %v", err)
	}
	// macOS limits Unix socket paths to about 104 bytes. A new private
	// directory under /tmp gives us an unoccupied socket with a short path.
	socketDir, err := os.MkdirTemp("/tmp", "rextg-claude-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })
	socketDir, err = filepath.EvalSymlinks(socketDir)
	if err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(socketDir, "rex.sock")
	addr := "unix://" + sock
	_, port, err := net.SplitHostPort(fixture.Listener.Addr().String())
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
`, "localhost:"+port, sock, filepath.Join(realHome, "Library", "Keychains"), filepath.Join(realHome, ".claude"), filepath.Join(realHome, ".claude.json"), realHome)
	emptyCfg := filepath.Join(scratch, "init.lua")
	if err := os.WriteFile(emptyCfg, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	srv := exec.Command("/usr/bin/sandbox-exec", "-p", policy, rexBin, "server", "run", "--listen", addr, "--state-dir", filepath.Join(scratch, "rex"), "--restore=false", "--config", emptyCfg)
	srv.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin:/usr/sbin:/sbin", "TERM=xterm-256color", "SHELL=/bin/sh", "ZDOTDIR=" + home, claudeExecHomeEnv + "=" + home}
	var output bytes.Buffer
	srv.Stdout, srv.Stderr = &output, &output
	srv.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := srv.Start(); err != nil {
		t.Fatalf("start network-sandboxed Rex: %v", err)
	}
	done := make(chan struct{})
	go func() { _ = srv.Wait(); close(done) }()
	t.Cleanup(func() {
		_ = syscall.Kill(-srv.Process.Pid, syscall.SIGTERM)
		select {
		case <-done:
		case <-time.After(4 * time.Second):
			_ = syscall.Kill(-srv.Process.Pid, syscall.SIGKILL)
			<-done
		}
		if t.Failed() {
			t.Logf("isolated Rex server output:\n%s", nonInfo(output.String()))
		}
	})
	rx := rex.New(rexBin, rex.WithServer(addr))
	eventually(t, 8*time.Second, "private Rex socket to report the owned server PID and no sessions", func() bool {
		select {
		case <-done:
			t.Fatal("network-sandboxed Rex stopped before accepting connections")
		default:
		}
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer cancel()
		who, err := rx.Whoami(ctx)
		return err == nil && who.PID == srv.Process.Pid && strings.HasSuffix(who.Endpoint, sock) && who.SessionCount == 0
	})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		who, err := rx.Whoami(ctx)
		if err != nil || who.PID != srv.Process.Pid || !strings.HasSuffix(who.Endpoint, sock) {
			return
		}
		sessions, _ := rx.Sessions(ctx)
		for _, session := range sessions {
			if t.Failed() {
				blocks, _ := rx.Blocks(ctx, session.ID)
				for _, block := range blocks {
					screen, err := rx.Capture(ctx, session.ID, block.ID)
					t.Logf("private Claude pane %s: %q (capture error: %v)", block.ID, screen, err)
				}
			}
			cmd := exec.CommandContext(ctx, rexBin, "--autostart=false", "-S", addr, "kill", session.ID)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("close private Rex session %s: %v: %s", session.ID, err, out)
			}
		}
	})
	return rx
}

type claudeFixtureRequestSummary struct {
	Model                     string
	Category                  string
	MessageRoles              []string
	LatestUserIsFixturePrompt bool
	FixturePromptInMessages   bool
	Stream                    bool
	IdenticalRetryOf          int
	bodyDigest                [32]byte
}

type claudeFixtureMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

type claudeFixtureRequest struct {
	Model    string                 `json:"model"`
	Messages []claudeFixtureMessage `json:"messages"`
	Stream   bool                   `json:"stream"`
}

type claudeHTTPFixture struct {
	server   *httptest.Server
	mu       sync.Mutex
	requests []claudeFixtureRequestSummary
}

func (f *claudeHTTPFixture) snapshot() []claudeFixtureRequestSummary {
	f.mu.Lock()
	defer f.mu.Unlock()
	requests := append([]claudeFixtureRequestSummary(nil), f.requests...)
	for i := range requests {
		requests[i].MessageRoles = append([]string(nil), requests[i].MessageRoles...)
	}
	return requests
}

func (f *claudeHTTPFixture) record(body []byte) (claudeFixtureRequestSummary, bool) {
	var request claudeFixtureRequest
	summary := claudeFixtureRequestSummary{bodyDigest: sha256.Sum256(body)}
	if err := json.Unmarshal(body, &request); err != nil || request.Model == "" || len(request.Messages) == 0 {
		summary.Category = "invalid"
	} else {
		summary.Model = request.Model
		summary.Stream = request.Stream
		var latestUserText string
		latestUserComplete := false
		for _, message := range request.Messages {
			summary.MessageRoles = append(summary.MessageRoles, message.Role)
			text, complete := claudeContentText(message.Content)
			if strings.Contains(text, claudeFixturePrompt) {
				summary.FixturePromptInMessages = true
			}
			if message.Role == "user" {
				latestUserText, latestUserComplete = text, complete
			}
		}
		summary.LatestUserIsFixturePrompt = latestUserComplete && latestUserText == claudeFixturePrompt
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	for i, previous := range f.requests {
		if previous.bodyDigest == summary.bodyDigest {
			summary.IdenticalRetryOf = i + 1
			break
		}
	}
	switch {
	case summary.Category == "invalid":
	case summary.LatestUserIsFixturePrompt && summary.IdenticalRetryOf != 0:
		summary.Category = "identical-transport-retry"
	case summary.LatestUserIsFixturePrompt:
		summary.Category = "fixture-turn"
	case summary.FixturePromptInMessages:
		summary.Category = "fixture-in-history"
	default:
		summary.Category = "ancillary"
	}
	f.requests = append(f.requests, summary)
	return summary, summary.Category != "invalid"
}

func claudeContentText(content json.RawMessage) (string, bool) {
	var text string
	if len(content) != 0 && json.Unmarshal(content, &text) == nil {
		return text, true
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if len(content) == 0 || json.Unmarshal(content, &blocks) != nil {
		return "", false
	}
	var joined strings.Builder
	complete := true
	for _, block := range blocks {
		if block.Type != "text" {
			complete = false
			continue
		}
		joined.WriteString(block.Text)
	}
	return joined.String(), complete
}

func claudeFixturePromptRequestCount(requests []claudeFixtureRequestSummary) int {
	count := 0
	for _, request := range requests {
		if request.LatestUserIsFixturePrompt {
			count++
		}
	}
	return count
}

func claudeAcceptedFixturePromptRequestCount(requests []claudeFixtureRequestSummary) int {
	count := 0
	for _, request := range requests {
		if request.Stream && request.Category != "invalid" && request.FixturePromptInMessages {
			count++
		}
	}
	return count
}

func summarizeClaudeFixtureRequests(requests []claudeFixtureRequestSummary) string {
	if len(requests) == 0 {
		return "none"
	}
	parts := make([]string, 0, len(requests))
	for i, request := range requests {
		parts = append(parts, fmt.Sprintf("#%d(model=%q,category=%s,roles=%v,latest_user_fixture=%t,prompt_in_messages=%t,stream=%t,retry_of=%d)",
			i+1, request.Model, request.Category, request.MessageRoles, request.LatestUserIsFixturePrompt,
			request.FixturePromptInMessages, request.Stream, request.IdenticalRetryOf))
	}
	return strings.Join(parts, "; ")
}

func validateClaudeFixtureRequestsAfterRecreate(before, after []claudeFixtureRequestSummary) error {
	if len(after) < len(before) {
		return fmt.Errorf("request history shrank from %d to %d", len(before), len(after))
	}
	for i := range before {
		if before[i].bodyDigest != after[i].bodyDigest {
			return fmt.Errorf("request history changed at index %d", i+1)
		}
	}
	for i, request := range after[len(before):] {
		switch {
		case request.Category == "ancillary" && !request.FixturePromptInMessages && !request.LatestUserIsFixturePrompt &&
			!claudeFixtureRequestHasRole(request, "user"):
			// No user-role message or prompt content means this cannot be another terminal user turn.
		case request.Category == "identical-transport-retry" && request.LatestUserIsFixturePrompt &&
			request.FixturePromptInMessages && request.IdenticalRetryOf > 0 && request.IdenticalRetryOf <= len(before) &&
			request.bodyDigest == before[request.IdenticalRetryOf-1].bodyDigest:
			// Byte-identical payload plus a single native user turn distinguishes a transport retry from a new send.
		default:
			return fmt.Errorf("request %d after the pre-recreate baseline is not a verified harmless request (category=%s, latest_user_fixture=%t, prompt_in_messages=%t, retry_of=%d)",
				len(before)+i+1, request.Category, request.LatestUserIsFixturePrompt, request.FixturePromptInMessages, request.IdenticalRetryOf)
		}
	}
	return nil
}

func claudeFixtureRequestHasRole(request claudeFixtureRequestSummary, role string) bool {
	for _, messageRole := range request.MessageRoles {
		if messageRole == role {
			return true
		}
	}
	return false
}

func newClaudeHTTPFixture(t *testing.T) *claudeHTTPFixture {
	t.Helper()
	f := &claudeHTTPFixture{}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/messages" {
			http.Error(w, "not a local messages request", http.StatusNotFound)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "could not read local messages request", http.StatusBadRequest)
			return
		}
		summary, valid := f.record(body)
		if !valid || !summary.Stream {
			http.Error(w, "not a valid streamed local messages request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		writeClaudeFixtureEvent(w, "message_start", map[string]any{"message": map[string]any{
			"id": "msg_recreate_fixture", "type": "message", "role": "assistant", "model": summary.Model,
			"content": []any{}, "stop_reason": nil, "stop_sequence": nil, "usage": map[string]int{"input_tokens": 1, "output_tokens": 0},
		}})
		writeClaudeFixtureEvent(w, "content_block_start", map[string]any{"index": 0, "content_block": map[string]string{"type": "text", "text": ""}})
		writeClaudeFixtureEvent(w, "content_block_delta", map[string]any{"index": 0, "delta": map[string]string{"type": "text_delta", "text": claudeFixtureReply}})
		writeClaudeFixtureEvent(w, "content_block_stop", map[string]any{"index": 0})
		writeClaudeFixtureEvent(w, "message_delta", map[string]any{"delta": map[string]any{"stop_reason": "end_turn", "stop_sequence": nil}, "usage": map[string]int{"output_tokens": 1}})
		writeClaudeFixtureEvent(w, "message_stop", map[string]any{})
	}))
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("Claude local model requests (sanitized): %s", summarizeClaudeFixtureRequests(f.snapshot()))
		}
	})
	t.Cleanup(f.server.Close)
	return f
}

func writeClaudeFixtureEvent(w http.ResponseWriter, event string, data map[string]any) {
	data["type"] = event
	body, _ := json.Marshal(data)
	_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, body)
}

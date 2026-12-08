//go:build e2e

package e2e

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"rex-tg/internal/rex"
)

const (
	codexFixtureModel  = "gpt-5.5"
	codexFixturePrompt = "Reply with exactly rex-codex-native-history-marker and do not use tools."
	codexFixtureAnswer = "rex-codex-native-history-marker"
)

// TestCodexResumesNativeSessionOffline verifies the installed Codex CLI can
// create a native session from one local fixture response, then resume that
// exact session twice without network access.
// Run with REX_TG_E2E_REAL_CODEX=1 go test -tags=e2e ./e2e -run '^TestCodexResumesNativeSessionOffline$' -timeout 2m.
func TestCodexResumesNativeSessionOffline(t *testing.T) {
	if os.Getenv("REX_TG_E2E_REAL_CODEX") != "1" {
		t.Skip("set REX_TG_E2E_REAL_CODEX=1 to run installed Codex lifecycle test")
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

	scratch, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home, project := filepath.Join(scratch, "home"), filepath.Join(scratch, "project")
	codexHome := filepath.Join(home, ".codex")
	for _, dir := range []string{home, project, codexHome} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}

	fixture := newCodexResponsesFixture(t)
	port := codexFixturePort(t, fixture)
	writeCodexProviderConfig(t, codexHome, port)

	userHome, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	resumePolicy := codexSeatbeltPolicy(userHome, "")
	nativeID := seedNativeCodexSession(t, sandbox, bin, home, codexHome, project, fixture, port)

	rexDir, err := os.MkdirTemp("/tmp", "rex-codex-")
	if err != nil {
		t.Fatalf("create short isolated Rex directory: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(rexDir) })
	sock := filepath.Join(rexDir, "rex.sock")
	rexEnv := []string{"HOME=" + home, "CODEX_HOME=" + codexHome, "PATH=" + os.Getenv("PATH"), "TERM=xterm-256color", "TMPDIR=" + os.TempDir()}
	rexConfig := filepath.Join(rexDir, "rex.toml")
	if err := os.WriteFile(rexConfig, nil, 0600); err != nil {
		t.Fatalf("write empty isolated Rex config: %v", err)
	}
	server := exec.Command(rexBin, "server", "run", "--listen", "unix://"+sock,
		"--state-dir", filepath.Join(home, "rex-state"), "--config", rexConfig)
	server.Env = rexEnv
	var serverStderr strings.Builder
	server.Stderr = &serverStderr
	server.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := server.Start(); err != nil {
		t.Fatalf("start isolated Rex: %v", err)
	}
	serverDone := make(chan struct{})
	var serverErr error
	go func() {
		serverErr = server.Wait()
		close(serverDone)
	}()
	serverEndpoint := "unix://" + sock
	rx := rex.New(rexBin, rex.WithServer(serverEndpoint))
	t.Cleanup(func() {
		pid := server.Process.Pid
		_ = syscall.Kill(-pid, syscall.SIGTERM)
		select {
		case <-serverDone:
		case <-time.After(3 * time.Second):
			_ = syscall.Kill(-pid, syscall.SIGKILL)
			select {
			case <-serverDone:
			case <-time.After(3 * time.Second):
				t.Errorf("isolated Rex server process %d did not exit after SIGKILL", pid)
			}
		}

		groupDeadline := time.Now().Add(2 * time.Second)
		groupKilled := false
		for {
			err := syscall.Kill(-pid, 0)
			if errors.Is(err, syscall.ESRCH) {
				break
			}
			if err != nil && !errors.Is(err, syscall.EPERM) {
				t.Errorf("check isolated Rex process group %d cleanup: %v", pid, err)
				break
			}
			if !time.Now().Before(groupDeadline) {
				if groupKilled {
					t.Errorf("isolated Rex process group %d remained after SIGKILL", pid)
					break
				}
				_ = syscall.Kill(-pid, syscall.SIGKILL)
				groupKilled = true
				groupDeadline = time.Now().Add(2 * time.Second)
				continue
			}
			time.Sleep(50 * time.Millisecond)
		}

		probeCtx, probeCancel := context.WithTimeout(context.Background(), time.Second)
		defer probeCancel()
		if who, err := rx.Whoami(probeCtx); err == nil {
			t.Errorf("isolated Rex server still answers after shutdown: pid=%d endpoint=%q", who.PID, who.Endpoint)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	deadline := time.Now().Add(15 * time.Second)
	for {
		who, err := rx.Whoami(ctx)
		if err == nil && who.PID == server.Process.Pid && who.Endpoint == serverEndpoint && who.SessionCount == 0 {
			break
		}
		select {
		case <-serverDone:
			t.Fatalf("isolated Rex server exited before ready: %v; stderr: %s", serverErr, serverStderr.String())
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("isolated Rex server did not become ready; stderr: %s", serverStderr.String())
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cleanupCancel()

		who, err := rx.Whoami(cleanupCtx)
		if err != nil {
			select {
			case <-serverDone:
				return
			default:
				t.Errorf("verify isolated Rex server ownership before session cleanup: %v", err)
				return
			}
		}
		if who.PID != server.Process.Pid || who.Endpoint != serverEndpoint {
			t.Errorf("refusing session cleanup on non-owned Rex server: pid=%d endpoint=%q; want pid=%d endpoint=%q",
				who.PID, who.Endpoint, server.Process.Pid, serverEndpoint)
			return
		}
		sessions, err := rx.Sessions(cleanupCtx)
		if err != nil {
			t.Errorf("enumerate sessions on owned isolated Rex server: %v", err)
			return
		}
		for _, session := range sessions {
			if session.ID == "" {
				t.Errorf("refusing to close isolated Rex session with an empty ID")
				continue
			}
			cmd := exec.CommandContext(cleanupCtx, rexBin, "--autostart=false", "-S", serverEndpoint, "kill", session.ID)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("close owned isolated Rex session %s: %v: %s", session.ID, err, strings.TrimSpace(string(out)))
			}
		}

		for {
			sessions, err = rx.Sessions(cleanupCtx)
			if err != nil {
				t.Errorf("verify owned isolated Rex sessions closed: %v", err)
				return
			}
			if len(sessions) == 0 {
				return
			}
			select {
			case <-cleanupCtx.Done():
				t.Errorf("owned isolated Rex sessions remain after bounded cleanup: %v", sessions)
				return
			case <-time.After(100 * time.Millisecond):
			}
		}
	})
	resume := func() (rex.Started, error) {
		return rx.NewSession(ctx, "codex-e2e", rex.Tab{Label: "Codex", CWD: project,
			Command: []string{sandbox, "-p", resumePolicy, bin, "resume", "--no-daemon", nativeID, "--no-alt-screen"}, KeepOpen: true})
	}
	redactScreen := strings.NewReplacer(project, "<project>", home, "<home>", rexDir, "<rex>")
	sanitizeScreen := func(screen string) string {
		return redactScreen.Replace(strings.TrimSpace(screen))
	}
	isCodex := func(proc rex.Process) bool {
		fg := proc.Foreground
		return fg.PID > 0 && (fg.Name == "codex" || filepath.Base(fg.Argv0) == "codex")
	}
	waitForResume := func(label string, pane rex.Started, previousPID int) int {
		t.Helper()
		if pane.SessionID == "" || pane.BlockID == "" {
			t.Fatalf("%s Codex pane did not appear in isolated Rex", label)
		}
		waitCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		tick := time.NewTicker(250 * time.Millisecond)
		defer tick.Stop()
		var lastScreen string
		for {
			screen, captureErr := rx.Capture(waitCtx, pane.SessionID, pane.BlockID)
			if captureErr == nil && strings.TrimSpace(screen) != "" {
				lastScreen = sanitizeScreen(screen)
			}
			proc, procErr := rx.Process(waitCtx, pane.SessionID, pane.BlockID)
			if waitCtx.Err() == nil && captureErr == nil && procErr == nil && isCodex(proc) &&
				proc.Foreground.PID != previousPID && codexOfflineResumeReady(screen) {
				evidence := strings.Split(strings.TrimRight(screen, "\r\n"), "\n")
				if len(evidence) > 8 {
					evidence = evidence[len(evidence)-8:]
				}
				t.Logf("%s Codex neutral composer: %q", label, sanitizeScreen(strings.Join(evidence, "\n")))
				return proc.Foreground.PID
			}
			select {
			case <-waitCtx.Done():
				t.Fatalf("%s Codex resume did not reach a neutral composer with the replay marker: screen=%q capture_err=%v foreground_pid=%d process_err=%v",
					label, lastScreen, captureErr, proc.Foreground.PID, procErr)
			case <-tick.C:
			}
		}
	}
	quit := func(label string, pane rex.Started, pid int) {
		t.Helper()
		checkForeground := func() {
			t.Helper()
			proc, err := rx.Process(ctx, pane.SessionID, pane.BlockID)
			if err != nil || !isCodex(proc) || proc.Foreground.PID != pid {
				t.Fatalf("%s Codex foreground changed during quit: foreground_pid=%d err=%v", label, proc.Foreground.PID, err)
			}
		}
		checkForeground()
		if err := rx.Paste(ctx, pane.SessionID, pane.BlockID, "/quit"); err != nil {
			t.Fatalf("paste %s Codex quit command: %v", label, err)
		}
		// Observe the native command-completion layout before Enter. This screen
		// is evidence for the daemon's fail-closed /quit selector, not a guess.
		pasteCtx, pasteCancel := context.WithTimeout(ctx, 2*time.Second)
		defer pasteCancel()
		var quitScreen string
		for {
			screen, captureErr := rx.Capture(pasteCtx, pane.SessionID, pane.BlockID)
			proc, processErr := rx.Process(pasteCtx, pane.SessionID, pane.BlockID)
			if captureErr == nil && strings.Contains(screen, "/quit") && processErr == nil &&
				isCodex(proc) && proc.Foreground.PID == pid {
				quitScreen = screen
				break
			}
			select {
			case <-pasteCtx.Done():
				t.Fatalf("%s Codex /quit paste did not show a checked command screen: screen=%q capture_err=%v process_err=%v",
					label, sanitizeScreen(screen), captureErr, processErr)
			case <-time.After(25 * time.Millisecond):
			}
		}
		evidence := strings.Split(strings.TrimRight(quitScreen, "\r\n"), "\n")
		if len(evidence) > 8 {
			evidence = evidence[len(evidence)-8:]
		}
		t.Logf("%s Codex /quit screen before Enter: %q", label, sanitizeScreen(strings.Join(evidence, "\n")))
		checkForeground()
		if err := rx.SendKeys(ctx, pane.SessionID, pane.BlockID, "enter"); err != nil {
			t.Fatalf("submit %s Codex quit command: %v", label, err)
		}
		waitCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		tick := time.NewTicker(100 * time.Millisecond)
		defer tick.Stop()
		for {
			proc, err := rx.Process(waitCtx, pane.SessionID, pane.BlockID)
			if err == nil && proc.LastExit != nil && proc.Foreground.PID == 0 {
				if proc.LastExit.Code == 0 && proc.LastExit.Error == "" {
					return
				}
				screen, captureErr := rx.Capture(ctx, pane.SessionID, pane.BlockID)
				t.Fatalf("%s Codex quit failed: exit=%+v screen=%q capture_err=%v", label, *proc.LastExit, sanitizeScreen(screen), captureErr)
			}
			select {
			case <-waitCtx.Done():
				screen, captureErr := rx.Capture(ctx, pane.SessionID, pane.BlockID)
				t.Fatalf("%s Codex quit did not report a successful exit: foreground_pid=%d process_err=%v screen=%q capture_err=%v",
					label, proc.Foreground.PID, err, sanitizeScreen(screen), captureErr)
			case <-tick.C:
			}
		}
	}

	first, err := resume()
	if err != nil {
		t.Fatalf("launch exact Codex resume for native session %s: %v", nativeID, err)
	}
	firstPID := waitForResume("first", first, 0)
	quit("first", first, firstPID)

	second, err := resume()
	if err != nil {
		t.Fatalf("resume exact Codex session a second time: %v", err)
	}
	secondPID := waitForResume("second", second, firstPID)
	quit("second", second, secondPID)
	t.Logf("Codex resumed native session %s in distinct PIDs %d and %d, both with a successful /quit and all-network denial",
		nativeID, firstPID, secondPID)
}

func codexFixturePort(t *testing.T, fixture *codexResponsesFixture) string {
	t.Helper()
	_, port, err := net.SplitHostPort(fixture.server.Listener.Addr().String())
	if err != nil {
		t.Fatalf("read local Responses fixture port: %v", err)
	}
	return port
}

func writeCodexProviderConfig(t *testing.T, codexHome, port string) {
	t.Helper()
	config := fmt.Sprintf(`model = %q
model_provider = "rex-e2e"
approval_policy = "never"
sandbox_mode = "read-only"
check_for_update_on_startup = false

[model_providers.rex-e2e]
name = "rex-e2e"
base_url = "http://localhost:%s/v1"
wire_api = "responses"
requires_openai_auth = false
`, codexFixtureModel, port)
	if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(config), 0600); err != nil {
		t.Fatalf("write isolated Codex provider config: %v", err)
	}
}

func disableCodexTUIFixtureMCP(t *testing.T, bin, home, codexHome, port string) {
	t.Helper()
	configPath := filepath.Join(codexHome, "config.toml")
	mcpURL := "http://127.0.0.1:" + port + "/mcp"
	file, err := os.OpenFile(configPath, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("open isolated Codex config to disable codex_tui MCP: %v", err)
	}
	if _, err := fmt.Fprintf(file, "\n[mcp_servers.codex_tui]\nurl = %q\nenabled = false\n", mcpURL); err != nil {
		_ = file.Close()
		t.Fatalf("write isolated codex_tui MCP disablement: %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("close isolated Codex config after MCP disablement: %v", err)
	}

	cmd := exec.Command(bin, "mcp", "list", "--json")
	cmd.Env = []string{
		"HOME=" + home, "CODEX_HOME=" + codexHome,
		"PATH=/opt/homebrew/bin:/usr/bin:/bin:/usr/sbin:/sbin", "TERM=xterm-256color", "TMPDIR=" + os.TempDir(),
	}
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("Codex did not load the isolated MCP config using mcp list --json: %v: %s",
			err, redactCodexPaths(string(output), home, codexHome))
	}
	var servers []struct {
		Name      string `json:"name"`
		Enabled   bool   `json:"enabled"`
		Transport struct {
			Type string `json:"type"`
			URL  string `json:"url"`
		} `json:"transport"`
	}
	if err := json.Unmarshal(output, &servers); err != nil {
		t.Fatalf("decode selected isolated Codex MCP config: %v: %s", err, strings.TrimSpace(string(output)))
	}
	if len(servers) != 1 || servers[0].Name != "codex_tui" || servers[0].Enabled ||
		servers[0].Transport.Type != "streamable_http" || servers[0].Transport.URL != mcpURL {
		t.Fatalf("Codex selected MCP config = %s, want only codex_tui disabled at %q",
			strings.TrimSpace(string(output)), mcpURL)
	}
}

func seedNativeCodexSession(t *testing.T, sandbox, bin, home, codexHome, project string, fixture *codexResponsesFixture, port string) string {
	t.Helper()
	userHome, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	policy := codexSeatbeltPolicy(userHome, "localhost:"+port)
	env := []string{
		"HOME=" + home,
		"CODEX_HOME=" + codexHome,
		"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
		"XDG_DATA_HOME=" + filepath.Join(home, ".local", "share"),
		"PATH=/opt/homebrew/bin:/usr/bin:/bin:/usr/sbin:/sbin",
		"TERM=xterm-256color",
		"TMPDIR=" + os.TempDir(),
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, sandbox, "-p", policy, bin,
		"exec", "--json", "--skip-git-repo-check", "-C", project,
		"--sandbox", "read-only", codexFixturePrompt)
	cmd.Dir, cmd.Env = project, env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("create native Codex session through the localhost fixture: %v; stderr=%q; fixture_requests=%d",
			err, redactCodexPaths(stderr.String(), home, project), fixture.requests.Load())
	}
	nativeID, eventTypes, err := nativeCodexSessionID(stdout.Bytes())
	if err != nil {
		t.Fatalf("Codex JSON did not report its native session id: %v; event_types=%v; stderr=%q",
			err, eventTypes, redactCodexPaths(stderr.String(), home, project))
	}
	if got := fixture.requests.Load(); got != 1 || !fixture.promptAccepted.Load() {
		t.Fatalf("native session creation did not use exactly one accepted fixed prompt request: requests=%d prompt_accepted=%t",
			got, fixture.promptAccepted.Load())
	}
	t.Logf("Codex JSON reported native session %s after one local no-tool fixture response", nativeID)
	return nativeID
}

type codexResponsesFixture struct {
	server         *httptest.Server
	requests       atomic.Int32
	promptAccepted atomic.Bool
}

func newCodexResponsesFixture(t *testing.T) *codexResponsesFixture {
	t.Helper()
	fixture := &codexResponsesFixture{}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/responses" {
			http.NotFound(w, r)
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil || !strings.Contains(string(body), codexFixturePrompt) {
			http.Error(w, "expected the fixed Codex fixture prompt", http.StatusBadRequest)
			return
		}
		fixture.requests.Add(1)
		fixture.promptAccepted.Store(true)
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "streaming is unavailable", http.StatusInternalServerError)
			return
		}
		message := map[string]any{
			"id": "msg_rex_codex_e2e", "type": "message", "status": "completed", "role": "assistant", "phase": "final_answer",
			"content": []any{map[string]any{"type": "output_text", "text": codexFixtureAnswer, "annotations": []any{}}},
		}
		response := map[string]any{
			"id": "resp_rex_codex_e2e", "object": "response", "created_at": 1,
			"status": "completed", "model": codexFixtureModel, "output": []any{message},
			"usage": map[string]any{"input_tokens": 1, "output_tokens": 1, "total_tokens": 2},
		}
		events := []map[string]any{
			{"type": "response.created", "response": map[string]any{"id": "resp_rex_codex_e2e", "object": "response", "created_at": 1, "status": "in_progress", "model": codexFixtureModel, "output": []any{}}},
			{"type": "response.in_progress", "response": map[string]any{"id": "resp_rex_codex_e2e", "object": "response", "created_at": 1, "status": "in_progress", "model": codexFixtureModel, "output": []any{}}},
			{"type": "response.output_item.added", "output_index": 0, "item": map[string]any{"id": "msg_rex_codex_e2e", "type": "message", "status": "in_progress", "role": "assistant", "content": []any{}}},
			{"type": "response.content_part.added", "item_id": "msg_rex_codex_e2e", "output_index": 0, "content_index": 0, "part": map[string]any{"type": "output_text", "text": ""}},
			{"type": "response.output_text.delta", "item_id": "msg_rex_codex_e2e", "output_index": 0, "content_index": 0, "delta": codexFixtureAnswer},
			{"type": "response.output_text.done", "item_id": "msg_rex_codex_e2e", "output_index": 0, "content_index": 0, "text": codexFixtureAnswer},
			{"type": "response.content_part.done", "item_id": "msg_rex_codex_e2e", "output_index": 0, "content_index": 0, "part": map[string]any{"type": "output_text", "text": codexFixtureAnswer}},
			{"type": "response.output_item.done", "output_index": 0, "item": message},
			{"type": "response.completed", "response": response},
		}
		for _, event := range events {
			data, err := json.Marshal(event)
			if err != nil {
				return
			}
			if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event["type"], data); err != nil {
				return
			}
			flusher.Flush()
		}
	})
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for local Codex Responses fixture: %v", err)
	}
	fixture.server = httptest.NewUnstartedServer(handler)
	fixture.server.Listener = listener
	fixture.server.Start()
	t.Cleanup(fixture.server.Close)
	return fixture
}

func codexSeatbeltPolicy(userHome, allowedTCP string) string {
	policy := fmt.Sprintf(`(version 1)
(allow default)
(deny network*)
(deny file-read* (subpath %q))
(deny file-write* (subpath %q))
`, userHome, userHome)
	if allowedTCP != "" {
		policy += fmt.Sprintf("(allow network-outbound (remote tcp %q))\n", allowedTCP)
	}
	return policy
}

func nativeCodexSessionID(output []byte) (string, []string, error) {
	scanner := bufio.NewScanner(bytes.NewReader(output))
	scanner.Buffer(make([]byte, 4096), 1<<20)
	var eventTypes []string
	for scanner.Scan() {
		var event struct {
			Type     string `json:"type"`
			ThreadID string `json:"thread_id"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
			continue
		}
		if event.Type != "" {
			eventTypes = append(eventTypes, event.Type)
		}
		if event.Type == "thread.started" && event.ThreadID != "" {
			return event.ThreadID, eventTypes, nil
		}
	}
	if err := scanner.Err(); err != nil {
		return "", eventTypes, fmt.Errorf("read Codex JSON event stream: %w", err)
	}
	return "", eventTypes, fmt.Errorf("no thread.started event with thread_id")
}

func redactCodexPaths(text string, paths ...string) string {
	replacements := make([]string, 0, len(paths)*2)
	for _, path := range paths {
		if path != "" {
			replacements = append(replacements, path, "<scratch>")
		}
	}
	return strings.NewReplacer(replacements...).Replace(strings.TrimSpace(text))
}

func codexOfflineResumeReady(screen string) bool {
	lower := strings.ToLower(screen)
	for _, blocked := range []string{"resuming session", "esc to interrupt", "sign in", "trust", "setup", "authentication", "update available"} {
		if strings.Contains(lower, blocked) {
			return false
		}
	}
	// A replayed answer must precede the empty composer's known placeholder.
	replay := false
	for line := range strings.SplitSeq(screen, "\n") {
		switch strings.TrimSpace(line) {
		case "› Ask Codex to do anything", "› Ask a follow-up question":
			return replay
		}
		replay = replay || strings.Contains(line, codexFixtureAnswer)
	}
	return false
}

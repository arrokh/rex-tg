//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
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

	"rex-tg/internal/config"
	"rex-tg/internal/daemon"
	"rex-tg/internal/install"
	"rex-tg/internal/rex"
	"rex-tg/internal/store"
	"rex-tg/internal/telegram/tgtest"
)

const (
	realPiOptIn     = "REX_TG_E2E_REAL_PI"
	keepOpenOptIn   = "REX_TG_E2E_REAL_PI_KEEP_OPEN"
	piFixturePrompt = "Reply with the local fixture marker."
	piFixtureReply  = "Pi answered from the localhost fixture."
)

// TestRecreatePiResumesExactConversationInSameTopic exercises /recreate with
// the installed Pi CLI, an isolated Rex server, and a local-only model fixture.
// Run it with REX_TG_E2E_REAL_PI=1 go test -tags=e2e ./e2e -run '^TestRecreatePiResumesExactConversationInSameTopic$'.
func TestRecreatePiResumesExactConversationInSameTopic(t *testing.T) {
	if os.Getenv(realPiOptIn) != "1" {
		t.Skipf("set %s=1 to run the real Pi integration test", realPiOptIn)
	}
	piBin, err := exec.LookPath("pi")
	if err != nil {
		t.Skip("real Pi CLI is not installed")
	}
	piBin, err = filepath.Abs(piBin)
	if err != nil {
		t.Fatalf("resolve real Pi CLI: %v", err)
	}

	home := t.TempDir()
	piDir := filepath.Join(home, "pi-agent")
	project, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("resolve isolated project folder: %v", err)
	}
	cfg := config.Default(home)
	cfg.Rex.CLI = rexBin
	cfg.Rex.ScanInterval = config.Duration{Duration: 250 * time.Millisecond}
	cfg.Display.ProgressDelay = config.Duration{Duration: 200 * time.Millisecond}
	cfg.Display.ProgressEditInterval = config.Duration{Duration: 200 * time.Millisecond}
	cfg.InputSettings.JoinWindow = config.Duration{Duration: 100 * time.Millisecond}
	cfg.InputSettings.JoinWindowLong = config.Duration{Duration: 200 * time.Millisecond}
	cfg.InputSettings.BusyAfterTyping = config.Duration{Duration: 250 * time.Millisecond}
	cfg.Agents.Pi.Launch = []string{
		piBin, "--offline", "--approve", "--no-tools", "--no-mcp", "--no-skills",
		"--no-context-files", "--no-prompt-templates", "--no-themes", "--model", "rex-e2e/recreate-fixture",
	}

	fixture := newPiHTTPFixture(t)
	installPiForE2E(t, home, piDir, cfg.LiveDir())
	writePiFixtureConfig(t, piDir, fixture.server.URL)
	sock := startRexForRealPi(t, home, piDir)

	tg := tgtest.New(t)
	t.Cleanup(func() {
		if t.Failed() {
			logChat(t, tg, chatID)
		}
	})
	if err := os.MkdirAll(cfg.State.Dir, 0o700); err != nil {
		t.Fatalf("create isolated rex-tg state: %v", err)
	}
	st, err := store.Open(cfg.DBPath())
	if err != nil {
		t.Fatalf("open isolated store: %v", err)
	}
	code, err := daemon.NewPairingCode(context.Background(), st, time.Now())
	if err != nil {
		_ = st.Close()
		t.Fatalf("create pairing code: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("close pairing store: %v", err)
	}

	rxCLI := rexBin
	if os.Getenv(keepOpenOptIn) == "1" {
		rxCLI = keepOpenRexWrapper(t, rexBin)
	}

	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() {
		runDone <- daemon.Run(ctx, daemon.Options{
			Config: cfg, Token: tg.Token(), Home: home,
			Logger: slog.New(slog.NewTextHandler(&tlog{t: t}, &slog.HandlerOptions{Level: slog.LevelDebug})),
			Rex:    rex.New(rxCLI, rex.WithServer("unix://"+sock)), Telegram: tg.Client(),
			Timing: daemon.Timing{
				Tick: 50 * time.Millisecond, Prep: 100 * time.Millisecond, TailPoll: 100 * time.Millisecond,
				Spool: 100 * time.Millisecond, NewAgentWait: 35 * time.Second, NewAgentPoll: 100 * time.Millisecond,
				RecreateExitWait: 12 * time.Second,
			},
		})
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-runDone:
			if err != nil {
				t.Errorf("daemon stopped with error: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Error("daemon did not stop within 10s of cancellation")
		}
	})

	tg.PushMessage(chatID, 0, ownerID, "/start "+code)
	piEventually(t, 15*time.Second, "Telegram pairing confirmation", func() bool {
		return botMessageContaining(tg, chatID, 0, "Paired") != nil
	})
	tg.PushMessage(chatID, 0, ownerID, "/new pi "+project)
	topic := waitTopics(t, tg, 1)
	piEventually(t, 35*time.Second, "the real Pi session to open its Telegram topic", func() bool {
		return botMessageContaining(tg, chatID, topic, "Linked:") != nil
	})

	beforeCreates := len(tg.Calls("createForumTopic"))
	tg.PushMessage(chatID, topic, ownerID, piFixturePrompt)
	piEventually(t, 35*time.Second, "the localhost model fixture request and Pi reply", func() bool {
		return fixture.requests.Load() > 0 && botMessageContaining(tg, chatID, topic, piFixtureReply) != nil
	})
	if got := fixture.requests.Load(); got != 1 {
		t.Fatalf("local model request count after the fixture prompt = %d, want 1", got)
	}
	if !fixture.sawPrompt.Load() {
		t.Fatalf("first Pi request to localhost did not contain the fixture prompt %q", piFixturePrompt)
	}

	oldThread, oldConversation, oldPane := readPiTopicBinding(t, cfg.DBPath(), topic)
	if oldConversation.NativeID == "" || oldConversation.Transcript == "" || oldPane.PID <= 0 {
		t.Fatalf("first Pi session has incomplete native binding: conversation=%+v pane=%+v", oldConversation, oldPane)
	}
	oldTranscript, err := os.ReadFile(oldConversation.Transcript)
	if err != nil {
		t.Fatalf("read first Pi transcript %q: %v", oldConversation.Transcript, err)
	}
	if !bytes.Contains(oldTranscript, []byte(piFixtureReply)) {
		t.Fatalf("first Pi transcript %q does not contain the localhost fixture reply", oldConversation.Transcript)
	}
	piEventually(t, 15*time.Second, "the original Pi pane to reach its idle state", func() bool {
		th, conv, pane := readPiTopicBindingTry(cfg.DBPath(), topic)
		return th.Status == store.ThreadLive && conv.ID == oldConversation.ID && pane.PID == oldPane.PID && pane.State == "idle"
	})
	if got := tg.Topics(chatID); len(got) != 1 || got[0].ThreadID != topic {
		t.Fatalf("topics before /recreate = %+v, want only original topic %d", got, topic)
	}

	rx := rex.New(rexBin, rex.WithServer("unix://"+sock))
	screen, err := rx.Capture(context.Background(), oldPane.Session, oldPane.Block)
	if err != nil {
		t.Fatalf("capture original real Pi screen before /recreate: %v", err)
	}
	t.Logf("real Pi screen before /recreate: %q", screen)
	tg.PushMessage(chatID, topic, ownerID, "/recreate")
	piEventually(t, 55*time.Second, "the exact Pi session to resume in the original Telegram topic", func() bool {
		return botMessageContaining(tg, chatID, topic, "Pi resumed the same session in a new tab") != nil
	})

	thread, conversation, pane := readPiTopicBinding(t, cfg.DBPath(), topic)
	if thread.ID != oldThread.ID || thread.MessageThreadID != topic || thread.Status != store.ThreadLive || thread.CurrentConversationID != oldConversation.ID {
		t.Fatalf("/recreate changed the original topic binding: before=%+v after=%+v", oldThread, thread)
	}
	if conversation.NativeID != oldConversation.NativeID || filepath.Clean(conversation.Transcript) != filepath.Clean(oldConversation.Transcript) {
		t.Fatalf("/recreate changed the native Pi history: before=%+v after=%+v", oldConversation, conversation)
	}
	if pane.PID <= 0 || pane.PID == oldPane.PID || pane.Block == oldPane.Block {
		t.Fatalf("resumed Pi pane = %+v, want a new PID and block (old PID=%d block=%q)", pane, oldPane.PID, oldPane.Block)
	}
	proc, err := rx.Process(context.Background(), pane.Session, pane.Block)
	if err != nil || proc.Foreground.PID != pane.PID {
		t.Fatalf("new Rex foreground is not the hook-verified Pi process: pane=%+v process=%+v err=%v", pane, proc, err)
	}
	if sessions, err := rx.Sessions(context.Background()); err != nil || len(sessions) != 1 || sessions[0].ID != pane.Session {
		t.Fatalf("Rex sessions after /recreate = %+v, err=%v; want the same single session %q", sessions, err, pane.Session)
	}
	transcript, err := os.ReadFile(conversation.Transcript)
	if err != nil {
		t.Fatalf("read resumed Pi transcript %q: %v", conversation.Transcript, err)
	}
	if !bytes.Contains(transcript, []byte(piFixturePrompt)) || !bytes.Contains(transcript, []byte(piFixtureReply)) {
		t.Fatalf("resumed native transcript %q lost the original fixture exchange", conversation.Transcript)
	}
	if got := len(tg.Calls("createForumTopic")); got != beforeCreates {
		t.Fatalf("/recreate created %d Telegram topics; createForumTopic count changed from %d to %d", got-beforeCreates, beforeCreates, got)
	}
	if got := tg.Topics(chatID); len(got) != 1 || got[0].ThreadID != topic {
		t.Fatalf("topics after /recreate = %+v, want only original topic %d", got, topic)
	}
	if got := countTopicText(tg, topic, piFixtureReply); got != 1 {
		t.Fatalf("original topic history has %d copies of the existing Pi fixture answer, want 1", got)
	}
	if got := fixture.requests.Load(); got != 1 {
		t.Fatalf("Pi made %d local model requests, want only the initial fixture request", got)
	}
}

func installPiForE2E(t *testing.T, home, piDir, liveDir string) {
	t.Helper()
	bin := program(t, "../cmd/rex-tg", "rex-tg")
	paths := install.DefaultPaths(home, bin)
	paths.PiExtension = filepath.Join(piDir, "extensions", "rex-tg.ts")
	paths.LiveDir = liveDir
	if _, err := install.InstallPi(paths); err != nil {
		t.Fatalf("install rex-tg's Pi hook into the isolated Pi config: %v", err)
	}
}

type piFixture struct {
	server    *httptest.Server
	requests  atomic.Int64
	sawPrompt atomic.Bool
}

func newPiHTTPFixture(t *testing.T) *piFixture {
	t.Helper()
	f := &piFixture{}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" {
			http.Error(w, "unexpected local Pi fixture route", http.StatusNotFound)
			return
		}
		var request struct {
			Model    string `json:"model"`
			Stream   bool   `json:"stream"`
			Messages []struct {
				Content json.RawMessage `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, "invalid local Pi fixture request", http.StatusBadRequest)
			return
		}
		f.requests.Add(1)
		for _, message := range request.Messages {
			if bytes.Contains(message.Content, []byte(piFixturePrompt)) {
				f.sawPrompt.Store(true)
			}
		}
		const model = "recreate-fixture"
		if request.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Cache-Control", "no-cache")
			flusher, ok := w.(http.Flusher)
			if !ok {
				http.Error(w, "streaming is unavailable", http.StatusInternalServerError)
				return
			}
			writePiFixtureChunk(w, flusher, model, map[string]any{"role": "assistant", "content": piFixtureReply}, nil)
			writePiFixtureChunk(w, flusher, model, map[string]any{}, "stop")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
			flusher.Flush()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "chatcmpl-recreate-fixture", "object": "chat.completion", "created": 1, "model": model,
			"choices": []any{map[string]any{
				"index": 0, "message": map[string]any{"role": "assistant", "content": piFixtureReply}, "finish_reason": "stop",
			}},
			"usage": map[string]int{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2},
		})
	}))
	t.Cleanup(f.server.Close)
	return f
}

func writePiFixtureChunk(w io.Writer, flusher http.Flusher, model string, delta map[string]any, finish any) {
	chunk, _ := json.Marshal(map[string]any{
		"id": "chatcmpl-recreate-fixture", "object": "chat.completion.chunk", "created": 1, "model": model,
		"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}},
	})
	_, _ = fmt.Fprintf(w, "data: %s\n\n", chunk)
	flusher.Flush()
}

func writePiFixtureConfig(t *testing.T, piDir, baseURL string) {
	t.Helper()
	if err := os.MkdirAll(piDir, 0o700); err != nil {
		t.Fatalf("create isolated PI_CODING_AGENT_DIR: %v", err)
	}
	models := map[string]any{"providers": map[string]any{
		"rex-e2e": map[string]any{
			"baseUrl": baseURL + "/v1", "api": "openai-completions", "apiKey": strings.Join([]string{"local", "fixture"}, "-"),
			"models": []any{map[string]any{
				"id": "recreate-fixture", "name": "recreate-fixture", "reasoning": false,
				"contextWindow": 4096, "maxTokens": 128,
			}},
		},
	}}
	content, err := json.Marshal(models)
	if err != nil {
		t.Fatalf("encode local-only Pi model config: %v", err)
	}
	if err := os.WriteFile(filepath.Join(piDir, "models.json"), content, 0o600); err != nil {
		t.Fatalf("write local-only Pi model config: %v", err)
	}
	if err := os.WriteFile(filepath.Join(piDir, "settings.json"), []byte("{\"quietStartup\":true}\n"), 0o600); err != nil {
		t.Fatalf("write isolated Pi settings: %v", err)
	}
}

func startRexForRealPi(t *testing.T, home, piDir string) string {
	t.Helper()
	if _, err := os.Stat(rexBin); err != nil {
		t.Skipf("Rex CLI is not installed: %v", err)
	}
	sock := filepath.Join("/tmp", fmt.Sprintf("rextg-e2e-real-pi-%d.sock", os.Getpid()))
	if len(sock) >= 104 {
		t.Fatalf("isolated Rex socket path is too long (%d bytes): %s", len(sock), sock)
	}
	_ = os.Remove(sock)
	stateDir := t.TempDir()
	emptyCfg := filepath.Join(t.TempDir(), "init.lua")
	if err := os.WriteFile(emptyCfg, nil, 0o600); err != nil {
		t.Fatalf("write empty Rex config: %v", err)
	}
	zdot := t.TempDir()
	srv := exec.Command(rexBin, "server", "run", "--listen", "unix://"+sock, "--state-dir", stateDir, "--config", emptyCfg)
	srv.Env = realPiRexEnvironment(home, piDir, zdot)
	var output bytes.Buffer
	srv.Stdout, srv.Stderr = &output, &output
	srv.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := srv.Start(); err != nil {
		t.Fatalf("start isolated Rex server for real Pi: %v", err)
	}
	done := make(chan struct{})
	go func() { _ = srv.Wait(); close(done) }()
	t.Cleanup(func() {
		_ = syscall.Kill(-srv.Process.Pid, syscall.SIGTERM)
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			_ = syscall.Kill(-srv.Process.Pid, syscall.SIGKILL)
			<-done
		}
		_ = os.Remove(sock)
		if t.Failed() {
			t.Logf("isolated Rex server output:\n%s", nonInfo(output.String()))
		}
	})

	var who rex.Whoami
	piEventually(t, 15*time.Second, "isolated Rex server whoami on its private socket", func() bool {
		out, err := rexCmd(sock, "whoami", "--json").Output()
		return err == nil && json.Unmarshal(out, &who) == nil && strings.Contains(who.Endpoint, sock)
	})
	return sock
}

func realPiRexEnvironment(home, piDir, zdot string) []string {
	path := os.Getenv("PATH")
	env := []string{
		"HOME=" + home, "PATH=" + path, "PI_CODING_AGENT_DIR=" + piDir,
		"PI_OFFLINE=1", "ZDOTDIR=" + zdot, "TERM=xterm-256color", "TMPDIR=" + os.TempDir(),
	}
	for _, name := range []string{"USER", "LOGNAME", "SHELL"} {
		if value := os.Getenv(name); value != "" {
			env = append(env, name+"="+value)
		}
	}
	if realHome, err := os.UserHomeDir(); err == nil {
		miseData := filepath.Join(realHome, ".local", "share", "mise")
		if _, err := os.Stat(miseData); err == nil {
			env = append(env, "MISE_DATA_DIR="+miseData)
		}
	}
	return env
}

func readPiTopicBinding(t *testing.T, db string, topic int64) (store.Thread, store.Conversation, store.Pane) {
	t.Helper()
	th, conv, pane, err := readPiTopicBindingErr(db, topic)
	if err != nil {
		t.Fatalf("read topic %d's Pi conversation and pane: %v", topic, err)
	}
	return th, conv, pane
}

func readPiTopicBindingTry(db string, topic int64) (store.Thread, store.Conversation, store.Pane) {
	th, conv, pane, _ := readPiTopicBindingErr(db, topic)
	return th, conv, pane
}

func readPiTopicBindingErr(db string, topic int64) (store.Thread, store.Conversation, store.Pane, error) {
	ctx := context.Background()
	st, err := store.OpenReadOnly(db)
	if err != nil {
		return store.Thread{}, store.Conversation{}, store.Pane{}, err
	}
	defer st.Close()
	th, ok, err := st.ThreadByTopic(ctx, chatID, topic)
	if err != nil || !ok {
		return th, store.Conversation{}, store.Pane{}, fmt.Errorf("topic lookup: found=%v err=%v", ok, err)
	}
	conv, err := st.Conversation(ctx, th.CurrentConversationID)
	if err != nil {
		return th, conv, store.Pane{}, fmt.Errorf("conversation lookup: %w", err)
	}
	pane, ok, err := st.PaneByConversation(ctx, conv.ID)
	if err != nil || !ok {
		return th, conv, pane, fmt.Errorf("pane lookup: found=%v err=%v", ok, err)
	}
	return th, conv, pane, nil
}

func piEventually(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("timed out after %s waiting for first failing step: %s", timeout, what)
}

func countTopicText(tg *tgtest.Server, topic int64, text string) int {
	count := 0
	for _, message := range tg.Messages(chatID) {
		if message.FromBot && message.ThreadID == topic && !message.Deleted && strings.Contains(message.Text, text) {
			count++
		}
	}
	return count
}

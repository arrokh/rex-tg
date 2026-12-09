package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

func localOpenTestServer(t *testing.T, ready *atomic.Bool) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/local/open", func(w http.ResponseWriter, r *http.Request) {
		if !ready.Load() {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"page":   strings.Repeat("01", 12),
			"ticket": strings.Repeat("ab", 32),
		})
	})
	server := &http.Server{Handler: mux}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	return listener.Addr().String()
}

func configureLocalOpen(te *testEnv, listen string) {
	te.writeConfig(fmt.Sprintf("[miniapp]\nlisten = %q\ntailnet_only = true\n", listen))
}

func TestOpenStartsDaemonAndUsesOneTimeLocalTicket(t *testing.T) {
	te := newTestEnv(t)
	var ready atomic.Bool
	listen := localOpenTestServer(t, &ready)
	configureLocalOpen(te, listen)
	starts, opens := 0, 0
	var opened string
	te.Env.StartDaemon = func(_ context.Context, configPath string) error {
		starts++
		if configPath != te.Env.defaultConfigPath() {
			t.Errorf("daemon config = %q, want %q", configPath, te.Env.defaultConfigPath())
		}
		ready.Store(true)
		return nil
	}
	te.Env.OpenBrowser = func(_ context.Context, value string) error {
		opens++
		opened = value
		return nil
	}

	if code := te.run("open"); code != 0 {
		t.Fatalf("open exit %d: %s", code, te.stderr)
	}
	if starts != 1 || opens != 1 || !strings.Contains(te.stdout.String(), "Opened the rex-tg Board") {
		t.Fatalf("start=%d open=%d stdout=%q stderr=%q", starts, opens, te.stdout, te.stderr)
	}
	u, err := url.Parse(opened)
	if err != nil {
		t.Fatal(err)
	}
	if u.Path != "/app" || u.Query().Get("tab") != "board" || u.Query().Get("local") != "1" ||
		u.Query().Get("p") != strings.Repeat("01", 12) || u.Query().Get("ticket") != "" ||
		u.Query().Get("k") != "" || !strings.HasPrefix(u.Fragment, "rex-tg-local=") ||
		!strings.Contains(u.Fragment, strings.Repeat("ab", 32)) {
		t.Fatalf("unsafe or incomplete Board URL: %q", opened)
	}
	if strings.Contains(te.stdout.String()+te.stderr.String(), strings.Repeat("ab", 32)) {
		t.Fatal("the one-time ticket was printed")
	}
}

func TestOpenReusesReadyDaemonAndRejectsNonLoopbackListen(t *testing.T) {
	t.Run("ready daemon", func(t *testing.T) {
		te := newTestEnv(t)
		var ready atomic.Bool
		ready.Store(true)
		configureLocalOpen(te, localOpenTestServer(t, &ready))
		starts, opens := 0, 0
		te.Env.StartDaemon = func(context.Context, string) error { starts++; return nil }
		te.Env.OpenBrowser = func(context.Context, string) error { opens++; return nil }
		if code := te.run("open"); code != 0 || starts != 0 || opens != 1 {
			t.Fatalf("exit=%d starts=%d opens=%d stdout=%q stderr=%q", code, starts, opens, te.stdout, te.stderr)
		}
	})
	t.Run("non-loopback listener", func(t *testing.T) {
		te := newTestEnv(t)
		configureLocalOpen(te, "0.0.0.0:8770")
		starts, opens := 0, 0
		te.Env.StartDaemon = func(context.Context, string) error { starts++; return nil }
		te.Env.OpenBrowser = func(context.Context, string) error { opens++; return nil }
		if code := te.run("open"); code != 1 || starts != 0 || opens != 0 ||
			!strings.Contains(te.stderr.String(), "must use localhost") {
			t.Fatalf("exit=%d starts=%d opens=%d stderr=%q", code, starts, opens, te.stderr)
		}
	})
}

func TestStartLocalDaemonKicksLaunchdWhenLoaded(t *testing.T) {
	te := newTestEnv(t)
	if err := startLocalDaemon(context.Background(), te.Env.withDefaults(), te.Env.defaultConfigPath()); err != nil {
		t.Fatal(err)
	}
	calls := te.runner.all()
	if len(calls) != 2 || !strings.HasPrefix(calls[0], "launchctl print gui/501/") ||
		!strings.HasPrefix(calls[1], "launchctl kickstart gui/501/") {
		t.Fatalf("launchctl calls: %v", calls)
	}
}

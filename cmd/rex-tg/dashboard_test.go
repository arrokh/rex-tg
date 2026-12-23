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

func localDashboardTestServer(t *testing.T, ready *atomic.Bool) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/local/dashboard/open", func(w http.ResponseWriter, r *http.Request) {
		if !ready.Load() {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"ticket": strings.Repeat("ab", 32)})
	})
	server := &http.Server{Handler: mux}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	return listener.Addr().String()
}

func configureLocalDashboard(te *testEnv, listen string) {
	te.writeConfig(fmt.Sprintf("[miniapp]\nlisten = %q\ntailnet_only = true\n", listen))
}

func TestDashboardStartsDaemonAndUsesOneTimeLocalTicket(t *testing.T) {
	te := newTestEnv(t)
	var ready atomic.Bool
	listen := localDashboardTestServer(t, &ready)
	configureLocalDashboard(te, listen)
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

	if code := te.run("dashboard"); code != 0 {
		t.Fatalf("dashboard exit %d: %s", code, te.stderr)
	}
	if starts != 1 || opens != 1 || !strings.Contains(te.stdout.String(), "Opened the rex-tg dashboard") {
		t.Fatalf("start=%d open=%d stdout=%q stderr=%q", starts, opens, te.stdout, te.stderr)
	}
	u, err := url.Parse(opened)
	if err != nil {
		t.Fatal(err)
	}
	if u.Path != "/dashboard" || u.Query().Get("local") != "1" || u.Query().Get("ticket") != "" ||
		u.Fragment != "rex-tg-local="+strings.Repeat("ab", 32) {
		t.Fatalf("unsafe or incomplete dashboard URL: %q", opened)
	}
	if strings.Contains(te.stdout.String()+te.stderr.String(), strings.Repeat("ab", 32)) {
		t.Fatal("the one-time ticket was printed")
	}
}

func TestLocalDashboardURLRejectsInvalidTicket(t *testing.T) {
	if _, err := localDashboardURL("http://127.0.0.1:8770", "bad"); err == nil {
		t.Fatal("accepted an invalid dashboard ticket")
	}
}

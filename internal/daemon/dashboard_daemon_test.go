package daemon_test

import (
	"net/http"
	"strings"
	"testing"

	"rex-tg/internal/daemon"
)

func TestDashboardCommandOpensMiniAppOrExplainsLocalAccess(t *testing.T) {
	t.Run("Mini App configured", func(t *testing.T) {
		const base = "https://mac.example.ts.net:8443"
		listen := freeAddr(t)
		e := newEnv(t)
		e.cfg.MiniApp.URL = base
		e.cfg.MiniApp.Listen = listen
		e.seedOwner()
		e.start()
		waitForDashboardShell(e, listen)

		e.say(0, "/dashboard")
		message := e.waitText(0, "Open the read-only dashboard")
		if got := webAppURL(e, 0, "Open Dashboard"); got != base+"/dashboard" {
			t.Fatalf("dashboard web app URL = %q, message=%+v", got, message.Markup)
		}
		found := false
		for _, cmd := range daemon.BotCommands() {
			found = found || cmd.Command == "dashboard"
		}
		if !found {
			t.Fatal("/dashboard is missing from the Telegram command menu")
		}
	})

	t.Run("Mini App URL disabled", func(t *testing.T) {
		e := newEnv(t)
		e.cfg.MiniApp.URL = ""
		e.cfg.MiniApp.Listen = freeAddr(t)
		e.seedOwner()
		e.start()
		e.say(0, "/dashboard")
		message := e.waitText(0, "rex-tg dashboard")
		if strings.Contains(message.Text, "Open Dashboard") || webAppURL(e, 0, "Open Dashboard") != "" {
			t.Fatalf("disabled Mini App offered a Telegram button: %+v", message)
		}
	})
}

func waitForDashboardShell(e *env, listen string) {
	e.t.Helper()
	e.waitFor("the Mini App dashboard shell", func() bool {
		response, err := http.Get("http://" + listen + "/dashboard?local=1")
		if err != nil {
			return false
		}
		defer response.Body.Close()
		return response.StatusCode == http.StatusOK
	})
}

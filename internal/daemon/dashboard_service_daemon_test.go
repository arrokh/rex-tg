package daemon_test

import (
	"os"
	"testing"
	"time"
)

// Exercise the real HTTP path with fake Telegram. A report is a local read,
// including after a restart, when all counts come from the previous process.
func TestDashboardReadsLocalHistory(t *testing.T) {
	addr := freeAddr(t)
	e, _, thread := piTopicCfg(t, "pi-dashboard", func(e *env) {
		e.cfg.MiniApp.URL = "https://mac.example.ts.net:8443"
		e.cfg.MiniApp.Listen = addr
		e.cfg.Dashboard.Timezone = "UTC"
	})
	e.stop()
	opt := e.options()
	opt.Version = "1.2.3"
	e.startWith(opt)
	e.waitFor("restarted daemon", func() bool { return len(e.tg.Calls("getMe")) >= 2 })
	e.say(thread, "/help")
	e.waitText(thread, "In a topic")
	const endpoint = "/api/dashboard/summary?range=24h"
	e.waitFor("authenticated metrics after restart", func() bool {
		code, body := miniGet(t, e, addr, endpoint, ownerID)
		if code != 200 || body["version"] != "1.2.3" || body["zone"] != "UTC" {
			return false
		}
		totals, _ := body["totals"].(map[string]any)
		attempts, _ := totals["attempts"].(float64)
		return attempts > 0
	})
	if code, _ := miniGet(t, e, addr, endpoint, ownerID+1); code != 403 {
		t.Fatalf("wrong owner: %d", code)
	}
}

// An unusable metrics path must not prevent delivery or cause retries.
func TestDashboardUnavailableDoesNotBlockReply(t *testing.T) {
	e, p, thread := piTopicCfg(t, "pi-no-metrics", func(e *env) {
		if err := os.MkdirAll(e.cfg.MetricsPath(), 0700); err != nil {
			t.Fatal(err)
		}
	})
	p.User("question")
	p.Final("single synthetic reply")
	e.waitText(thread, "single synthetic reply")
	e.never("duplicate reply", 100*time.Millisecond, func() bool { return e.countText(thread, "single synthetic reply") > 1 })
}

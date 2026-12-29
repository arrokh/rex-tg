package daemon_test

import (
	"database/sql"
	"os"
	"strings"
	"testing"
	"time"

	"rex-tg/internal/config"
	"rex-tg/internal/metrics"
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

func TestLockedDashboardMetricsDoNotBlockFakeDeliveryOrRestart(t *testing.T) {
	addr := freeAddr(t)
	e := newEnv(t)
	e.seedOwner()
	e.cfg.MiniApp.URL = "https://mac.example.ts.net:8443"
	e.cfg.MiniApp.Listen = addr
	e.cfg.Dashboard.Timezone = "UTC"
	e.cfg.Display.ProgressDelay = config.Duration{Duration: time.Minute} // the messages are counted
	st, err := metrics.OpenStorage(e.cfg.MetricsPath(), e.cfg.Dashboard.Timezone)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	p := e.newPi("pi-locked-dashboard-metrics")
	p.User("startup")
	p.Final("ready")

	locker, err := sql.Open("sqlite", e.cfg.MetricsPath())
	if err != nil {
		t.Fatal(err)
	}
	defer locker.Close()
	locker.SetMaxOpenConns(1)
	tx, err := locker.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`INSERT INTO metrics_metadata(key,value) VALUES('delivery-lock-test','1')`); err != nil {
		t.Fatal(err)
	}

	e.start()
	e.hookPi(p, "startup")
	thread := e.openTopic()
	e.say(thread, "synthetic request while metrics are locked")
	e.waitFor("fake request delivery while metrics are locked", func() bool { return len(e.pastes()) == 1 })
	p.User("synthetic request while metrics are locked")
	p.Final("single reply while metrics are locked")
	e.waitText(thread, "single reply while metrics are locked")
	if got := e.countText(thread, "single reply while metrics are locked"); got != 1 {
		t.Fatalf("reply while metrics were locked was delivered %d times, want 1", got)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}

	e.stop()
	e.start()
	e.waitFor("daemon restart with released metrics database", func() bool { return len(e.tg.Calls("getMe")) >= 2 })
	// Telegram can connect before the restarted HTTP server is listening.
	waitForDashboardShell(e, addr)
	if got := e.countText(thread, "single reply while metrics are locked"); got != 1 {
		t.Fatalf("restart changed fake delivery count to %d, want 1", got)
	}
	if code, body := miniGet(t, e, addr, "/api/dashboard/summary?range=24h", ownerID); code != 200 || body["schema"] != float64(3) {
		t.Fatalf("dashboard did not recover after metrics lock: status=%d body=%v", code, body)
	}
	// The restarted daemon may still report the paste that nothing echoed, or a
	// reply that the stop cut off.
	messages := func() (n int) {
		for _, c := range e.tg.Calls("sendMessage") {
			if text, _ := c.Params["text"].(string); !strings.Contains(text, "may be in the input box") && !strings.Contains(text, "was not confirmed by Telegram") {
				n++
			}
		}
		return n
	}
	sent := messages()
	if code, body := miniGet(t, e, addr, "/api/dashboard/analysis?range=24h&dimension=runtime", ownerID); code != 200 || body["schema"] != float64(1) || body["zone"] != "UTC" {
		t.Fatalf("comparison: status=%d body=%v", code, body)
	}
	if code, body := miniGet(t, e, addr, "/api/dashboard/export?format=json", ownerID); code != 200 || body["snapshot"] == "" {
		t.Fatalf("export: status=%d body=%v", code, body)
	}
	if got := messages(); got != sent {
		var texts []any
		for _, c := range e.tg.Calls("sendMessage") {
			texts = append(texts, c.Params["text"])
		}
		t.Fatalf("an analysis sent %d Telegram messages: %q", got-sent, texts)
	}
}

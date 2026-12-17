package daemon

import (
	"context"
	"testing"
	"time"

	"rex-tg/internal/metrics"
	"rex-tg/internal/telegram"
	"rex-tg/internal/telegram/tgtest"
)

// The control and the dashboard workload both do a single getMe. Even an
// active hold must not turn dashboard refreshes into extra probes or sends.
func TestSaturatedMetricsQueueCannotBlockOrReplaySend(t *testing.T) {
	srv := tgtest.New(t)
	defer srv.Close()
	st, err := metrics.OpenStorage(t.TempDir()+"/state/metrics.db", "UTC")
	if err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	collector := metrics.Start("test", time.Minute, func() (metrics.Sink, error) { <-release; return st, nil })
	defer collector.Close()
	defer close(release)
	for range 1100 {
		collector.Observe(metrics.Event{Action: "attempt"})
	}
	tg := srv.Client()
	tg.SetMetrics(collector.Observe)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if _, err := tg.SendMessage(ctx, telegram.SendMessageParams{ChatID: 42, Text: "synthetic one reply"}); err != nil {
		t.Fatal(err)
	}
	if len(srv.Calls("sendMessage")) != 1 {
		t.Fatal("send blocked or replayed")
	}
	now := time.Now()
	tg.SetHold(telegram.Hold{Since: now, Until: now.Add(time.Hour), Method: "sendMessage"})
	if _, err := tg.SendMessage(ctx, telegram.SendMessageParams{ChatID: 42, Text: "held reply"}); err == nil {
		t.Fatal("hold bypassed")
	}
	if len(srv.Calls("sendMessage")) != 1 {
		t.Fatal("held send contacted Telegram")
	}
}

func TestDashboardRefreshDoesNotContactTelegram(t *testing.T) {
	now := time.Unix(1800000000, 0)
	srv := tgtest.New(t)
	defer srv.Close()
	tg := srv.Client(telegram.WithClock(func() time.Time { return now }))
	tg.SetHold(telegram.Hold{Since: now, Until: now.Add(time.Hour), Method: "sendMessage"})
	if _, err := tg.GetMe(t.Context()); err != nil {
		t.Fatal(err)
	}
	calls := len(srv.Calls(""))
	if calls != 1 {
		t.Fatalf("baseline requests: %d", calls)
	}
	st, err := metrics.OpenStorage(t.TempDir()+"/state/metrics.db", "UTC")
	if err != nil {
		t.Fatal(err)
	}
	collector := metrics.Start("1.0.0", time.Minute, func() (metrics.Sink, error) { return st, nil })
	defer collector.Close()
	d := &daemon{tg: tg, dashboard: &dashboardService{Collector: collector}}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	for {
		if _, err := d.dashboardReport(ctx, "24h", ""); err == nil {
			break
		}
		if ctx.Err() != nil {
			t.Fatal("metrics store unavailable")
		}
		time.Sleep(time.Millisecond)
	}
	for _, period := range []string{"today", "24h", "7d", "30d"} {
		r, err := d.dashboardReport(ctx, period, "")
		if err != nil || r.HoldUntil != now.Add(time.Hour).UnixMilli() {
			t.Fatalf("hold during %s: %v, %d", period, err, r.HoldUntil)
		}
	}
	if _, ok := tg.CurrentHold(); !ok || len(srv.Calls("")) != calls {
		t.Fatal("dashboard changed hold or request count")
	}
}

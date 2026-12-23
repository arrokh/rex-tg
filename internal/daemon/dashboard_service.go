package daemon

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"

	"rex-tg/internal/config"
	"rex-tg/internal/metrics"
)

// Only the sampler reads live state. Page requests never scan the primary
// database for delivery history, query Rex or trigger Telegram activity.
type dashboardService struct {
	*metrics.Collector
	snapshot atomic.Pointer[dashboardSnapshot]
}

type dashboardSnapshot struct {
	at     time.Time
	agents int
	gauges *metrics.Gauges
}

func startDashboard(cfg config.Config, version string, poll time.Duration, log *slog.Logger) *dashboardService {
	warned := false
	return &dashboardService{Collector: metrics.Start(version, poll, func() (metrics.Sink, error) {
		db, err := metrics.OpenStorage(cfg.MetricsPath(), cfg.Dashboard.Timezone)
		if err != nil && !warned {
			log.Warn("dashboard metrics unavailable; check the metrics database and reporting timezone")
			warned = true
		}
		return db, err
	})}
}

func (d *daemon) sampleDashboard(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		sample, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
		s := &dashboardSnapshot{at: time.Now(), agents: -1}
		if gauges, err := d.st.DashboardGauges(sample); err == nil {
			s.gauges = &gauges
		}
		if panes, err := d.st.Panes(sample); err == nil {
			s.agents = 0
			for _, p := range panes {
				if p.ConversationID != 0 {
					s.agents++
				}
			}
		}
		cancel()
		d.dashboard.snapshot.Store(s)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (d *daemon) dashboardReport(ctx context.Context, period, day string) (metrics.Report, error) {
	r, err := d.dashboard.Report(ctx, period, day)
	if err != nil {
		return r, err
	}
	if s := d.dashboard.snapshot.Load(); s != nil && time.Since(s.at) < 2*time.Minute {
		r.Gauges = s.gauges
		r.ActiveAgents = s.agents
	}
	if r.Gauges == nil || r.ActiveAgents < 0 {
		r.Degraded = true
	}
	if h, ok := d.tg.CurrentHold(); ok {
		r.HoldUntil = h.Until.UnixMilli()
	}
	metrics.ReconcileSnapshotIncidents(&r)
	return r, nil
}

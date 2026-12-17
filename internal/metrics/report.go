package metrics

import (
	"context"
	"time"
)

type window struct {
	start, end time.Time
	daily      bool
	step       time.Duration
}

// dashboardRange bounds both the amount read and the number of points.
// Day queries outside detail retention use one whole reporting day.
func dashboardRange(now time.Time, zone *time.Location, period, day string) (window, error) {
	local := now.In(zone)
	today := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, zone)
	if day != "" {
		d, err := time.ParseInLocation(time.DateOnly, day, zone)
		if err != nil || period != "" || d.After(today) || d.Before(today.AddDate(0, 0, -364)) {
			return window{}, ErrRange
		}
		if !d.Equal(today) {
			end := d.AddDate(0, 0, 1)
			return window{d, end, d.Before(now.Add(-30 * 24 * time.Hour)), end.Sub(d)}, nil
		}
		period = "today"
	}
	switch period {
	case "today":
		return window{today, local, false, interval}, nil
	case "", "24h":
		return window{now.Add(-24 * time.Hour), now, false, interval}, nil
	case "7d":
		return window{now.Add(-7 * 24 * time.Hour), now, false, 30 * time.Minute}, nil
	case "30d":
		return window{now.Add(-30 * 24 * time.Hour), now, false, time.Hour}, nil
	default:
		return window{}, ErrRange
	}
}

// Report uses completed writes and a snapshot of the open bucket. Reads never flush the
// collector, read conversations, or call a network service.
func (c *Collector) Report(ctx context.Context, period, day string) (Report, error) {
	db := c.current.Load()
	if db == nil {
		return Report{}, errUnavailable
	}
	now := time.Now()
	w, err := dashboardRange(now, db.Zone(), period, day)
	if err != nil {
		return Report{}, err
	}
	select {
	case c.queries <- struct{}{}:
		defer func() { <-c.queries }()
	default:
		return Report{}, errUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	// Cut the durable read at the preview start. If it commits during Read,
	// an overlapping row is filtered below rather than counted twice.
	preview := c.preview.Load()
	watermark := c.lastFlush.Load()
	rows, err := db.Read(ctx, w.start, w.end, w.daily)
	if err != nil {
		return Report{}, err
	}
	if !w.daily && preview != nil && preview.Start >= w.start.UnixMilli() && preview.End <= w.end.UnixMilli() {
		for len(rows) > 0 && rows[len(rows)-1].End > preview.Start {
			rows = rows[:len(rows)-1]
		}
		rows = append(rows, *preview)
	}
	r := summarize(w, rows)
	r.Schema = 1
	r.Version = c.version
	r.Zone = db.Zone().String()
	r.Now = now.UnixMilli()
	r.UptimeMS = now.Sub(c.start).Milliseconds()
	r.PollMS = c.pollMS
	r.LastFlush = watermark
	r.Dropped = c.dropped.Load()
	r.Degraded = c.failed.Load() || now.UnixMilli()-max(watermark, c.start.UnixMilli()) > 2*interval.Milliseconds()
	r.ActiveAgents = -1
	r.OutageSince = c.outage.Load()
	return r, nil
}

func summarize(w window, rows []Batch) Report {
	r := Report{From: w.start.UnixMilli(), To: w.end.UnixMilli(), ResolutionMS: w.step.Milliseconds()}
	// Align chart boundaries with UTC buckets, not the browser request time.
	origin := r.From
	if !w.daily && w.step <= time.Hour {
		origin = w.start.Truncate(w.step).UnixMilli()
	}
	for t := origin; t < r.To; t += r.ResolutionMS {
		r.Series = append(r.Series, Point{Start: max(t, r.From), End: min(t+r.ResolutionMS, r.To)})
	}
	for _, b := range rows {
		// Never apportion counts across a cut boundary or relabel an old
		// calendar day. Unrepresentable edge intervals stay uncovered.
		if b.Start < r.From || b.End > r.To || b.End <= b.Start {
			continue
		}
		if w.daily && b.Zone != w.start.Location().String() {
			continue
		}
		p := &r.Series[(b.Start-origin)/r.ResolutionMS]
		p.Attempts += b.Counts.Attempts
		p.Polls += b.Counts.Polls
		p.Limits += b.Counts.Limits
		p.CoveredMS += b.CoveredMS
		r.CoveredMS += b.CoveredMS
		r.Totals.Add(b.Counts)
	}
	return r
}

package store

import (
	"context"
	"fmt"

	"rex-tg/internal/metrics"
)

type deliveryMetricsFunc func(metrics.Event)

// SetDeliveryMetrics installs the content-free delivery observer. Call it
// before using the store; callbacks run only after the transaction commits.
func (s *Store) SetDeliveryMetrics(fn func(metrics.Event)) {
	s.deliveryMetrics = fn
}

func (s *Store) emitDeliveryMetrics(events []metrics.Event) {
	if s.deliveryMetrics == nil {
		return
	}
	for _, event := range events {
		s.deliveryMetrics(event)
	}
}

func appendDeliveryEvent(events *[]metrics.Event, event metrics.Event) {
	if events != nil {
		*events = append(*events, event)
	}
}

// DashboardGauges returns bounded logical queue counts without exposing row
// identifiers or message content. A multipart outbox item is counted once.
func (s *Store) DashboardGauges(ctx context.Context) (metrics.Gauges, error) {
	var gauges metrics.Gauges
	err := s.db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM inbound WHERE state='queued'),
		(SELECT count(*) FROM inbound WHERE state='typing'),
		(SELECT count(*) FROM outbox o WHERE o.state='pending' AND NOT EXISTS (
			SELECT 1 FROM outbox_part p WHERE p.outbox_id=o.id AND p.state='sending')),
		(SELECT count(*) FROM outbox o WHERE o.state='pending' AND EXISTS (
			SELECT 1 FROM outbox_part p WHERE p.outbox_id=o.id AND p.state='sending')),
		(SELECT count(*) FROM outbox WHERE state='unknown'),
		(SELECT count(*) FROM outbox WHERE state='failed')`).Scan(
		&gauges.Queued, &gauges.Typing, &gauges.Pending, &gauges.Sending, &gauges.Unknown, &gauges.Failed)
	if err != nil {
		return metrics.Gauges{}, fmt.Errorf("store: dashboard gauges: %w", err)
	}
	return gauges, nil
}

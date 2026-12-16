package daemon

import (
	"context"
	"errors"
	"io"
	"net"
	"time"

	"rex-tg/internal/telegram"
)

const (
	networkSampleInterval = time.Second
	networkStableFor      = 2 * time.Second
	networkChangeCooldown = 10 * time.Second
)

// networkRetryOnly reports transport failures that a local connectivity
// observation can help recover from. Telegram answers, including 5xx and 429
// responses (also local hold refusals), must use their normal backoff.
func networkRetryOnly(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	var api *telegram.APIError
	if errors.As(err, &api) {
		return false
	}
	var notSent *telegram.NotSentError
	if errors.As(err, &notSent) {
		return true
	}
	var unknown *telegram.UnknownOutcomeError
	if !errors.As(err, &unknown) {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	var networkErr net.Error
	return errors.As(err, &networkErr)
}

// waitRetry waits for the normal backoff, or a connectivity-change signal
// during a network-only backoff. A nil changes channel is a plain timer wait.
func waitRetry(ctx context.Context, delay time.Duration, err error, changes <-chan struct{}) bool {
	if ctx.Err() != nil {
		return false
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	if networkRetryOnly(err) && changes != nil {
		select {
		case <-ctx.Done():
			return false
		case <-timer.C:
			return ctx.Err() == nil
		case <-changes:
			return ctx.Err() == nil
		}
	}
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return ctx.Err() == nil
	}
}

// networkRetryWatch observes connectivity only while a network-only Telegram
// outage is being retried. The channel stays buffered across calls, so a
// change during an HTTP attempt can wake the next backoff.
type networkRetryWatch struct {
	cancel  context.CancelFunc
	changes <-chan struct{}
}

func (w *networkRetryWatch) start(ctx context.Context) {
	if w.cancel != nil {
		return
	}
	watchCtx, cancel := context.WithCancel(ctx)
	w.cancel = cancel
	w.changes = networkChangeSignals(watchCtx)
}

func (w *networkRetryWatch) stop() {
	if w.cancel != nil {
		w.cancel()
		w.cancel = nil
		w.changes = nil
	}
}

// networkDebouncer requires a stable local state change and rate-limits
// notifications while interfaces flap.
type networkDebouncer struct {
	baseline      string
	candidate     string
	candidateAt   time.Time
	lastSignal    time.Time
	initialized   bool
	hasCandidate  bool
	signalPending bool
}

func (d *networkDebouncer) observe(now time.Time, state string, stableFor, cooldown time.Duration) bool {
	if !d.initialized {
		d.baseline = state
		d.initialized = true
		return false
	}
	if state == d.baseline {
		d.hasCandidate = false
	} else if !d.hasCandidate || state != d.candidate {
		d.candidate = state
		d.candidateAt = now
		d.hasCandidate = true
	} else if now.Sub(d.candidateAt) >= stableFor {
		d.baseline = d.candidate
		d.hasCandidate = false
		if d.lastSignal.IsZero() || now.Sub(d.lastSignal) >= cooldown {
			d.lastSignal = now
			d.signalPending = false
			return true
		}
		d.signalPending = true
	}
	if d.signalPending && now.Sub(d.lastSignal) >= cooldown {
		d.lastSignal = now
		d.signalPending = false
		return true
	}
	return false
}

// watchNetworkChanges samples a local OS snapshot. It does not make network
// requests and is started only during a network-only retry outage.
func watchNetworkChanges(ctx context.Context, snapshot func() (string, error), sampleEvery, stableFor, cooldown time.Duration) <-chan struct{} {
	changes := make(chan struct{}, 1)
	go func() {
		if ctx.Err() != nil {
			return
		}
		ticker := time.NewTicker(sampleEvery)
		defer ticker.Stop()
		var debouncer networkDebouncer
		observe := func() {
			state, err := snapshot()
			if err == nil && debouncer.observe(time.Now(), state, stableFor, cooldown) {
				select {
				case changes <- struct{}{}:
				default: // one wake is enough while a retry is already pending
				}
			}
		}
		observe()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				observe()
			}
		}
	}()
	return changes
}

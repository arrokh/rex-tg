package daemon

import (
	"errors"
	"time"

	"rex-tg/internal/telegram"
)

// autoEdit is per target, not per event. A permanent refusal suppresses
// only the rejected content. A new value may replace it, but cannot bypass
// an outstanding wait. Explicit user actions use the regular sender.
type autoEdit struct {
	key      string
	failures int
	next     time.Time
}

const maxAutoEdits = 6

func (a autoEdit) ready(key string, now time.Time) bool {
	return !now.Before(a.next) && (key != a.key || a.failures < maxAutoEdits)
}

func (a *autoEdit) failed(key string, err error, now time.Time) {
	if key != a.key {
		*a = autoEdit{key: key}
	}
	var api *telegram.APIError
	errors.As(err, &api)
	if api != nil && api.Held {
		a.next = now.Add(api.RetryAfter)
		return
	}
	switch telegram.Classify(err) {
	case telegram.ClassRateLimited, telegram.ClassNotSent, telegram.ClassUnknownOutcome:
		a.failures++
		delay := min(5*time.Second<<(a.failures-1), 5*time.Minute)
		if api != nil {
			delay = max(delay, api.RetryAfter)
		}
		a.next = now.Add(delay)
	default:
		a.failures = maxAutoEdits
	}
}

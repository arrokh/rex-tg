package telegram

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync/atomic"
)

const (
	routeProxy  = 0
	routeDirect = 1
)

// failover prefers the route that most recently got a response from Telegram.
// A not-sent failure alone does not favor the other route: when both routes
// are down, changing preference only makes the client alternate its attempts.
type failover struct {
	clients [2]*http.Client // routeProxy, routeDirect
	cur     atomic.Int32
	log     *slog.Logger
}

func newFailover(proxy, direct *http.Client, log *slog.Logger) *failover {
	return &failover{clients: [2]*http.Client{proxy, direct}, log: log}
}

// current returns the route to use now and its client.
func (f *failover) current() (int, *http.Client) {
	r := int(f.cur.Load())
	return r, f.clients[r]
}

// report records the outcome of a call that used route r. A Telegram response,
// including an API refusal, proves that route works and makes it preferred.
// Transport failures and unknown outcomes do not establish that the other
// route is better.
func (f *failover) report(_ context.Context, r int, err error) bool {
	var api *APIError
	if err != nil && !errors.As(err, &api) {
		return false
	}
	if f.cur.Swap(int32(r)) == int32(r) {
		return false
	}
	if f.log != nil {
		name := "proxy"
		if r == routeDirect {
			name = "direct"
		}
		f.log.Info("Telegram route: "+name, "reason", "response")
	}
	return true
}

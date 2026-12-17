package telegram

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"

	"rex-tg/internal/metrics"
)

// SetMetrics sets the content-free observer for Telegram HTTP activity. Set it
// before using the client. Calls are synchronous, may be concurrent, and run
// without client locks.
func (c *Client) SetMetrics(fn func(metrics.Event)) {
	if fn == nil {
		c.metrics.Store(nil)
		return
	}
	c.metrics.Store(&fn)
}

func (c *Client) emitMetric(event metrics.Event) {
	if fn := c.metrics.Load(); fn != nil {
		(*fn)(event)
	}
}

func metricMethod(method string) string {
	switch method {
	case "answerCallbackQuery", "closeForumTopic", "createForumTopic", "deleteMessage",
		"deleteForumTopic", "editForumTopic", "editMessageReplyMarkup", "editMessageText",
		"getFile", "getMe", "getMyCommands", "getUpdates", "sendChatAction", "sendDocument",
		"sendMessage", "sendMessageDraft", "sendPhoto", "sendRichMessage", "setMessageReaction",
		"setMyCommands":
		return method
	case "downloadFile":
		return "download"
	default:
		return "other"
	}
}

func metricRoute(route int) string {
	if route == routeProxy {
		return "proxy"
	}
	return "direct"
}

func (c *Client) routeForRequest(hc *http.Client, req *http.Request) string {
	if c.customHTTP {
		return "direct"
	}
	if c.proxy != nil {
		return "proxy"
	}
	transport, ok := hc.Transport.(*http.Transport)
	if !ok || transport.Proxy == nil {
		return "direct"
	}
	proxy, err := transport.Proxy(req)
	if err != nil || proxy != nil {
		return "proxy"
	}
	return "direct"
}

func requestKindName(ctx context.Context) string {
	switch requestKindFor(ctx) {
	case requestRetry:
		return "retry"
	case requestFallback:
		return "fallback"
	default:
		return "initial"
	}
}

func metricEvent(ctx context.Context, action, method, route string) metrics.Event {
	if route != "proxy" {
		route = "direct"
	}
	return metrics.Event{
		Action: action,
		Kind:   requestKindName(ctx),
		Source: requestSource(ctx),
		Method: metricMethod(method),
		Route:  route,
	}
}

func (c *Client) recordAttempt(ctx context.Context, method, route string) {
	event := metricEvent(ctx, "attempt", method, route)
	c.emitMetric(event)
}

func (c *Client) recordOutcome(ctx context.Context, method, route string, err error, responded bool) {
	c.recordOutcomeAs(ctx, method, route, err, metricOutcome(err), responded)
}

func (c *Client) recordDownloadOutcome(ctx context.Context, method, route string, err error, responded bool) {
	c.recordOutcomeAs(ctx, method, route, err, downloadOutcome(err), responded)
}

func (c *Client) recordOutcomeAs(ctx context.Context, method, route string, err error, outcome string, responded bool) {
	event := metricEvent(ctx, "outcome", method, route)
	event.Outcome = outcome
	event.Response = responded
	event.Failure = metricFailure(err)
	event.Limit, event.RetryMS = metricLimit(err)
	c.emitMetric(event)
}

func (c *Client) recordRefused(ctx context.Context, method string) {
	route := "direct"
	if c.fo != nil {
		r, _ := c.fo.current()
		route = metricRoute(r)
	} else if !c.customHTTP && c.proxy != nil {
		route = "proxy"
	}
	c.emitMetric(metricEvent(ctx, "refused", method, route))
}

func (c *Client) reportRoute(ctx context.Context, method string, route int, err error) {
	if c.fo != nil && c.fo.report(ctx, route, err) {
		c.emitMetric(metricEvent(ctx, "switch", method, metricRoute(route)))
	}
}

func metricOutcome(err error) string {
	if err == nil {
		return "success"
	}
	var unknown *UnknownOutcomeError
	if errors.As(err, &unknown) {
		return "unknown"
	}
	if failure := metricFailure(err); failure != "" {
		return failure
	}
	var api *APIError
	if errors.As(err, &api) {
		return "api_error"
	}
	return "unknown"
}

// Network evidence is independent of whether an effectful send was confirmed.
func metricFailure(err error) string {
	if errors.Is(err, context.Canceled) {
		return "cancelled"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	var dns *net.DNSError
	if errors.As(err, &dns) {
		return "dns"
	}
	var networkErr net.Error
	if errors.As(err, &networkErr) && networkErr.Timeout() {
		return "timeout"
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		return "connection"
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return "network"
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return "network"
	}
	return ""
}

func metricLimit(err error) (bool, int64) {
	var api *APIError
	if !errors.As(err, &api) || api.Code != http.StatusTooManyRequests || api.Local {
		return false, 0
	}
	retry := api.RetryAfter
	if retry < 0 {
		retry = 0
	}
	return true, retry.Milliseconds()
}

func downloadOutcome(err error) string {
	var writeErr *writeError
	if errors.Is(err, ErrTooLarge) || errors.As(err, &writeErr) {
		return "success"
	}
	return metricOutcome(err)
}

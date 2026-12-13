package daemon

import (
	"errors"
	"time"

	"rex-tg/internal/registry"
	"rex-tg/internal/telegram"
)

// logTelegramOperation records safe request metadata. It never records request
// bodies, Telegram IDs, API descriptions, or raw errors.
func (d *daemon) logTelegramOperation(operation, method string, attempt int, started time.Time, err error, extra ...any) {
	if d.log == nil || err == nil || telegram.Classify(err) == telegram.ClassNotModified {
		return
	}
	attrs := []any{
		"operation", operation,
		"method", method,
		"attempt", attempt,
		"result", telegram.Classify(err).String(),
		"duration_ms", time.Since(started).Milliseconds(),
	}
	var api *telegram.APIError
	if errors.As(err, &api) {
		attrs = append(attrs,
			"api_code", api.Code,
			"retry_after", api.RetryAfter.String(),
			"held", api.Held,
			"local_hold", api.Local,
		)
	}
	attrs = append(attrs, extra...)
	d.log.Warn("Telegram operation", attrs...)
}

// logAgentTransition records when the registry links a process to a session or
// to an existing topic, without logging the session ID, transcript, or prompt.
func (d *daemon) logAgentTransition(c registry.Change) {
	switch c.Kind {
	case registry.SessionStarted, registry.TakeOver, registry.Resume, registry.ResumeBusy:
	default:
		return
	}
	if d.log == nil {
		return
	}
	runtime, discovery := "unknown", "unknown"
	if d.st != nil && c.ConversationID > 0 {
		if conv, err := d.st.Conversation(d.ctx, c.ConversationID); err == nil {
			runtime = string(conv.Runtime)
		}
	}
	if d.st != nil && c.PaneID > 0 {
		if pane, err := d.st.Pane(d.ctx, c.PaneID); err == nil && pane.Source != "" {
			discovery = string(pane.Source)
		}
	}
	d.log.Info("agent lifecycle",
		"stage", string(c.Kind),
		"runtime", runtime,
		"discovery", discovery,
		"topic_linked", c.ThreadID != 0,
		"new_conversation", c.NewConversation,
	)
}

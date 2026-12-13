package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"rex-tg/internal/format"
	"rex-tg/internal/miniapp"
	"rex-tg/internal/registry"
	"rex-tg/internal/store"
	"rex-tg/internal/telegram"
)

type peekBinding struct {
	Conversation store.Conversation
	Thread       *store.Thread
	Pane         *store.Pane
	State        string
}

func (d *daemon) verifiedPeekBinding(ctx context.Context, request miniapp.PeekRequest) (peekBinding, error) {
	var binding peekBinding
	switch {
	case request.Pane > 0 && request.Conv > 0:
		views, err := d.reg.Agents(ctx)
		if err != nil {
			return binding, err
		}
		for _, view := range views {
			if view.Pane.ID == request.Pane && view.Pane.ConversationID == request.Conv &&
				view.Conversation != nil && view.Conversation.ID == request.Conv &&
				((request.Thread == 0 && view.Thread == nil) || (view.Thread != nil && view.Thread.ID == request.Thread)) {
				binding.Conversation = *view.Conversation
				binding.Pane = &view.Pane
				binding.State = view.Pane.State
				if view.Thread != nil {
					binding.Thread = view.Thread
				}
				break
			}
		}
	case request.Thread > 0 && request.Pane == 0 && request.Conv > 0:
		th, conv, ok, err := d.st.CurrentTopicConversation(ctx, request.Thread, request.Conv)
		if err != nil {
			return binding, err
		}
		if ok {
			binding.Conversation = conv
			binding.Thread = &th
			if pane, found, err := d.st.PaneByConversation(ctx, conv.ID); err != nil {
				return binding, err
			} else if found {
				binding.Pane, binding.State = &pane, pane.State
			}
		}
	}
	if binding.Conversation.ID == 0 {
		return peekBinding{}, errors.New("daemon: session changed")
	}
	return binding, nil
}

func (d *daemon) conversationPeek(ctx context.Context, request miniapp.PeekRequest) (peekBinding, []registry.ConversationMessage, error) {
	binding, err := d.verifiedPeekBinding(ctx, request)
	if err != nil {
		return peekBinding{}, nil, err
	}
	messages, err := d.reg.RecentMessages(ctx, binding.Conversation.ID)
	if err != nil {
		return peekBinding{}, nil, err
	}
	return binding, messages, nil
}

type agentPeek struct {
	Mode   string
	Pane   int64
	Conv   int64
	Thread int64
	Name   string
	Rex    string
	Agent  string
	State  string
}

func renderAgentPeek(view agentPeek, messages []registry.ConversationMessage, readErr error) (string, *telegram.InlineKeyboardMarkup) {
	var b strings.Builder
	b.WriteString("<b>👁 Conversation peek</b>")
	if view.Name != "" {
		fmt.Fprintf(&b, "\n%s", esc(noAutoLink(view.Name)))
	}
	if view.Rex != "" {
		fmt.Fprintf(&b, "\nRex: %s", esc(noAutoLink(view.Rex)))
	}
	if view.Agent != "" || view.State != "" {
		meta := strings.TrimSpace(strings.Join([]string{view.Agent, view.State}, " · "))
		fmt.Fprintf(&b, "\n%s", esc(meta))
	}
	switch {
	case readErr != nil:
		b.WriteString("\n\nConversation history is unavailable. Refresh the agent list and try again.")
	case len(messages) == 0:
		b.WriteString("\n\nNo conversation messages are available yet.")
	default:
		for _, message := range messages {
			role := view.Agent
			if message.Role == "user" {
				role = "You"
			}
			if role == "" {
				role = "Assistant"
			}
			fmt.Fprintf(&b, "\n\n<b>%s</b>\n%s", esc(role), format.Escape(truncateTelegramPeek(message.Text)))
		}
		fmt.Fprintf(&b, "\n\n<i>Read-only preview · latest %d messages</i>", len(messages))
	}
	refresh := fmt.Sprintf("pr:%s:%d:%d:%d", view.Mode, view.Pane, view.Conv, view.Thread)
	rows := [][]telegram.InlineKeyboardButton{{
		{Text: "↻ Refresh", CallbackData: refresh},
		{Text: "Close preview", CallbackData: "pc"},
	}}
	if readErr == nil && view.Mode == "attach" && view.Pane > 0 && view.Conv > 0 {
		rows = append(rows, []telegram.InlineKeyboardButton{{
			Text: "Attach", CallbackData: fmt.Sprintf("pa:%d:%d", view.Pane, view.Conv),
		}})
	}
	return b.String(), &telegram.InlineKeyboardMarkup{InlineKeyboard: rows}
}

func truncateTelegramPeek(text string) string {
	const maxRunes = 120
	runes := []rune(text)
	if len(runes) <= maxRunes {
		return text
	}
	return string(runes[:maxRunes-1]) + "…"
}

func (d *daemon) agentPeekButton(cb *telegram.CallbackQuery, mode string, pane, conv, thread int64, refresh bool) {
	d.answerCallback(cb.ID, "Loading conversation…", false)
	d.spawn(func() {
		request := miniapp.PeekRequest{Pane: pane, Thread: thread, Conv: conv}
		binding, messages, err := d.conversationPeek(d.ctx, request)
		view := agentPeek{Mode: mode, Pane: pane, Conv: conv, Thread: thread}
		if err == nil {
			agent := registry.AgentView{
				Runtime: binding.Conversation.Runtime, Conversation: &binding.Conversation, Thread: binding.Thread,
			}
			if binding.Pane != nil {
				agent.Pane = *binding.Pane
				view.Pane = binding.Pane.ID
				view.Rex = rexPaneIdentity(agent)
				_, view.State = stateEmoji(binding.State)
			} else {
				view.Rex = "pane unavailable"
				if binding.Thread != nil && binding.Thread.Status == store.ThreadOffline {
					view.State = "stopped"
				}
			}
			view.Name = agentDisplayName(agent)
			view.Agent = runtimeName(binding.Conversation.Runtime)
		}
		text, markup := renderAgentPeek(view, messages, err)
		if refresh {
			d.editMessage(cb.Message.Chat.ID, cb.Message.MessageID, text, markup)
			return
		}
		if _, sendErr := d.sendNow(cb.Message.Chat.ID, cb.Message.MessageThreadID, text, markup); sendErr != nil {
			d.log.Warn("conversation preview: send", "result", telegram.Classify(sendErr).String())
		}
	})
}

func (d *daemon) closeAgentPeek(cb *telegram.CallbackQuery) {
	d.answerCallback(cb.ID, "", false)
	d.editMessage(cb.Message.Chat.ID, cb.Message.MessageID, "👁 Conversation preview closed. The agent list is below.", nil)
}

func validPeekMode(mode string) bool {
	return mode == "agents" || mode == "attach"
}

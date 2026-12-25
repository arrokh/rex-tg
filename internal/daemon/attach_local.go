package daemon

import (
	"context"
	"time"

	"rex-tg/internal/miniapp"
	"rex-tg/internal/registry"
	"rex-tg/internal/store"
)

// attachBlock is `rex-tg attach`: it returns the topic of the agent session
// in a Rex block, and makes one when the session has none. A topic that
// exists is only reported; nothing is posted. A new topic goes through
// openTopic, so the rules of the Open button hold: one topic at a time per
// pane, no second try after an unknown outcome, and no replacement for a
// topic that the user deleted. It runs in the HTTP worker.
func (d *daemon) attachBlock(ctx context.Context, block string) (miniapp.AttachResult, error) {
	var none miniapp.AttachResult
	scan, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := d.scanAndWait(scan); err != nil {
		return none, attachError("Could not refresh the Rex agents. Try again.")
	}
	v, err := d.agentInBlock(ctx, block)
	if err != nil {
		return none, err
	}
	if v.Thread != nil && v.Thread.Status != store.ThreadClosed && !d.topicTerminating(v.Thread.ID) {
		unlock := d.lockTopic(v.Thread.ID)
		check := d.checkTopicFor(*v.Thread, "topic_attach_check")
		unlock()
		// An unknown answer (Telegram is slow or offline) keeps the link, as
		// the Open button does. Only a missing topic goes on to openTopic.
		if check == topicCheckPresent || check == topicCheckUnknown {
			return d.attachResult(miniapp.AttachExists, *v.Thread), nil
		}
	}

	type answer struct {
		text  string
		alert bool
	}
	ans := make(chan answer, 1)
	d.emit(evLater{f: func() {
		d.openTopic(v.Pane.ID, 0, "cli_attach", func(text string, alert bool) {
			select {
			case ans <- answer{text, alert}:
			default:
			}
		})
	}})
	created := false
	t := time.NewTimer(d.timing.ControlOpenWait)
	defer t.Stop()
	select {
	case a := <-ans:
		if a.alert {
			return none, attachError(a.text)
		}
		if a.text == topicNotSentText {
			return none, attachError(topicNotSentText + " Try again when the connection is back.")
		}
		if a.text == "Opening…" {
			return none, attachError("This session's topic is being opened already. Look in Telegram in a moment.")
		}
		created = a.text == topicCreatedText
	case <-t.C:
		return none, errAttachUnconfirmed
	case <-ctx.Done():
		return none, ctx.Err()
	case <-d.ctx.Done():
		return none, attachError("rex-tg is stopping.")
	}
	old := v.Thread
	v, err = d.agentInBlock(ctx, block)
	if err != nil {
		return none, err
	}
	if v.Thread == nil || v.Thread.Status == store.ThreadClosed {
		return none, errAttachUnconfirmed
	}
	if !created {
		// openTopic could not say that it made one. The topic that was gone
		// before is no answer; any other one was made meanwhile.
		if old != nil && old.ID == v.Thread.ID {
			return none, errAttachUnconfirmed
		}
		return d.attachResult(miniapp.AttachExists, *v.Thread), nil
	}
	return d.attachResult(miniapp.AttachCreated, *v.Thread), nil
}

// attachError is an error whose text the user reads as it is.
type attachError string

func (e attachError) Error() string { return string(e) }

const errAttachUnconfirmed = attachError("Telegram did not confirm the topic. It may exist already: look in Telegram before you try again.")

func (d *daemon) attachResult(status string, th store.Thread) miniapp.AttachResult {
	return miniapp.AttachResult{Status: status, Name: th.Name, Link: d.topicLink(th.MessageThreadID)}
}

// agentInBlock finds the agent of a Rex block. The errors are shown to the user.
func (d *daemon) agentInBlock(ctx context.Context, block string) (registry.AgentView, error) {
	views, err := d.reg.Agents(ctx)
	if err != nil {
		return registry.AgentView{}, attachError("Could not list the Rex agents. Try again.")
	}
	for _, v := range views {
		if v.Pane.Block != block {
			continue
		}
		if v.Conversation == nil {
			return v, attachError("rex-tg does not know this pane's session yet. Send the agent one prompt, then try again. If it stays so, run rex-tg doctor.")
		}
		return v, nil
	}
	return registry.AgentView{}, attachError("rex-tg sees no coding agent in this Rex pane. Run rex-tg doctor to check the hooks.")
}

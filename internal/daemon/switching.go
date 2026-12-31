package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"rex-tg/internal/agents"
	"rex-tg/internal/format"
	"rex-tg/internal/store"
)

// A setting change (/model, /effort, Config) is typed like a message, and then
// followed on the screen (agents.Switch). A value is current only when the
// agent confirmed it, on the screen or in the transcript. Until then it is
// kept as typed.

// typedKey is the key of a value that was typed but not confirmed, in the
// values of a session.
func typedKey(control string) string { return "typed:" + control }

// expectedValues are the values that a session has once the agent took the
// typed ones. A command that needs both settings uses them, so a second change
// does not undo the first.
func expectedValues(cur map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range cur {
		if name, ok := strings.CutPrefix(k, "typed:"); ok {
			out[name] = v
		} else if cur[typedKey(k)] == "" {
			out[k] = v
		}
	}
	return out
}

// switchOf returns what follows a queued setting change on the screen (core).
// It is nil for other rows, such as a /rename.
func (d *daemon) switchOf(rt agents.Runtime, in store.Inbound) (agents.Switcher, agents.Switch) {
	p, ok := d.ctlPending[in.UpdateID]
	sw, can := d.adapters[rt].(agents.Switcher)
	if !ok || !can {
		return nil, nil
	}
	values := p.all()
	for _, name := range []string{"model", "effort"} {
		if v := values[name]; v != "" {
			return sw, sw.NewSwitch(name, v)
		}
	}
	return nil, nil
}

// all are the values that the command sets.
func (p ctlSet) all() map[string]string {
	if len(p.values) == 0 && p.name != "" {
		return map[string]string{p.name: p.value}
	}
	return p.values
}

const maxSwitchKeys = 80

// followSwitch presses the keys of a change until the agent confirms or
// refuses it (worker). The change's text was typed. The zero step means that
// the agent said nothing in time. confirmed reports a change that the
// transcript already shows; it is nil when the change needs keys.
func (d *daemon) followSwitch(ctx context.Context, threadID, updateID int64, pane store.Pane, sw agents.Switch, confirmed func() bool, midTurn bool) agents.SwitchStep {
	wait := d.timing.SwitchWait
	if midTurn {
		wait *= 2 // Claude Code shows its answers one after another, each for some seconds
	}
	maybeOpen := agents.SwitchStep{Fail: "the agent's list did not react, and it may still be open. Look at the pane"}
	unlock, err := d.beginPaneInput(ctx, pane.Session, pane.Block)
	if err != nil {
		if confirmed == nil {
			return maybeOpen
		}
		return agents.SwitchStep{}
	}
	defer unlock()
	press := func(key string) error {
		if err := d.deliveryCheck(ctx, threadID, updateID, pane); err != nil {
			return err
		}
		return d.rx.SendKeys(ctx, pane.Session, pane.Block, key)
	}
	deadline := time.Now().Add(wait)
	screen, keys := "", 0
	for time.Now().Before(deadline) {
		if !sleepCtx(ctx, d.timing.SwitchPoll) {
			return agents.SwitchStep{}
		}
		if confirmed != nil && confirmed() {
			return agents.SwitchStep{Done: true}
		}
		s, err := d.rx.Capture(ctx, pane.Session, pane.Block)
		if err != nil {
			continue
		}
		screen = s
		step := sw.Step(screen)
		if step.Key != "" {
			if keys++; keys > maxSwitchKeys {
				break
			}
			if err := press(step.Key); err != nil {
				return agents.SwitchStep{Fail: "rex-tg stopped in the middle, because " + switchStop(err) + ". Look at the pane"}
			}
			deadline = time.Now().Add(wait)
		}
		if step.Done || step.Fail != "" {
			return step
		}
	}
	if screen == "" && confirmed == nil {
		return maybeOpen // nothing was read, so nothing is pressed
	}
	if key := sw.Cancel(screen); key != "" {
		if err := press(key); err != nil || !sleepCtx(ctx, d.timing.SwitchPoll) {
			return maybeOpen
		}
		if s, err := d.rx.Capture(ctx, pane.Session, pane.Block); err != nil || sw.Cancel(s) != "" {
			return maybeOpen
		}
		return agents.SwitchStep{Fail: "the agent's list did not react"}
	}
	return agents.SwitchStep{}
}

func switchStop(err error) string {
	for _, known := range []error{errPausedBefore, errGoneBefore, errTargetBefore, errRetryBefore} {
		if errors.Is(err, known) {
			return known.Error()
		}
	}
	return "a key could not be sent"
}

// settingNotice queues a setting: notice only while the stored owner is
// still the paired one: the typed row was authorized by that pairing, and
// its result must not post to the old owner's topic after unpair. The
// insert is conditional on the owner in its own transaction, like
// replyTopic, so an unpair committing between a check and a plain enqueue
// cannot leave a fresh notice behind its sweep of pending notices.
func (d *daemon) settingNotice(thread int64, key, html string) {
	it := store.OutboxItem{
		ThreadID: thread, Key: key, Kind: "notice", Silent: true,
		Parts: []store.PartContent{{Content: html, Format: store.FormatHTML}},
	}
	if _, _, owner, err := d.st.EnqueueIfOwnerChat(d.ctx, it, d.kb.ownerChat.Load()); err != nil {
		d.log.Warn("enqueue setting notice", "thread", thread, "err", err)
	} else if owner {
		d.snd.Wake()
	}
}

// settingTyped ends a setting change that was typed (core). It reports whether
// the change is fine so far.
func (d *daemon) settingTyped(thread int64, in store.Inbound, rt agents.Runtime, step agents.SwitchStep, midTurn bool) bool {
	p := d.ctlPending[in.UpdateID]
	d.dropPending(in.UpdateID)
	values := p.all()
	key := fmt.Sprintf("setting:%d", in.UpdateID)
	names := d.settingText(rt, values)
	done := "✅ " + names + ", for this session."
	if midTurn {
		done += " The answer that is being written keeps the old value; the next one uses the new."
	}
	// Asked, and what the agent said: a value that differs can be traced.
	d.log.Info("setting change", "thread", thread, "runtime", rt, "asked", values,
		"confirmed", step.Done, "values", step.Values, "failed", step.Fail != "", "missing", step.Missing, "mid_turn", midTurn)
	switch {
	case step.Fail != "":
		if step.Missing {
			d.noteMissingModel(p.conv, values["model"])
		}
		d.settingNotice(thread, key, "⚠️ Not changed to "+names+": "+format.Escape(format.Redact(step.Fail))+".")
		return false
	case step.Done:
		if len(step.Values) > 0 {
			d.ctlMerge(p.conv, step.Values, false)
		}
		// The agent took the command, so the next one need not wait.
		if pane, ok, err := d.st.PaneByConversation(d.ctx, p.conv); err == nil && ok {
			if err := d.reg.MarkTaken(d.ctx, pane.ID); err != nil {
				d.log.Warn("setting: end the busy window", "err", err)
			}
		}
		d.settingNotice(thread, key, done)
	default:
		cur, typed := d.controlValues(p.conv), map[string]string{}
		for k, v := range values {
			if cur[k] != v {
				typed[typedKey(k)] = v
			}
		}
		if len(typed) == 0 { // the transcript was faster
			d.settingNotice(thread, key, done)
			return true
		}
		d.ctlMerge(p.conv, typed, false)
		d.settingNotice(thread, key, "⚙️ Typed "+names+". The agent has not confirmed it yet; Config shows it when it does.")
	}
	return true
}

// settingText names values for the user, such as "Model: Opus 5.6".
func (d *daemon) settingText(rt agents.Runtime, values map[string]string) string {
	var parts []string
	if ctrl, ok := d.adapters[rt].(agents.Controller); ok {
		for _, c := range ctrl.Controls() {
			if v := values[c.Name]; v != "" {
				parts = append(parts, format.Escape(c.Title)+": <b>"+format.Escape(c.Label(v))+"</b>")
			}
		}
	}
	return strings.Join(parts, " · ")
}

// effortProblem tells why a model does not take an effort level, or "".
func (d *daemon) effortProblem(rt agents.Runtime, model, effort string) string {
	l, ok := d.adapters[rt].(agents.ModelLister)
	if !ok || effort == "" {
		return ""
	}
	m, ok := agents.FindModel(l.Models(), model)
	if !ok || slices.Contains(m.Efforts, effort) {
		return ""
	}
	if len(m.Efforts) == 0 {
		return m.Name + " has no effort levels."
	}
	return fmt.Sprintf("%s does not have the effort %s. Use: %s", m.Name, effort, strings.Join(m.Efforts, ", "))
}

// Models that an account does not have. Claude Code tells only in its picker,
// so rex-tg remembers what it did not find there, for a day.
const missingModelAge = 24 * time.Hour

func missingModelsKey(conv store.Conversation) string {
	profile := transcriptProfile(conv.Transcript, "projects")
	if profile == "" {
		return ""
	}
	return "model_missing:" + profile
}

func (d *daemon) missingModels(conv store.Conversation) map[string]int64 {
	out := map[string]int64{}
	key := missingModelsKey(conv)
	if key == "" || d.st == nil {
		return out
	}
	if v, ok, err := d.st.Get(d.ctx, key); err == nil && ok {
		_ = json.Unmarshal([]byte(v), &out)
	}
	for id, at := range out {
		if d.now().Sub(time.Unix(at, 0)) > missingModelAge {
			delete(out, id)
		}
	}
	return out
}

func (d *daemon) noteMissingModel(convID int64, model string) {
	conv, err := d.st.Conversation(d.ctx, convID)
	key := missingModelsKey(conv)
	if err != nil || key == "" || model == "" {
		return
	}
	missing := d.missingModels(conv)
	missing[model] = d.now().Unix()
	if b, err := json.Marshal(missing); err == nil {
		if err := d.st.Set(d.ctx, key, string(b)); err != nil {
			d.log.Warn("keep a missing model", "err", err)
		}
	}
}

// settingFailed ends the row of a change that the agent did not take (core).
func (d *daemon) settingFailed(in store.Inbound) {
	if err := d.st.SetInboundState(d.ctx, in.UpdateID, store.InboundRefused, "the setting was not changed", d.now()); err != nil {
		d.log.Warn("setting: state", "err", err)
	}
	d.react(in, "👎")
	delete(d.extra, in.UpdateID) // 👎 is its last reaction
}

// waitingSettings are the values of queued changes of a session, by control.
func (d *daemon) waitingSettings(ctx context.Context, conv int64) map[string]string {
	out := map[string]string{}
	keys, err := d.st.KeysWithPrefix(ctx, "ctl_pending:")
	if err != nil {
		return out
	}
	for _, k := range keys {
		var p struct {
			Conv   int64             `json:"conv"`
			Name   string            `json:"name"`
			Value  string            `json:"value"`
			Values map[string]string `json:"values"`
		}
		if v, ok, err := d.st.Get(ctx, k); err != nil || !ok || json.Unmarshal([]byte(v), &p) != nil || p.Conv != conv {
			continue
		}
		for name, v := range (ctlSet{name: p.Name, value: p.Value, values: p.Values}).all() {
			out[name] = v
		}
	}
	return out
}

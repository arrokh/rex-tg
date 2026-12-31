package daemon

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"rex-tg/internal/agents"
	"rex-tg/internal/automation"
	"rex-tg/internal/format"
	"rex-tg/internal/store"
)

// tickAutomations admits only persisted, due occurrences. File-ready sources
// return bounded data and never provide executable instructions.
func (d *daemon) tickAutomations(now time.Time) {
	if now.Sub(d.automationLastCheck) < d.timing.AutomationCheck || d.ownerUser == 0 {
		return
	}
	d.automationLastCheck = now
	defs, err := d.st.DueAutomationDefinitions(d.ctx, d.ownerUser, now)
	if err != nil {
		d.log.Warn("automations: list due", "err", err)
		return
	}
	for _, def := range defs {
		if def.Action == automation.Pi && d.paused.Load() {
			continue
		}
		if def.Trigger.Kind == automation.Event {
			d.tickEventAutomation(def, now)
			continue
		}
		if ok, err := d.ownerStillPaired(d.ctx); err != nil {
			d.log.Warn("automations: check the paired owner", "id", def.ID, "err", err)
			continue
		} else if !ok {
			continue
		}
		run, claimed, err := d.st.ClaimClockRunIfOwnerChat(d.ctx, d.kb.ownerChat.Load(), d.ownerUser, def.ID, def.Revision, now)
		if err != nil {
			d.log.Warn("automations: claim", "id", def.ID, "err", err)
			continue
		}
		if !claimed {
			continue
		}
		if run.State == automation.Skipped {
			_, _ = d.st.SkipAutomationRun(d.ctx, run.ID, "Occurrence skipped; it was late or another run is still unresolved.")
			continue
		}
		if def.Action == automation.Reminder {
			d.finishAutomationRun(def, run, automation.Succeeded, def.Text)
		} else {
			d.startAutomationRun(def, run)
		}
	}
}

func (d *daemon) tickEventAutomation(def automation.Definition, now time.Time) {
	// Before the watched file is read or the poll deferred: after unpair
	// the old daemon must not keep reading it or mutating poll state.
	if ok, err := d.ownerStillPaired(d.ctx); err != nil {
		d.log.Warn("automations: check the paired owner", "id", def.ID, "err", err)
		return
	} else if !ok {
		return
	}
	path := def.WatchPath
	if strings.HasPrefix(path, "~/") {
		path = filepath.Join(d.home, path[2:])
	}
	sample, err := automation.ReadFileObservation(path, d.home)
	if err != nil {
		if deferErr := d.st.DeferAutomationPollIfOwnerChat(d.ctx, d.kb.ownerChat.Load(), d.ownerUser, def.ID, def.Revision, now); deferErr != nil {
			d.log.Warn("automations: defer event poll", "id", def.ID, "err", deferErr)
		}
		d.log.Warn("automations: event source unavailable", "id", def.ID, "err", err)
		return
	}
	run, claimed, err := d.st.ObserveAutomationIfOwnerChat(d.ctx, d.kb.ownerChat.Load(), d.ownerUser, def.ID, def.Revision, sample, now)
	if err != nil {
		d.log.Warn("automations: observe event", "id", def.ID, "err", err)
		return
	}
	if !claimed {
		return
	}
	if run.State != automation.Running {
		_, _ = d.st.SkipAutomationRun(d.ctx, run.ID, "Event skipped; another run is still active or unresolved.")
		return
	}
	d.startAutomationRun(def, run)
}

func (d *daemon) startAutomationRun(def automation.Definition, run automation.Run) {
	select {
	case d.automationSlots <- struct{}{}:
	default:
		_, err := d.st.SkipAutomationRun(d.ctx, run.ID, "Skipped because another Pi automation is running.")
		if err != nil {
			d.log.Warn("automations: record concurrency skip", "id", def.ID, "err", err)
		}
		return
	}
	d.spawn(func() {
		defer func() { <-d.automationSlots }()
		if ok, err := d.ownerStillPaired(d.ctx); err != nil || !ok {
			// Claimed before unpair, not yet dispatched: skip it, so the
			// run does not become unknown after the restart. The recorded
			// reason tells a revocation from a store read error.
			reason := "Skipped because the paired owner changed."
			if err != nil {
				reason = "Skipped because the paired owner could not be checked."
			}
			if _, err := d.st.SkipAutomationRun(d.ctx, run.ID, reason); err != nil {
				d.log.Warn("automations: record owner-change skip", "id", def.ID, "err", err)
			}
			return
		}
		ctx, cancel := context.WithTimeout(d.ctx, automation.PiTextTimeout)
		defer cancel()
		runner := d.automationRun
		if runner == nil {
			runner = func(ctx context.Context, prompt string) (string, error) {
				return automation.RunPiText(ctx, d.piExecutable(), prompt)
			}
		}
		result, err := runner(ctx, def.Text)
		if d.ctx.Err() != nil {
			// Startup recovery will label the launch unknown. Do not replay it.
			return
		}
		state := automation.Succeeded
		if err != nil {
			state, result = automation.Failed, piFailure(err)
		}
		d.finishAutomationRun(def, run, state, result)
	})
}

func piFailure(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "Pi timed out. This run will not be retried automatically."
	case strings.Contains(err.Error(), "output exceeded"):
		return "Pi output exceeded the 32 KiB limit. This run will not be retried automatically."
	default:
		return "Pi could not complete this run. This run will not be retried automatically."
	}
}

// finishAutomationRun stores the exact-origin inbox result and, if the topic
// still points to that same conversation, queues its notice atomically.
func (d *daemon) finishAutomationRun(def automation.Definition, run automation.Run, state, result string) {
	result = format.Redact(strings.ToValidUTF8(result, "�"))
	if def.Action == automation.Pi {
		result = format.Truncate(result, 3500)
	}
	noticeText := result
	if def.Action == automation.Pi {
		noticeText = format.Truncate(result, 500)
	}
	if noticeText == "" {
		noticeText = "No text was returned."
	}
	head := "🤖 <b>" + format.Escape(format.Redact(def.Name)) + "</b>"
	if def.Action == automation.Reminder {
		head = "⏰ <b>Reminder</b>"
	}
	if state == automation.Failed {
		head = "⚠️ <b>" + format.Escape(format.Redact(def.Name)) + "</b>"
	}
	if def.Action == automation.Pi && len([]rune(result)) > 500 {
		noticeText += "\n\n<i>The full stored result is available in Panel → Automations.</i>"
	}
	body := format.Escape(noticeText)
	if state == automation.Failed {
		body = format.Escape(result)
	}
	item := &store.OutboxItem{
		ThreadID: def.Thread, Key: "automation-result:" + run.ID, Kind: "notice", Silent: true,
		Parts: []store.PartContent{{Content: head + "\n" + body, Format: store.FormatHTML}},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	completed, queued, err := d.st.CompleteAutomationRunForOrigin(ctx, def.Owner, run.ID, state, result, item)
	if err != nil {
		d.log.Warn("automations: save result", "id", def.ID, "err", err)
		return
	}
	if !completed {
		return
	}
	if queued {
		d.snd.Wake()
	}
}

func (d *daemon) piExecutable() string {
	launch := d.cfg.Input(agents.Pi).Launch
	if len(launch) != 1 || filepath.Base(launch[0]) != "pi" {
		return ""
	}
	name := launch[0]
	if filepath.IsAbs(name) {
		if executableFile(name) {
			return name
		}
		return ""
	}
	if strings.ContainsRune(name, filepath.Separator) {
		return ""
	}
	if found, err := exec.LookPath(name); err == nil {
		return found
	}
	for _, candidate := range []string{
		filepath.Join(d.home, ".pi", "agent", "bin", "pi"),
		filepath.Join(d.home, ".local", "bin", "pi"),
		"/opt/homebrew/bin/pi",
		"/usr/local/bin/pi",
	} {
		if executableFile(candidate) {
			return candidate
		}
	}
	return ""
}

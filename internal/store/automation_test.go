package store

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"rex-tg/internal/automation"
)

func TestUnknownRunCanBeAcknowledgedWithoutRetryingOccurrence(t *testing.T) {
	s := newStore(t)
	d := automation.Definition{
		ID: "unknown-fixture", Owner: 1234, Thread: 1, Origin: 2, Runtime: "pi",
		Name: "Daily note", Action: automation.Reminder, Text: "Review the notes",
		Trigger: automation.Trigger{Kind: automation.Interval, At: t0, Minutes: 5}, Expires: t0.Add(time.Hour),
	}
	if !must(s.SaveAutomationDraft(ctx, d)) || !must(s.EnableAutomation(ctx, d.Owner, d.ID, 1, t0)) {
		t.Fatal("recurring reminder was not enabled")
	}
	first, claimed, err := s.ClaimClockRun(ctx, d.Owner, d.ID, 2, t0.Add(5*time.Minute))
	noErr(t, err)
	if !claimed {
		t.Fatal("first occurrence was not claimed")
	}
	noErr(t, s.RecoverAutomationRuns(ctx))
	second, claimed, err := s.ClaimClockRun(ctx, d.Owner, d.ID, 2, t0.Add(10*time.Minute))
	noErr(t, err)
	if !claimed || second.State != automation.Skipped {
		t.Fatalf("unknown occurrence did not block overlap: %+v claimed=%v", second, claimed)
	}
	latest := must(s.AutomationRuns(ctx, d.Owner, d.ID, 1))
	unknown := must(s.UnknownAutomationRun(ctx, d.Owner, d.ID))
	if len(latest) != 1 || latest[0].State != automation.Skipped ||
		unknown == nil || unknown.ID != first.ID || unknown.State != automation.Unknown {
		t.Fatalf("latest run hides unresolved outcome: latest=%+v unknown=%+v", latest, unknown)
	}
	if !must(s.ResolveUnknownAutomationRun(ctx, d.Owner, d.ID, 2, first.ID)) {
		t.Fatal("owner acknowledgment was not recorded")
	}
	rows := must(s.AutomationRuns(ctx, d.Owner, d.ID, 10))
	if len(rows) != 2 || rows[1].ID != first.ID || rows[1].State != automation.Resolved {
		t.Fatalf("runs after acknowledgment = %+v", rows)
	}
	third, claimed, err := s.ClaimClockRun(ctx, d.Owner, d.ID, 2, t0.Add(15*time.Minute))
	noErr(t, err)
	if !claimed || third.State != automation.Running {
		t.Fatalf("future occurrence did not resume after acknowledgment: %+v claimed=%v", third, claimed)
	}
}

func TestAutomationHistoryPrunesAfterTerminalRetention(t *testing.T) {
	s := newStore(t)
	d := automation.Definition{
		ID: "retention-fixture", Owner: 1234, Thread: 1, Origin: 2, Runtime: "pi",
		Name: "One time", Action: automation.Reminder, Text: "Review the notes",
		Trigger: automation.Trigger{Kind: automation.Once, At: t0.Add(time.Hour)},
	}
	if !must(s.SaveAutomationDraft(ctx, d)) || !must(s.EnableAutomation(ctx, d.Owner, d.ID, 1, t0)) {
		t.Fatal("one-time reminder was not enabled")
	}
	run, claimed, err := s.ClaimClockRun(ctx, d.Owner, d.ID, 2, t0.Add(time.Hour))
	noErr(t, err)
	if !claimed || !must(s.CompleteAutomationRun(ctx, run.ID, automation.Succeeded, "done")) {
		t.Fatal("one-time run did not complete")
	}
	s.now = func() time.Time { return t0.Add(2 * time.Hour) }
	if !must(s.StopAutomation(ctx, d.Owner, d.ID, 2, true)) {
		t.Fatal("completed item was not deleted")
	}
	cutoff := t0.Add(30*24*time.Hour + 2*time.Hour)
	noErr(t, s.Prune(ctx, cutoff))
	if _, err := s.Automation(ctx, d.Owner, d.ID); err != nil {
		t.Fatalf("item exactly at retention cutoff was pruned: %v", err)
	}
	noErr(t, s.Prune(ctx, cutoff.Add(time.Millisecond)))
	if _, err := s.Automation(ctx, d.Owner, d.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted automation remains after retention: %v", err)
	}
	if runs := must(s.AutomationRuns(ctx, d.Owner, d.ID, 10)); len(runs) != 0 {
		t.Fatalf("pruned run history remains: %+v", runs)
	}
}

func TestEventEnableStoresBaselineBeforeAnyPoll(t *testing.T) {
	s := newStore(t)
	d := automation.Definition{
		ID: "event-approval-baseline", Owner: 1234, Thread: 1, Origin: 2, Runtime: "pi",
		Name: "Backup ready", Action: automation.Pi, Preset: automation.PiTextPreset, Text: "Inspect",
		WatchPath: "/tmp/backup.json", Trigger: automation.Trigger{Kind: automation.Event, Source: "file-ready", Minutes: 5},
		Expires: t0.Add(time.Hour),
	}
	if !must(s.SaveAutomationDraft(ctx, d)) {
		t.Fatal("event draft was not saved")
	}
	baseline := automation.Observation{Generation: "already-ready", Ready: true}
	if !must(s.EnableEventAutomation(ctx, d.Owner, d.ID, 1, t0, baseline)) {
		t.Fatal("event draft was not enabled")
	}
	active := must(s.Automation(ctx, d.Owner, d.ID))
	if active.Revision != 2 || !active.Next.Equal(t0.Add(5*time.Minute)) {
		t.Fatalf("active event = %+v", active)
	}
	if _, claimed := observeAutomation(t, s, d, active.Revision, baseline, 5*time.Minute); claimed {
		t.Fatal("the approval baseline triggered a run")
	}
	run, claimed := observeAutomation(t, s, d, active.Revision, automation.Observation{Generation: "new-ready", Ready: true}, 10*time.Minute)
	if !claimed || run.Occurrence != "event:file-ready:new-ready" {
		t.Fatalf("new generation = %+v, claimed=%v", run, claimed)
	}
}

func observeAutomation(t *testing.T, s *Store, d automation.Definition, revision int64, sample automation.Observation, after time.Duration) (automation.Run, bool) {
	t.Helper()
	run, claimed, err := s.ObserveAutomation(ctx, d.Owner, d.ID, revision, sample, t0.Add(after))
	noErr(t, err)
	return run, claimed
}

func TestDeferEventPollUsesConfiguredInterval(t *testing.T) {
	s := newStore(t)
	d := automation.Definition{
		ID: "event-poll-interval", Owner: 1234, Thread: 1, Origin: 2, Runtime: "pi",
		Name: "Backup ready", Action: automation.Pi, Preset: automation.PiTextPreset, Text: "Inspect",
		WatchPath: "/tmp/backup.json", Trigger: automation.Trigger{Kind: automation.Event, Source: "file-ready", Minutes: 15},
		Expires: t0.Add(time.Hour),
	}
	if !must(s.SaveAutomationDraft(ctx, d)) || !must(s.EnableAutomation(ctx, d.Owner, d.ID, 1, t0)) {
		t.Fatal("event draft was not enabled")
	}
	noErr(t, s.DeferAutomationPoll(ctx, d.Owner, d.ID, 2, t0))
	early := must(s.DueAutomationDefinitions(ctx, d.Owner, t0.Add(14*time.Minute)))
	if len(early) != 0 {
		t.Fatalf("poll was due before its configured interval: %+v", early)
	}
	due := must(s.DueAutomationDefinitions(ctx, d.Owner, t0.Add(15*time.Minute)))
	if len(due) != 1 || due[0].ID != d.ID {
		t.Fatalf("poll not due after 15 minutes: %+v", due)
	}
}

func TestDeferEventPollFinishesExpiredAutomation(t *testing.T) {
	s := newStore(t)
	d := automation.Definition{
		ID: "expired-event-poll", Owner: 1234, Thread: 1, Origin: 2, Runtime: "pi",
		Name: "Backup ready", Action: automation.Pi, Preset: automation.PiTextPreset, Text: "Inspect",
		WatchPath: "/tmp/backup.json", Trigger: automation.Trigger{Kind: automation.Event, Source: "file-ready", Minutes: 15},
		Expires: t0.Add(time.Hour),
	}
	if !must(s.SaveAutomationDraft(ctx, d)) || !must(s.EnableAutomation(ctx, d.Owner, d.ID, 1, t0)) {
		t.Fatal("event draft was not enabled")
	}
	noErr(t, s.DeferAutomationPoll(ctx, d.Owner, d.ID, 2, d.Expires))
	got := must(s.Automation(ctx, d.Owner, d.ID))
	if got.State != automation.Finished || !got.Next.IsZero() {
		t.Fatalf("expired event automation remains scheduled: %+v", got)
	}
	due := must(s.DueAutomationDefinitions(ctx, d.Owner, d.Expires.Add(24*time.Hour)))
	if len(due) != 0 {
		t.Fatalf("expired event automation remains due: %+v", due)
	}
}

func TestReadyTransitionClaimsOneOccurrenceAcrossRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	s, err := Open(path)
	noErr(t, err)
	defer func() { _ = s.Close() }()
	d := automation.Definition{
		ID: "event-fixture", Owner: 1234, Thread: 1, Origin: 2, Runtime: "pi", Name: "Backup ready",
		Action: automation.Pi, Preset: automation.PiTextPreset, Text: "Inspect the backup", WatchPath: "/tmp/backup.json",
		Trigger: automation.Trigger{Kind: automation.Event, Source: "file-ready", Minutes: 5}, Expires: t0.Add(time.Hour),
	}
	if !must(s.SaveAutomationDraft(ctx, d)) || !must(s.EnableAutomation(ctx, d.Owner, d.ID, 1, t0)) {
		t.Fatal("event draft was not enabled")
	}
	observe := func(generation string, ready bool, after time.Duration) (automation.Run, bool) {
		t.Helper()
		run, claimed, err := s.ObserveAutomation(ctx, d.Owner, d.ID, 2, automation.Observation{Generation: generation, Ready: ready}, t0.Add(after))
		noErr(t, err)
		return run, claimed
	}
	if _, claimed := observe("existing", true, 0); claimed {
		t.Fatal("baseline treated as a transition")
	}
	if _, claimed := observe("next", false, time.Minute); claimed {
		t.Fatal("not-ready record triggered work")
	}
	noErr(t, s.Close())
	s, err = Open(path)
	noErr(t, err)
	run, claimed := observe("next", true, 2*time.Minute)
	if !claimed || run.State != automation.Running || run.Occurrence != "event:file-ready:next" {
		t.Fatalf("ready transition = %+v %t", run, claimed)
	}
	if !must(s.CompleteAutomationRun(ctx, run.ID, automation.Succeeded, "Backup is ready")) {
		t.Fatal("completion was not recorded")
	}
	for i, ready := range []bool{true, false, true} {
		if _, claimed := observe("next", ready, time.Duration(3+i)*time.Minute); claimed {
			t.Fatal("repeated generation admitted a second run")
		}
	}
}

func TestAutomationResultQueuesOnlyToTheExactOrigin(t *testing.T) {
	s := newStore(t)
	// The notice queues only while its owner is still paired. Seed the
	// paired owner the way pairing writes it: both keys (topic chat 100).
	noErr(t, s.Set(ctx, "owner_user_id", "1234"))
	noErr(t, s.Set(ctx, "owner_chat_id", "100"))
	th, origin := topic(t, s, 91)
	def := automation.Definition{
		ID: "origin-result", Owner: 1234, Thread: th.ID, Origin: origin.ID, Runtime: string(origin.Runtime),
		Name: "Reminder", Action: automation.Reminder, Text: "Review",
		Trigger: automation.Trigger{Kind: automation.Once, At: t0.Add(time.Minute)},
	}
	if !must(s.SaveAutomationDraft(ctx, def)) || !must(s.EnableAutomation(ctx, def.Owner, def.ID, 1, t0)) {
		t.Fatal("could not enable reminder")
	}
	run, claimed, err := s.ClaimClockRun(ctx, def.Owner, def.ID, 2, t0.Add(time.Minute))
	noErr(t, err)
	if !claimed {
		t.Fatal("run was not claimed")
	}
	notice := item(th.ID, "automation-result:"+run.ID, "reminder")
	completed, queued, err := s.CompleteAutomationRunForOrigin(ctx, def.Owner, run.ID, automation.Succeeded, "Review", &notice)
	noErr(t, err)
	if !completed || !queued {
		t.Fatalf("completion = %v, queued %v", completed, queued)
	}
	if _, ok, err := s.OutboxIDByKey(ctx, th.ID, notice.Key); err != nil || !ok {
		t.Fatalf("exact-origin notice not durable: %v %v", ok, err)
	}

	th2, origin2 := topic(t, s, 92)
	def2 := def
	def2.ID, def2.Thread, def2.Origin = "relinked-result", th2.ID, origin2.ID
	if !must(s.SaveAutomationDraft(ctx, def2)) || !must(s.EnableAutomation(ctx, def2.Owner, def2.ID, 1, t0)) {
		t.Fatal("could not enable second reminder")
	}
	run2, claimed, err := s.ClaimClockRun(ctx, def2.Owner, def2.ID, 2, t0.Add(time.Minute))
	noErr(t, err)
	if !claimed {
		t.Fatal("second run was not claimed")
	}
	replacement := must(s.UpsertConversation(ctx, Conversation{Runtime: origin2.Runtime, NativeID: "replacement", Transcript: "/tmp/replacement"}))
	noErr(t, s.TakeOver(ctx, th2.ID, replacement.ID))
	wrongTopic := item(th2.ID, "automation-result:"+run2.ID, "must stay in inbox")
	completed, queued, err = s.CompleteAutomationRunForOrigin(ctx, def2.Owner, run2.ID, automation.Succeeded, "retained result", &wrongTopic)
	noErr(t, err)
	if !completed || queued {
		t.Fatalf("relinked topic received result: completed=%v queued=%v", completed, queued)
	}
	if _, ok, err := s.OutboxIDByKey(ctx, th2.ID, wrongTopic.Key); err != nil || ok {
		t.Fatalf("replacement outbox exists: %v %v", ok, err)
	}
	inbox := must(s.AutomationInbox(ctx, def2.Owner, origin2.ID))
	if len(inbox) != 1 || inbox[0].Result != "retained result" {
		t.Fatalf("origin inbox lost relinked result: %+v", inbox)
	}
}

// A run that finishes after its owner unpaired (or after a different
// account paired) still saves its result, but queues no notice to the old
// owner's topic. The same account pairing again queues as before.
func TestAutomationResultAfterUnpairSavesWithoutNotice(t *testing.T) {
	s := newStore(t)
	th, origin := topic(t, s, 93)
	def := automation.Definition{
		ID: "unpaired-result", Owner: 1234, Thread: th.ID, Origin: origin.ID, Runtime: string(origin.Runtime),
		Name: "Reminder", Action: automation.Reminder, Text: "Review",
		Trigger: automation.Trigger{Kind: automation.Interval, At: t0, Minutes: 5}, Expires: t0.Add(time.Hour),
	}
	if !must(s.SaveAutomationDraft(ctx, def)) || !must(s.EnableAutomation(ctx, def.Owner, def.ID, 1, t0)) {
		t.Fatal("could not enable reminder")
	}
	finish := func(at time.Duration, result string) (completed, queued bool) {
		t.Helper()
		run, claimed, err := s.ClaimClockRun(ctx, def.Owner, def.ID, 2, t0.Add(at))
		noErr(t, err)
		if !claimed || run.State != automation.Running {
			t.Fatalf("run at %v = %+v claimed=%v", at, run, claimed)
		}
		notice := item(th.ID, "automation-result:"+run.ID, result)
		completed, queued, err = s.CompleteAutomationRunForOrigin(ctx, def.Owner, run.ID, automation.Succeeded, result, &notice)
		noErr(t, err)
		if _, ok, err := s.OutboxIDByKey(ctx, th.ID, notice.Key); err != nil || ok != queued {
			t.Fatalf("notice durable=%v, queued=%v, err=%v", ok, queued, err)
		}
		return completed, queued
	}
	// Nobody paired (unpair deleted the owner): saved, not queued.
	if completed, queued := finish(5*time.Minute, "while unpaired"); !completed || queued {
		t.Fatalf("unpaired completion = %v, queued %v, want saved without a notice", completed, queued)
	}
	// A different account paired: still not this owner's notice.
	noErr(t, s.Set(ctx, "owner_user_id", "9999"))
	noErr(t, s.Set(ctx, "owner_chat_id", "999"))
	if completed, queued := finish(10*time.Minute, "for another owner"); !completed || queued {
		t.Fatalf("other-owner completion = %v, queued %v, want saved without a notice", completed, queued)
	}
	// The same account pairs again: notices queue as before.
	noErr(t, s.Set(ctx, "owner_user_id", "1234"))
	noErr(t, s.Set(ctx, "owner_chat_id", "100"))
	if completed, queued := finish(15*time.Minute, "paired again"); !completed || !queued {
		t.Fatalf("re-paired completion = %v, queued %v, want both", completed, queued)
	}
	inbox := must(s.AutomationInbox(ctx, def.Owner, origin.ID))
	if len(inbox) != 3 {
		t.Fatalf("inbox = %+v, want all three results kept", inbox)
	}
	kept := map[string]bool{}
	for _, run := range inbox {
		kept[run.Result] = true
	}
	for _, want := range []string{"while unpaired", "for another owner", "paired again"} {
		if !kept[want] {
			t.Fatalf("inbox results = %v, want %q kept", kept, want)
		}
	}
}

func TestNewReadyGenerationCanTriggerWithoutObservedNotReadyPoll(t *testing.T) {
	s := newStore(t)
	d := automation.Definition{
		ID: "event-new-generation", Owner: 1234, Thread: 1, Origin: 2, Runtime: "pi",
		Name: "Backup ready", Action: automation.Pi, Preset: automation.PiTextPreset,
		Text: "Summarize", WatchPath: "/tmp/backup.json",
		Trigger: automation.Trigger{Kind: automation.Event, Source: "file-ready", Minutes: 5},
		Expires: t0.Add(time.Hour),
	}
	if !must(s.SaveAutomationDraft(ctx, d)) || !must(s.EnableAutomation(ctx, d.Owner, d.ID, 1, t0)) {
		t.Fatal("event draft was not enabled")
	}
	observe := func(generation string, ready bool, at time.Duration) (automation.Run, bool) {
		t.Helper()
		run, claimed, err := s.ObserveAutomation(ctx, d.Owner, d.ID, 2, automation.Observation{Generation: generation, Ready: ready}, t0.Add(at))
		noErr(t, err)
		return run, claimed
	}
	if _, claimed := observe("old", true, 0); claimed {
		t.Fatal("first observation was not a baseline")
	}
	run, claimed := observe("new-ready", true, 5*time.Minute)
	if !claimed || run.Occurrence != "event:file-ready:new-ready" {
		t.Fatalf("new ready generation = %+v, claimed=%v", run, claimed)
	}
	if _, claimed := observe("old", true, 10*time.Minute); claimed {
		t.Fatal("reappearing generation ran twice")
	}
}

func TestAutomationClaimSurvivesRestartWithoutRelaunch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	s, err := open(path, migrations[:8])
	noErr(t, err)
	noErr(t, s.Set(ctx, "sched:123", "legacy schedule"))
	noErr(t, s.Close())

	s, err = Open(path)
	noErr(t, err)
	at := t0.Add(time.Minute)
	d := automation.Definition{
		ID: "fixture", Owner: 1234, Thread: 1, Origin: 2, Runtime: "pi", Name: "Test reminder",
		Action: automation.Reminder, Text: "Review notes", Trigger: automation.Trigger{Kind: automation.Once, At: at},
	}
	if ok := must(s.SaveAutomationDraft(ctx, d)); !ok {
		t.Fatal("draft not saved")
	}
	forged := d
	forged.Revision, forged.Origin = 1, d.Origin+1
	if saved, err := s.SaveAutomationDraft(ctx, forged); err == nil || saved {
		t.Fatalf("origin change = %t %v, want rejection", saved, err)
	}
	if _, err := s.Automation(ctx, d.Owner+1, d.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other owner has access: %v", err)
	}
	if ok := must(s.EnableAutomation(ctx, d.Owner, d.ID, 0, t0)); ok {
		t.Fatal("stale review enabled a draft")
	}
	if ok := must(s.EnableAutomation(ctx, d.Owner, d.ID, 1, t0)); !ok {
		t.Fatal("approved draft was not enabled")
	}
	current := must(s.Automation(ctx, d.Owner, d.ID))
	if current.State != automation.Active || current.Revision != 2 || !current.Next.Equal(at) {
		t.Fatalf("enabled definition = %+v", current)
	}
	run, claimed, err := s.ClaimClockRun(ctx, d.Owner, d.ID, current.Revision, at)
	if err != nil || !claimed || run.Origin != d.Origin || run.State != automation.Running {
		t.Fatalf("claim = %+v %t %v", run, claimed, err)
	}
	noErr(t, s.Close())

	s, err = Open(path)
	noErr(t, err)
	defer s.Close()
	noErr(t, s.RecoverAutomationRuns(ctx))
	if _, repeated, err := s.ClaimClockRun(ctx, d.Owner, d.ID, current.Revision, at); err != nil || repeated {
		t.Fatalf("recovery repeated the same occurrence: %t %v", repeated, err)
	}
	if finished := must(s.CompleteAutomationRun(ctx, run.ID, automation.Succeeded, d.Text)); finished {
		t.Fatal("an uncertain run was rewritten as successful")
	}
	inbox := must(s.AutomationInbox(ctx, d.Owner, d.Origin))
	if len(inbox) != 1 || inbox[0].ID != run.ID || inbox[0].State != automation.Unknown {
		t.Fatalf("origin inbox did not record the uncertain run: %+v", inbox)
	}
	if other := must(s.AutomationInbox(ctx, d.Owner, d.Origin+1)); len(other) != 0 {
		t.Fatalf("replacement conversation saw the result: %+v", other)
	}
	if other := must(s.AutomationInbox(ctx, d.Owner+1, d.Origin)); len(other) != 0 {
		t.Fatalf("another owner saw the result: %+v", other)
	}
	if v, ok, err := s.Get(ctx, "sched:123"); err != nil || !ok || v != "legacy schedule" {
		t.Fatalf("migration lost previous schedule: %q %t %v", v, ok, err)
	}
}

package store

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"rex-tg/internal/automation"
)

func TestReadyTransitionClaimsOneOccurrenceAcrossRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	s, err := Open(path)
	noErr(t, err)
	defer func() { _ = s.Close() }()
	d := automation.Definition{
		ID: "event-fixture", Owner: 1234, Thread: 1, Origin: 2, Runtime: "pi", Name: "Backup ready",
		Action: automation.Reminder, Text: "Inspect the backup",
		Trigger: automation.Trigger{Kind: automation.Event, Source: "backup"}, Expires: t0.Add(time.Hour),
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
	if !claimed || run.State != automation.Running || run.Occurrence != "event:backup:next" {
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

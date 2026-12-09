package automation

import (
	"testing"
	"time"
)

func instant(s string) time.Time {
	at, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return at
}

func TestWeekdayPreviewRespectsTimeZoneAndWeekend(t *testing.T) {
	spec := Trigger{Kind: Weekdays, Zone: "Asia/Bangkok", Hour: 9}
	if err := spec.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := spec.Next(instant("2026-12-04T03:00:00Z")); !got.Equal(instant("2026-12-07T02:00:00Z")) {
		t.Fatalf("got %s, want Monday 09:00 in Bangkok", got)
	}
}

func TestWallClockSkipsGapAndPicksFirstFold(t *testing.T) {
	zone, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	if got := firstWallTime(instant("2026-03-08T02:30:00Z"), zone); !got.IsZero() {
		t.Fatalf("spring gap produced %s", got)
	}
	if got := firstWallTime(instant("2026-11-01T01:30:00Z"), zone); !got.Equal(instant("2026-11-01T05:30:00Z")) {
		t.Fatalf("fall fold picked %s, want first before the clock moves back", got)
	}
}

func TestDowntimeDoesNotProduceCatchUpBurst(t *testing.T) {
	start := instant("2026-12-01T01:00:00Z")
	now := start.Add(95 * time.Minute)
	repeat := Trigger{Kind: Interval, At: start, Minutes: 15}
	got, ok := repeat.Advance(start, now, true)
	if !ok || got.State != Skipped || !got.Next.Equal(instant("2026-12-01T02:45:00Z")) {
		t.Fatalf("repeat recovery = %+v %v", got, ok)
	}
	once := Trigger{Kind: Once, At: start}
	got, ok = once.Advance(start, start.Add(30*time.Minute), true)
	if !ok || got.State != Running || !got.Next.IsZero() {
		t.Fatalf("one-time recovery = %+v %v", got, ok)
	}
	got, ok = once.Advance(start, start.Add(30*time.Minute), false)
	if !ok || got.State != Skipped {
		t.Fatalf("late model run = %+v %v", got, ok)
	}
}

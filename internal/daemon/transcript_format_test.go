package daemon

import (
	"testing"
	"time"

	"rex-tg/internal/config"
	"rex-tg/internal/store"
)

func TestProcessStartedDuringRunAllowsPSSecondPrecision(t *testing.T) {
	started := time.Date(2026, 12, 12, 14, 0, 0, 500_000_000, time.UTC)
	if !processStartedDuringRun(started.Add(-500*time.Millisecond), started) {
		t.Fatal("process start rounded down within the same second was rejected")
	}
	if processStartedDuringRun(started.Add(-2*time.Second), started) {
		t.Fatal("process that predates daemon startup was accepted")
	}
	if processStartedDuringRun(time.Time{}, started) {
		t.Fatal("unknown process start was accepted")
	}
}

func TestProgressEditIntervalDefaultsToOneMinute(t *testing.T) {
	if got := progressEditInterval(0); got != time.Minute {
		t.Fatalf("unset progress edit interval = %v, want %v", got, time.Minute)
	}
	if got := progressEditInterval(-time.Second); got != time.Minute {
		t.Fatalf("negative progress edit interval = %v, want %v", got, time.Minute)
	}
	if got := progressEditInterval(90 * time.Second); got != 90*time.Second {
		t.Fatalf("configured progress edit interval = %v, want 1m30s", got)
	}
}

func TestMarkdownPartsUseTheConsistentHTMLRenderer(t *testing.T) {
	cfg := config.Default(t.TempDir())
	cfg.Display.RichMessages = true // legacy config must not select a different visual format
	d := &daemon{cfg: cfg}

	parts := d.markdownParts("**Bold** and `code`", "answer")
	if len(parts) != 1 || parts[0].Format != store.FormatHTML || parts[0].Content != "<b>Bold</b> and <code>code</code>" {
		t.Fatalf("Markdown parts = %+v; want the shared HTML rendering", parts)
	}
}

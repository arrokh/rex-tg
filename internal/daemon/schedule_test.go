package daemon

import (
	"testing"
	"time"
)

func TestInText(t *testing.T) {
	for d, want := range map[time.Duration]string{
		30 * time.Second:             "30s",
		30 * time.Minute:             "30m",
		2 * time.Hour:                "2h",
		7*time.Hour + 12*time.Minute: "7h 12m",
		49*time.Hour + 5*time.Minute: "2d 1h",
	} {
		if got := inText(d); got != want {
			t.Errorf("inText(%v) = %q, want %q", d, got, want)
		}
	}
}

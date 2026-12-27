//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"rex-tg/internal/rex"
)

// The unit tests use a fake for the script that binds input to a status.
// This test runs the script on a real Rex server.
func TestInputIsBoundToTheProgramStatus(t *testing.T) {
	bin := program(t, "./dummyagent", "pi")
	sock := startRex(t, "ifstatus")
	log := filepath.Join(t.TempDir(), "agent.jsonl")
	out, err := rexCmd(sock, "new", "ifstatus", "--json", "-c", t.TempDir(), "--shell=none", "--",
		bin, "-home", t.TempDir(), "-spool", t.TempDir(), "-log", log, "-think", "10ms", "-format", "pi").Output()
	if err != nil {
		t.Fatalf("rex new: %v", err)
	}
	var made struct {
		SessionID string `json:"session_id"`
		Windows   []struct {
			BlockIDs []string `json:"block_ids"`
		} `json:"initial_windows"`
	}
	if err := json.Unmarshal(out, &made); err != nil || len(made.Windows) == 0 || len(made.Windows[0].BlockIDs) == 0 {
		t.Fatalf("rex new answered %s (%v)", out, err)
	}
	rx, ctx := rex.New(rexBin, rex.WithServer("unix://"+sock)), context.Background()
	session, block := made.SessionID, made.Windows[0].BlockIDs[0]
	state := func(want string) (seen []rex.StatusRecord) {
		eventually(t, 15*time.Second, "the status "+want, func() bool {
			seen, err = rx.ProgramStatus(ctx, session, block)
			return err == nil && len(seen) == 1 && seen[0].State == want
		})
		return seen
	}

	const text = "first \"quoted\" line\nsecond line — ünï"
	idle := state("idle")
	if err := rx.PasteIfStatus(ctx, session, block, text, idle); err != nil {
		t.Fatal(err)
	}
	if err := rx.SendKeyIfStatus(ctx, session, block, "enter", idle); err != nil {
		t.Fatal(err)
	}
	eventually(t, 15*time.Second, "the prompt", func() bool { _, ok := findEntry(log, "prompt", text); return ok })

	// The turn changed the status, so input for the old one is refused.
	done := state("done")
	if err := rx.PasteIfStatus(ctx, session, block, "stale", idle); !errors.Is(err, rex.ErrNotSent) {
		t.Fatalf("paste for an old status = %v, want ErrNotSent", err)
	}
	if err := rx.SendKeyIfStatus(ctx, session, block, "enter", idle); !errors.Is(err, rex.ErrNotSent) {
		t.Fatalf("Enter for an old status = %v, want ErrNotSent", err)
	}
	if err := rx.PasteIfStatus(ctx, session, block, "next", done); err != nil {
		t.Fatal(err)
	}
	if err := rx.SendKeyIfStatus(ctx, session, block, "enter", done); err != nil {
		t.Fatal(err)
	}
	// "stalenext" would mean that the refused text reached the pane.
	eventually(t, 15*time.Second, "the next prompt", func() bool { _, ok := findEntry(log, "prompt", "next"); return ok })
}

//go:build e2e

package e2e

import (
	"context"
	"testing"
	"time"

	"rex-tg/internal/rex"
)

// A pane that no window shows gets its own size back after rex-tg made it tall.
func TestGrownPaneGetsItsSizeBack(t *testing.T) {
	t.Parallel()
	sock := startRex(t, "tall")
	if out, err := rexCmd(sock, "new", "tall", "--json", "--shell=none", "--", "sleep", "600").CombinedOutput(); err != nil {
		t.Fatalf("new session: %v\n%s", err, out)
	}
	ctx := context.Background()
	rx := rex.New(rexBin, rex.WithServer("unix://"+sock))
	ss, err := rx.Sessions(ctx)
	if err != nil || len(ss) != 1 {
		t.Fatalf("sessions %v, err %v", ss, err)
	}
	bs, err := rx.Blocks(ctx, ss[0].ID)
	if err != nil || len(bs) != 1 {
		t.Fatalf("blocks %v, err %v", bs, err)
	}
	size := func() [2]int {
		s, err := rx.PaneSize(ctx, ss[0].ID, bs[0].ID)
		if err != nil {
			t.Fatal(err)
		}
		return [2]int{s.Cols, s.Rows}
	}
	was := size()
	back, err := rex.GrowPane(ctx, "unix://"+sock, ss[0].ID, bs[0].ID, was[0], was[1], 130)
	if err != nil {
		t.Fatal(err)
	}
	if got := size(); got != [2]int{was[0], 130} {
		t.Errorf("tall size %v, was %v", got, was)
	}
	if err := back(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond) // Rex sees the connection close
	if got := size(); got != was {
		t.Errorf("size after %v, want %v", got, was)
	}
}

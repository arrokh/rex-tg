package daemon

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"rex-tg/internal/miniapp"
	"rex-tg/internal/registry"
	"rex-tg/internal/sender"
	"rex-tg/internal/store"
	"rex-tg/internal/telegram"
)

// With Telegram out of reach nothing is made, and attach says so.
func TestAttachWithoutANetworkSaysThatNothingWasMade(t *testing.T) {
	f := newRenameFixture(t, false, false)
	d := f.d
	d.reg = registry.New(d.st, nil, registry.Options{})
	d.opening = map[int64]bool{}
	d.ownerChat = f.th.ChatID
	if err := d.st.SetThreadStatus(d.ctx, f.th.ID, store.ThreadClosed); err != nil {
		t.Fatal(err)
	}
	var slept atomic.Int64 // the sender's clock moves only when it sleeps
	clock := func() time.Time { return time.Unix(500, slept.Load()) }
	tg := telegram.New("1:"+"T", telegram.WithBaseURL("http://127.0.0.1:1")) // nothing listens there
	d.snd = sender.New(d.st, tg, sender.Options{Now: clock,
		Sleep: func(ctx context.Context, delay time.Duration) error { slept.Add(int64(delay)); return ctx.Err() }})
	ctx, cancel := context.WithCancel(d.ctx)
	sending, looping := make(chan struct{}), make(chan struct{})
	go func() { defer close(sending); _ = d.snd.Run(ctx) }()
	go func() {
		defer close(looping)
		for {
			select {
			case ev := <-d.events:
				d.handle(ev)
			case <-ctx.Done():
				return
			}
		}
	}()
	_, err := d.attachBlock(d.ctx, f.pane.Block)
	waited := time.Duration(slept.Load())
	bar := make(chan struct{})
	d.wg.Wait()
	d.emit(evLater{f: func() { close(bar) }}) // the pane is free again
	<-bar
	panel := <-(&controlPanel{d: d}).open(miniapp.ControlAction{Pane: f.pane.ID})
	cancel()
	<-sending
	<-looping
	if err == nil || !strings.Contains(err.Error(), "No topic was made") {
		t.Fatalf("attach = %v, want that nothing was made", err)
	}
	// The daemon stops waiting only after the last try.
	if panel.OK || !strings.Contains(panel.Message, "No topic was made") {
		t.Errorf("panel open = %+v, want that nothing was made", panel)
	}
	if waited >= d.timing.ControlOpenWait {
		t.Errorf("the tries take %v, longer than attach waits (%v)", waited, d.timing.ControlOpenWait)
	}
}

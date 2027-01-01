package daemon

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"rex-tg/internal/rex"
)

// sizeRex is a Rex whose pane keeps the size that it was given last.
type sizeRex struct {
	*renameRex
	size    rex.PaneSize
	stale   int // for so many reads, the owner is a connection that closed already
	err     error
	session string // the session that was asked last
}

func (r *sizeRex) PaneSize(_ context.Context, session, _ string) (rex.PaneSize, error) {
	r.session = session
	size := r.size
	if r.stale > 0 {
		r.stale--
		size.Owned = true
	}
	return size, r.err
}

// The size that a pane had before the Terminal survives a restart, a pane that a
// window shows keeps the window's size, and an open page keeps the pane.
func TestPaneSizeAfterTheTerminal(t *testing.T) {
	f := newRenameFixture(t, false, false)
	d, pane := f.d, f.pane
	rx := &sizeRex{renameRex: f.rx, size: rex.PaneSize{Cols: 111, Rows: 72}}
	d.timing.SizeSettle = time.Millisecond
	d.rx = rx
	var set []string
	var fail error
	d.setPaneSize = func(_ context.Context, _, _ string, cols, rows int) error {
		if fail != nil {
			return fail
		}
		set = append(set, fmt.Sprintf("%dx%d", cols, rows))
		rx.size.Cols, rx.size.Rows = cols, rows
		return nil
	}
	saved := func() bool { _, ok := d.paneOwnSize(pane.Block); return ok }
	check := func(what string, sizes string, kept bool) {
		t.Helper()
		if got := fmt.Sprint(set); got != sizes || saved() != kept {
			t.Fatalf("%s: set %s, saved %v; want %s, %v", what, got, saved(), sizes, kept)
		}
		set = nil
	}

	d.keepPaneSize(d.ctx, pane, nil)
	rx.size = rex.PaneSize{Cols: 47, Rows: 31, Owned: true} // the page has it
	term := newPaneTerminal(d, f.th, pane, &memoryPane{})
	term.shown.Store(true)
	d.terminals.Store(term, true)
	d.keepPaneSize(d.ctx, pane, nil) // a second page
	d.terminals.Delete(term)
	d.paneLeft.Store(pane.Block, d.now())
	d.keepPaneSize(d.ctx, pane, nil) // the page connects again; Rex still knows its old connection
	d.terminals.Store(term, true)
	d.giveSizeBack(pane)
	check("an open page", "[]", true)

	term.shown.Store(false)
	rx.size.Owned = false
	d.giveSizeBack(pane)
	check("a hidden page", "[111x72]", false)

	// While the page is hidden, a window on the Mac changes the size and closes.
	rx.size = rex.PaneSize{Cols: 100, Rows: 50}
	if err := term.Resize(47, 31); err != nil {
		t.Fatal(err)
	}
	if own, _ := d.paneOwnSize(pane.Block); own.Cols != 100 || !term.shown.Load() {
		t.Fatalf("a page that comes back: own size %+v", own)
	}
	if _, err := d.makeTall(d.ctx, pane, 130); !errors.Is(err, errPaneInUse) {
		t.Fatalf("a pane that a page shows was made tall: %v", err)
	}
	d.paneLeft.Store(pane.Block, d.now().Add(-time.Minute))
	rx.size = rex.PaneSize{Cols: 111, Rows: 72, Owned: true}
	term.shown.Store(false)
	d.keepPaneSize(d.ctx, pane, nil)

	d.terminals.Delete(term) // the daemon stopped with the page open
	rx.size, rx.stale = rex.PaneSize{Cols: 47, Rows: 31}, 3
	d.restorePaneSizes()
	d.wg.Wait()
	check("a restart", "[111x72]", false)

	d.keepPaneSize(d.ctx, pane, nil)
	d.paneLeft.Store(pane.Block, d.now().Add(-time.Minute))
	rx.size = rex.PaneSize{Cols: 90, Rows: 40, Owned: true} // a window on the Mac
	d.giveSizeBack(pane)
	check("a window shows the pane", "[]", false)

	// A size that could not be given back stays. A window on the Mac replaces it.
	rx.size = rex.PaneSize{Cols: 111, Rows: 72}
	d.keepPaneSize(d.ctx, pane, nil)
	rx.size = rex.PaneSize{Cols: 47, Rows: 31}
	fail = errors.New("no connection")
	d.giveSizeBack(pane)
	check("Rex does not answer", "[]", true)
	fail = nil
	d.keepPaneSize(d.ctx, pane, nil)
	if own, _ := d.paneOwnSize(pane.Block); own.Cols != 111 {
		t.Fatalf("the phone's size replaced the pane's own: %+v", own)
	}
	d.paneLeft.Store(pane.Block, d.now().Add(-time.Minute))
	rx.size = rex.PaneSize{Cols: 90, Rows: 40, Owned: true}
	d.keepPaneSize(d.ctx, pane, nil)
	if own, _ := d.paneOwnSize(pane.Block); own.Cols != 90 {
		t.Fatalf("the size of the window was not taken: %+v", own)
	}

	// The tab moved to another session, and then the pane closed.
	if _, err := d.st.UpsertPane(d.ctx, pane.Host, pane.Block, "S2", "", time.Now()); err != nil {
		t.Fatal(err)
	}
	rx.err = &rex.Error{Command: "block call size", Stderr: "target block not found", Err: errors.New("exit status 1")}
	if !rex.IsGone(rx.err) {
		t.Fatal("the error does not say that the pane is gone")
	}
	d.giveSizeBack(pane)
	check("a closed pane", "[]", false)
	if rx.session != "S2" {
		t.Errorf("asked session %q, want the one that the pane is in", rx.session)
	}
}

// A pane that is tall for a note has its own size in the store meanwhile, and a
// failed restore is tried again.
func TestTallPaneGetsItsSizeBack(t *testing.T) {
	f := newRenameFixture(t, false, false)
	d, pane := f.d, f.pane
	d.timing.SizeSettle = time.Millisecond
	rx := &sizeRex{renameRex: f.rx, size: rex.PaneSize{Cols: 111, Rows: 40}}
	d.rx = rx
	d.tallPane = func(_ context.Context, _, _ string, rows int) (func(), error) {
		rx.size.Rows = rows
		return func() {}, nil // the restore fails
	}
	set := make(chan int, 1)
	d.setPaneSize = func(_ context.Context, _, _ string, _, rows int) error { set <- rows; return nil }
	back, err := d.makeTall(d.ctx, pane, 130)
	if err != nil {
		t.Fatal(err)
	}
	if own, ok := d.paneOwnSize(pane.Block); !ok || own.Rows != 40 {
		t.Fatalf("saved size %+v, %v", own, ok)
	}
	back()
	select {
	case rows := <-set:
		if rows != 40 {
			t.Errorf("rows = %d, want 40", rows)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the size was not given back")
	}
}

// When the last messages of a stopped topic had no turn to send, the marker
// stays for the next start.
func TestUnsettledCloseKeepsItsMarker(t *testing.T) {
	f := newRenameFixture(t, false, false)
	for _, settled := range []bool{false, true} {
		f.d.markTopicClosePending(f.th.ID)
		f.d.finishStoppedTopic(f.th.ID, settled)
		_, pending, err := f.d.st.Get(f.d.ctx, topicClosePendingKey(f.th.ID))
		if err != nil || pending == settled {
			t.Errorf("settled %v: pending %v, err %v", settled, pending, err)
		}
	}
}

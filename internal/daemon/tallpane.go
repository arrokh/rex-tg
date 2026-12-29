package daemon

import (
	"context"
	"errors"
	"sync"
	"time"

	"rex-tg/internal/rex"
	"rex-tg/internal/store"
)

// A program can hide lines that do not fit in its pane. The user on the phone
// cannot make the pane taller, so rex-tg does it for a moment.

var errPaneInUse = errors.New("the Terminal page shows this pane. Close it and tap again")

// makeTall makes the pane rows high, with the same width. back gives it its
// size back and must be called. A pane that the user looks at in the Mini App's
// Terminal is left alone.
func (d *daemon) makeTall(ctx context.Context, pane store.Pane, rows int) (back func(), err error) {
	unlock := d.lockPaneSize(pane.Block)
	inUse := false
	d.terminals.Range(func(t, _ any) bool {
		inUse = t.(*paneTerminal).pane.Block == pane.Block
		return !inUse
	})
	if inUse {
		unlock()
		return nil, errPaneInUse
	}
	restore, err := d.tallPane(ctx, pane.Session, pane.Block, rows)
	if err != nil {
		unlock()
		return nil, err
	}
	return func() { restore(); unlock() }, nil
}

// lockPaneSize keeps apart what changes the size of a pane: a Terminal page that
// opens, and makeTall until the pane has its size back.
func (d *daemon) lockPaneSize(block string) (unlock func()) {
	v, _ := d.paneSizes.LoadOrStore(block, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// tallPaneInRex is Options.TallPane for a real pane.
func (d *daemon) tallPaneInRex(ctx context.Context, session, block string, rows int) (func(), error) {
	w, err := d.rx.Whoami(ctx)
	if err != nil {
		return nil, err
	}
	was, err := d.rx.PaneSize(ctx, session, block)
	if err != nil {
		return nil, err
	}
	back, err := rex.GrowPane(ctx, w.Endpoint, session, block, was.Cols, was.Rows, rows)
	if err != nil {
		return nil, err
	}
	return func() {
		if err := back(); err != nil {
			d.log.Warn("give the pane its size back", "err", err)
		}
	}, nil
}

// sizeSettle is how long Rex gets to give a pane back to a window on the Mac.
const sizeSettle = 300 * time.Millisecond

// giveSizeBack restores the size that a pane had before the Terminal page took
// it (a worker). A window on the Mac that shows the pane sets its own size. When
// none does, Rex would leave the pane as small as the phone.
func (d *daemon) giveSizeBack(pane store.Pane) {
	if !sleepCtx(d.ctx, sizeSettle) {
		return
	}
	defer d.lockPaneSize(pane.Block)()
	open, shown := false, false
	d.terminals.Range(func(k, _ any) bool {
		if t := k.(*paneTerminal); t.pane.Block == pane.Block {
			open, shown = true, shown || t.shown.Load()
		}
		return true
	})
	v, ok := d.paneOwn.Load(pane.Block)
	if !ok || shown {
		return // the page is back, or another page shows the pane
	}
	if !open {
		d.paneOwn.Delete(pane.Block)
	}
	own := v.(rex.PaneSize)
	ctx, cancel := context.WithTimeout(d.ctx, 3*terminalCall)
	defer cancel()
	now, err := d.rx.PaneSize(ctx, pane.Session, pane.Block)
	if err != nil || now.Owned || now.Cols == own.Cols && now.Rows == own.Rows {
		return // the pane is gone, a window has it, or nothing is to do
	}
	w, err := d.rx.Whoami(ctx)
	if err == nil {
		err = rex.SetPaneSize(ctx, w.Endpoint, pane.Session, pane.Block, own.Cols, own.Rows)
	}
	if err != nil {
		d.log.Warn("terminal: give the pane its size back", "err", err)
	}
}

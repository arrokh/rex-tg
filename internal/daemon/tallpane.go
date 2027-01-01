package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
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
	if inUse, _ := d.paneOnPage(pane.Block); inUse {
		unlock()
		return nil, errPaneInUse
	}
	// giveSizeBack checks the size afterwards. The saved size also repairs the
	// pane when the daemon dies before that.
	d.keepPaneSize(ctx, pane, nil)
	end := func() {
		d.paneLeft.Store(pane.Block, d.now())
		unlock()
		go d.giveSizeBack(pane)
	}
	restore, err := d.tallPane(ctx, pane.Session, pane.Block, rows)
	if err != nil {
		end()
		return nil, err
	}
	return func() { restore(); end() }, nil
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
	// Nothing is typed into the pane meanwhile, so do not wait long.
	ctx, cancel := context.WithTimeout(ctx, terminalCall)
	defer cancel()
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

// setPaneSizeInRex is daemon.setPaneSize for a real pane.
func (d *daemon) setPaneSizeInRex(ctx context.Context, session, block string, cols, rows int) error {
	w, err := d.rx.Whoami(ctx)
	if err != nil {
		return err
	}
	return rex.SetPaneSize(ctx, w.Endpoint, session, block, cols, rows)
}

// paneOwnPrefix is for the size that a pane had before a Terminal page took it.
// It is in the store, so a restart with an open page does not lose it.
const paneOwnPrefix = "pane_own:" // and the block

type paneOwn struct {
	Host    string `json:"host"`
	Session string `json:"session"`
	Cols    int    `json:"cols"`
	Rows    int    `json:"rows"`
}

func (d *daemon) paneOwnSize(block string) (own paneOwn, ok bool) {
	v, ok, err := d.st.Get(d.ctx, paneOwnPrefix+block)
	if err != nil || !ok || json.Unmarshal([]byte(v), &own) != nil {
		return paneOwn{}, false
	}
	return own, true
}

// paneOnPage tells whether a Terminal page has the pane open, and whether the
// page shows it now.
func (d *daemon) paneOnPage(block string) (open, shown bool) {
	d.terminals.Range(func(k, _ any) bool {
		if t := k.(*paneTerminal); t.pane.Block == block {
			open, shown = true, shown || t.shown.Load()
		}
		return true
	})
	return open, shown
}

// pageGone is how long the connection of a closed page can still own the pane.
const pageGone = 5 * time.Second

// justLeft tells whether the owner of a pane can still be rex-tg's own closed
// connection, and not a window on the Mac.
func (d *daemon) justLeft(block string) bool {
	left, ok := d.paneLeft.Load(block)
	return ok && d.now().Sub(left.(time.Time)) < pageGone
}

// keepPaneSize saves the size of a pane before a page takes it. A size that is
// there already stays while a page shows the pane, or when it was never given
// back; but a window on the Mac that shows the pane knows better. Right
// after a page let go, the owner can still be that page's old connection. The
// caller holds lockPaneSize. size reads the size; nil asks the rex command.
func (d *daemon) keepPaneSize(ctx context.Context, pane store.Pane, size func(context.Context) (rex.PaneSize, error)) {
	if _, shown := d.paneOnPage(pane.Block); shown {
		return
	}
	if size == nil {
		size = func(ctx context.Context) (rex.PaneSize, error) { return d.rx.PaneSize(ctx, pane.Session, pane.Block) }
	}
	now, err := size(ctx)
	if err != nil {
		return
	}
	if _, known := d.paneOwnSize(pane.Block); known && (!now.Owned || d.justLeft(pane.Block)) {
		return
	}
	b, err := json.Marshal(paneOwn{Host: pane.Host, Session: pane.Session, Cols: now.Cols, Rows: now.Rows})
	if err == nil {
		err = d.st.Set(ctx, paneOwnPrefix+pane.Block, string(b))
	}
	if err != nil {
		d.log.Warn("terminal: keep the pane's size", "err", err)
	}
}

// restorePaneSizes gives the panes their size back that had an open page when
// the daemon stopped.
func (d *daemon) restorePaneSizes() {
	keys, err := d.st.KeysWithPrefix(d.ctx, paneOwnPrefix)
	if err != nil {
		d.log.Warn("list pane sizes", "err", err)
		return
	}
	for _, key := range keys {
		block := strings.TrimPrefix(key, paneOwnPrefix)
		if own, ok := d.paneOwnSize(block); ok {
			d.paneLeft.Store(block, d.now())
			d.spawn(func() { d.giveSizeBack(store.Pane{Host: own.Host, Session: own.Session, Block: block}) })
		}
	}
}

// giveSizeBack restores the size that a pane had before the Terminal page took
// it (a worker). A window on the Mac that shows the pane sets its own size. When
// none does, Rex would leave the pane as small as the phone.
func (d *daemon) giveSizeBack(pane store.Pane) {
	for wait := d.timing.SizeSettle; sleepCtx(d.ctx, wait); wait *= 2 { // else the next start does it
		if d.tryGiveSizeBack(pane) {
			return
		}
	}
}

// tryGiveSizeBack returns false when it cannot tell yet who owns the pane.
func (d *daemon) tryGiveSizeBack(pane store.Pane) (done bool) {
	block, session := pane.Block, pane.Session
	defer d.lockPaneSize(block)()
	_, shown := d.paneOnPage(block)
	own, ok := d.paneOwnSize(block)
	if !ok || shown {
		return true // nothing to give back, or a page shows the pane
	}
	ctx, cancel := context.WithTimeout(d.ctx, 3*terminalCall)
	defer cancel()
	if p, found, err := d.st.PaneByBlock(ctx, pane.Host, block); err == nil && found {
		session = p.Session // its tab can have moved to another session
	}
	now, err := d.rx.PaneSize(ctx, session, block)
	if err == nil && now.Owned && d.justLeft(block) {
		return false
	}
	if err == nil && !now.Owned && (now.Cols != own.Cols || now.Rows != own.Rows) {
		err = d.setPaneSize(ctx, session, block, own.Cols, own.Rows)
	}
	if err != nil && !rex.IsGone(err) {
		d.log.Warn("terminal: give the pane its size back", "err", err)
		return true // the size is kept for the next page or the next start
	}
	// A hidden page that comes back saves the size again.
	if err := d.st.Delete(d.ctx, paneOwnPrefix+block); err != nil && d.ctx.Err() == nil {
		d.log.Warn("terminal: forget the pane's size", "err", err)
	}
	return true
}

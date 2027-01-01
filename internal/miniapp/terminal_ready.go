package miniapp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"
)

// A Terminal page asks for everything at once: the answer of /api/open has the
// ticket and the first screen. For that, the pane is opened before the page's
// WebSocket is there, at the size that the page had last time (cols and rows).
// The WebSocket then takes over this very terminal.

const (
	// readyTerminalTime is how long an opened terminal waits for its page.
	readyTerminalTime = 10 * time.Second
	// readyTerminalWait is how long the answer waits for the first screen.
	readyTerminalWait = 300 * time.Millisecond
	// readyTerminalOpen is how long Rex gets to open the pane for it.
	readyTerminalOpen = time.Second
	// maxReadyBytes of output are kept for the page. A page that needs more is
	// late: it opens the pane again.
	maxReadyBytes = 1 << 20
)

// readyTerminal is an open terminal whose page is not connected yet. A nil one
// is none.
type readyTerminal struct {
	t     Terminal
	cols  int
	rows  int
	first chan struct{} // closed when there is a screen, or never will be
	end   *time.Timer
	freed func()

	mu     sync.Mutex
	seed   []byte
	events []TerminalEvent
	bytes  int
	wake   chan struct{} // closed when the page took it
	done   chan struct{} // closed when watch keeps nothing more
	taken  bool
	gone   bool
}

func newReadyTerminal(t Terminal, cols, rows int, freed func()) *readyTerminal {
	r := &readyTerminal{t: t, cols: cols, rows: rows, first: make(chan struct{}), wake: make(chan struct{}), done: make(chan struct{}), freed: freed}
	r.end = time.AfterFunc(readyTerminalTime, r.drop)
	return r
}

// watch keeps the output until the page takes it, or until the end.
func (r *readyTerminal) watch() {
	var once sync.Once
	seen := func() { once.Do(func() { close(r.first) }) }
	defer close(r.done)
	defer seen()
	for {
		select {
		case e, ok := <-r.t.Events():
			if !ok {
				r.drop()
				return
			}
			r.mu.Lock()
			if e.Seed != nil && r.seed == nil {
				r.seed = e.Seed
			}
			r.events = append(r.events, e)
			r.bytes += len(e.Data) + len(e.Seed)
			full := r.bytes > maxReadyBytes
			r.mu.Unlock()
			if e.Seed != nil {
				seen()
			}
			if full {
				r.drop()
				return
			}
		case <-r.wake:
			return
		}
	}
}

// drop closes a terminal that no page took.
func (r *readyTerminal) drop() {
	if r == nil {
		return
	}
	r.mu.Lock()
	if r.taken || r.gone {
		r.mu.Unlock()
		return
	}
	r.gone = true
	r.mu.Unlock()
	r.end.Stop()
	r.t.Close()
	r.freed()
}

// take gives the terminal to its page, at the page's size. shown means that the
// page has the first screen already. It returns nil when there is none.
func (r *readyTerminal) take(cols, rows int, shown bool) (Terminal, error) {
	if r == nil {
		return nil, nil
	}
	r.mu.Lock()
	if r.taken || r.gone {
		r.mu.Unlock()
		return nil, nil
	}
	r.taken = true
	r.mu.Unlock()
	r.end.Stop()
	close(r.wake)
	r.freed()
	if cols != r.cols || rows != r.rows {
		if err := r.t.Resize(cols, rows); err != nil {
			r.t.Close()
			return nil, nil // opened again by the caller
		}
	}
	return &takenTerminal{Terminal: r.t, out: r.rest(shown)}, nil
}

// rest is the output from the start on, without the screen that the page has.
func (r *readyTerminal) rest(shown bool) <-chan TerminalEvent {
	out := make(chan TerminalEvent)
	go func() {
		defer close(out)
		<-r.done // it may still add one
		r.mu.Lock()
		kept := r.events
		r.events = nil
		r.mu.Unlock()
		skipped := !shown
		for _, e := range kept {
			if e.Seed != nil && !skipped {
				skipped = true
				continue
			}
			out <- e
		}
		for e := range r.t.Events() {
			out <- e
		}
	}()
	return out
}

type takenTerminal struct {
	Terminal
	out <-chan TerminalEvent
}

func (t *takenTerminal) Events() <-chan TerminalEvent { return t.out }

// openedTerminal is what /api/open says about a Terminal page. The screen is
// not redacted, so it needs the same login as the Terminal.
type openedTerminal struct {
	Ticket string `json:"ticket"`
	Cols   int    `json:"cols,omitempty"`
	Rows   int    `json:"rows,omitempty"`
	Screen string `json:"screen,omitempty"`
}

// openTerminalWith answers a Terminal page's /api/open. It returns nil when the
// Terminal is not allowed here; the page then asks by itself and shows why.
func (s *Server) openTerminalWith(r *http.Request, id string, q url.Values) json.RawMessage {
	if s.terminals == nil || !s.terminalOK(r) {
		return nil
	}
	p, ok := s.load(id)
	if !ok || p.Kind != KindScreen {
		return nil
	}
	var out openedTerminal
	var ready *readyTerminal
	cols, _ := strconv.Atoi(q.Get("cols"))
	rows, _ := strconv.Atoi(q.Get("rows"))
	if cols > 0 && rows > 0 {
		ready = s.readyTerminalFor(r.Context(), p, cols, rows)
	}
	if ready != nil {
		select {
		case <-ready.first:
		case <-time.After(readyTerminalWait):
		case <-r.Context().Done(): // the page is closed already
			ready.drop()
			return nil
		}
		ready.mu.Lock()
		out.Cols, out.Rows, out.Screen = cols, rows, string(ready.seed)
		ready.mu.Unlock()
	}
	if out.Ticket, ok = s.newTerminalTicket(r, p, ready); !ok {
		ready.drop()
		return nil
	}
	b, _ := json.Marshal(out)
	return b
}

func (s *Server) readyTerminalFor(ctx context.Context, p Page, cols, rows int) *readyTerminal {
	if s.openTerminals.Add(1) > maxTerminals {
		s.openTerminals.Add(-1)
		return nil
	}
	freed := func() { s.openTerminals.Add(-1) }
	ctx, cancel := context.WithTimeout(ctx, readyTerminalOpen)
	defer cancel()
	t, err := s.terminals.OpenTerminal(ctx, p, cols, rows)
	if err != nil {
		freed()
		return nil // the WebSocket tries again, and tells the reason
	}
	ready := newReadyTerminal(t, cols, rows, freed)
	go ready.watch()
	return ready
}

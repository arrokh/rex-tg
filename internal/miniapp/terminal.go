package miniapp

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"time"

	"github.com/coder/websocket"
)

// The Terminal is the live pane of a topic's agent: its real output, at the
// size of the page, with input. The output is not redacted, so it opens only
// for the owner's own Tailscale login (terminalOK). Every other reader gets
// the redacted preview (liveScreen).
//
// The page asks POST /api/terminal?id=… for a ticket, with its usual headers,
// because a browser's WebSocket cannot send them. The ticket is the first
// message on GET /api/terminal/ws; it works once and for a short time, and is
// never in an address.

// Terminals opens terminals (the daemon).
type Terminals interface {
	OpenTerminal(ctx context.Context, p Page, cols, rows int) (Terminal, error)
}

// Terminal is one open pane. Input and Lock run one at a time.
type Terminal interface {
	Events() <-chan TerminalEvent // closed at the end
	Resize(cols, rows int) error  // takes the pane at this size
	Release()                     // gives the pane back to the Mac
	Lock() string                 // why typing is off now; "" when it is on
	Input(data string) InputResult
	// AnswerNote answers Claude Code's note on the screen with the choice of
	// this key and label. It returns why it did not, or "".
	AnswerNote(key, label string) string
	Close()
}

// TerminalEvent is one step of the output; see rex.LiveEvent.
type TerminalEvent struct {
	Data, Seed []byte
	Cols, Rows int
	Exit       bool
}

// InputResult says what happened to typed data.
type InputResult int

// Results of Terminal.Input.
const (
	InputTyped   InputResult = iota
	InputRefused             // not typed
	InputUnknown             // it may have been typed: never sent again
)

const (
	terminalTicketTime = 30 * time.Second
	terminalTick       = time.Second
	terminalWrite      = 10 * time.Second
	terminalPing       = 5 * time.Second
	maxTerminals       = 6
	maxTerminalInput   = 64 << 10
)

type terminalTicket struct {
	page    Page
	expires time.Time
	ok      func() bool    // whether the one who asked may still use it
	ready   *readyTerminal // opened already, for the page that asked with its size
}

// WithTerminal turns on the Terminal. host is the Mini App's public host.
func (s *Server) WithTerminal(t Terminals, host string) *Server {
	s.terminals, s.publicHost = t, host
	return s
}

// terminalOK tells whether r may open the unredacted Terminal: a local browser
// session of rex-tg open, or the owner through a Tailscale login that is known
// to be the owner's.
func (s *Server) terminalOK(r *http.Request) bool {
	if hasExternalMode(r) {
		return false
	}
	if s.localSessionOK(r) {
		return true
	}
	login := tailnetLogin(r)
	if !s.tailnet || s.logins == nil || !fromTailnet(r) || !s.logins.OwnerLoginOK(login) {
		return false
	}
	if s.keyed(r) {
		return s.logins.KeyLoginOK(r.Header.Get("X-Rex-Key"), login)
	}
	user, err := CheckInitData(r.Header.Get("X-Telegram-Init-Data"), s.secret, s.now(), MaxAge)
	return err == nil && s.owner() != 0 && user == s.owner()
}

// terminalTicketFor answers POST /api/terminal?id=….
func (s *Server) terminalTicketFor(w http.ResponseWriter, r *http.Request) {
	if !s.allowed(w, r) {
		return
	}
	p, ok := s.loadKind(w, r, KindScreen)
	if !ok {
		return
	}
	if s.terminals == nil || !s.terminalOK(r) {
		http.Error(w, `{"error":"The Terminal opens only on your own Tailscale account."}`, http.StatusForbidden)
		return
	}
	ticket, ok := s.newTerminalTicket(r, p, nil)
	if !ok {
		http.Error(w, `{"error":"Try again."}`, http.StatusInternalServerError)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]string{"ticket": ticket})
}

// newTerminalTicket makes a ticket for the one who sent r. The caller has
// checked terminalOK.
func (s *Server) newTerminalTicket(r *http.Request, p Page, ready *readyTerminal) (string, bool) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", false
	}
	asked := r.Clone(context.Background())
	ticket := hex.EncodeToString(b)
	s.terminalMu.Lock()
	if s.terminalTickets == nil {
		s.terminalTickets = map[string]terminalTicket{}
	}
	for k, t := range s.terminalTickets {
		if s.now().After(t.expires) {
			delete(s.terminalTickets, k)
		}
	}
	s.terminalTickets[ticket] = terminalTicket{page: p, expires: s.now().Add(terminalTicketTime), ready: ready, ok: func() bool { return s.terminalOK(asked) }}
	s.terminalMu.Unlock()
	return ticket, true
}

func (s *Server) redeemTerminal(ticket string) (terminalTicket, bool) {
	s.terminalMu.Lock()
	defer s.terminalMu.Unlock()
	t, ok := s.terminalTickets[ticket]
	delete(s.terminalTickets, ticket)
	return t, ok && !s.now().After(t.expires) && t.ok()
}

// terminalIn is a text message from the page. Typed data comes as binary
// messages, one answer each.
type terminalIn struct {
	Type   string `json:"type"` // "", size, release, or note
	Ticket string `json:"ticket"`
	Cols   int    `json:"cols"`
	Rows   int    `json:"rows"`
	Key    string `json:"key"`   // note: the digit
	Label  string `json:"label"` // note: the words of the choice
	Shown  bool   `json:"shown"` // with the ticket: the page shows the screen that came with it
}

// terminalOut is a text message to the page. The seed and the output are
// binary messages; a seed message comes before the seed.
type terminalOut struct {
	Type   string `json:"type"` // size, seed, exit, lock, input, note, or error
	Cols   int    `json:"cols,omitempty"`
	Rows   int    `json:"rows,omitempty"`
	Reason string `json:"reason,omitempty"` // lock: "" when typing is on; note: "" when it was answered
	Result string `json:"result,omitempty"` // input: typed, refused, or unknown
}

func (s *Server) terminalSocket(w http.ResponseWriter, r *http.Request) {
	opt := &websocket.AcceptOptions{}
	if s.publicHost != "" {
		opt.OriginPatterns = []string{s.publicHost}
	}
	if s.terminals == nil || r.Header.Get("Origin") == "" {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	web, err := websocket.Accept(w, r, opt) // refuses another origin
	if err != nil {
		return
	}
	defer func() { _ = web.CloseNow() }()
	web.SetReadLimit(maxTerminalInput)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	hctx, stop := context.WithTimeout(ctx, 5*time.Second)
	kind, b, err := web.Read(hctx)
	stop()
	var hello terminalIn
	if err != nil || kind != websocket.MessageText || json.Unmarshal(b, &hello) != nil {
		return
	}
	ticket, ok := s.redeemTerminal(hello.Ticket)
	if !ok {
		ticket.ready.drop()
		_ = web.Close(websocket.StatusPolicyViolation, "ticket")
		return
	}
	defer ticket.ready.drop() // nothing, once it is taken
	limit := int32(maxTerminals)
	if ticket.ready != nil {
		limit++ // it counts already
	}
	if s.openTerminals.Add(1) > limit {
		s.openTerminals.Add(-1)
		_ = web.Close(websocket.StatusTryAgainLater, "too many terminals")
		return
	}
	defer s.openTerminals.Add(-1)

	send := func(kind websocket.MessageType, b []byte) {
		c, stop := context.WithTimeout(ctx, terminalWrite)
		defer stop()
		if web.Write(c, kind, b) != nil { // safe for concurrent use
			cancel()
		}
	}
	say := func(m terminalOut) {
		b, _ := json.Marshal(m)
		send(websocket.MessageText, b)
	}
	t, err := ticket.ready.take(hello.Cols, hello.Rows, hello.Shown)
	if t == nil && err == nil {
		t, err = s.terminals.OpenTerminal(ctx, ticket.page, hello.Cols, hello.Rows)
	}
	if err != nil {
		say(terminalOut{Type: "error", Reason: err.Error()})
		_ = web.Close(websocket.StatusNormalClosure, "")
		return
	}
	defer t.Close()

	// The page's messages, in their order.
	type message struct {
		typed bool
		data  []byte
	}
	in := make(chan message, 64)
	go func() {
		defer cancel()
		for {
			kind, b, err := web.Read(ctx)
			if err != nil {
				return
			}
			select {
			case in <- message{kind == websocket.MessageBinary, b}:
			case <-ctx.Done():
				return
			}
		}
	}()
	go func() {
		defer cancel()
		joinOutput(t.Events(), func(e TerminalEvent) {
			switch {
			case e.Seed != nil:
				say(terminalOut{Type: "seed"})
				send(websocket.MessageBinary, e.Seed)
			case e.Data != nil:
				send(websocket.MessageBinary, e.Data)
			case e.Exit:
				say(terminalOut{Type: "exit"})
			case e.Cols > 0:
				say(terminalOut{Type: "size", Cols: e.Cols, Rows: e.Rows})
			}
		})
	}()
	// A phone that loses its network does not say goodbye. Without this the pane
	// would keep the phone's size.
	go func() {
		defer cancel()
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(s.pingEvery()):
			}
			c, stop := context.WithTimeout(ctx, 2*s.pingEvery())
			err := web.Ping(c)
			stop()
			if err != nil {
				return
			}
		}
	}()
	lock := "unknown"
	checkLock := func() {
		if l := t.Lock(); l != lock {
			lock = l
			say(terminalOut{Type: "lock", Reason: l})
		}
	}
	checkLock()
	tick := time.NewTicker(terminalTick)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if !ticket.ok() { // /rekey, unpair, or an old signature
				_ = web.Close(websocket.StatusPolicyViolation, "access ended")
				return
			}
			checkLock()
		case m := <-in:
			if ctx.Err() != nil {
				return // the page is gone: what it typed last is not typed later
			}
			if m.typed {
				res := InputRefused
				if ticket.ok() {
					res = t.Input(string(m.data))
				}
				say(terminalOut{Type: "input", Result: [...]string{"typed", "refused", "unknown"}[res]})
				if res != InputTyped {
					checkLock()
				}
				continue
			}
			var c terminalIn
			if json.Unmarshal(m.data, &c) != nil {
				continue
			}
			switch c.Type {
			case "size":
				_ = t.Resize(c.Cols, c.Rows)
			case "release":
				t.Release()
			case "note":
				reason := "This page may not type any more."
				if ticket.ok() {
					reason = t.AnswerNote(c.Key, c.Label)
				}
				say(terminalOut{Type: "note", Reason: reason})
			}
		}
	}
}

const (
	outputGap = 16 * time.Millisecond // a phone draws 60 times in a second
	maxJoined = 64 << 10
)

// joinOutput passes the events on, in their order. Output after a pause goes out
// at once, so a typed key shows without a delay. An agent that draws all the time
// gives one message for each picture of the phone, and not one for each write.
func joinOutput(events <-chan TerminalEvent, send func(TerminalEvent)) {
	var held []byte
	var last time.Time
	var due <-chan time.Time
	flush := func() {
		if len(held) > 0 {
			send(TerminalEvent{Data: held})
			held, last = nil, time.Now()
		}
		due = nil
	}
	for {
		select {
		case e, ok := <-events:
			if !ok {
				flush()
				return
			}
			if e.Data == nil {
				flush()
				send(e)
				continue
			}
			held = append(held, e.Data...)
			if wait := outputGap - time.Since(last); wait <= 0 || len(held) >= maxJoined {
				flush()
			} else if due == nil {
				due = time.After(wait)
			}
		case <-due:
			flush()
		}
	}
}

func (s *Server) pingEvery() time.Duration {
	if s.terminalPing > 0 {
		return s.terminalPing // tests
	}
	return terminalPing
}

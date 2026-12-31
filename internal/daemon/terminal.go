package daemon

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"rex-tg/internal/agents"
	"rex-tg/internal/miniapp"
	"rex-tg/internal/registry"
	"rex-tg/internal/rex"
	"rex-tg/internal/store"
)

// The Mini App's Terminal: the live pane of a topic's agent. The user types to
// the agent only. Before each input rex-tg checks that the topic's own agent
// is in front of the pane; a shell never gets a key.

const (
	terminalCall = 8 * time.Second
	// terminalPromptTime is how long after an Enter in the Terminal a new
	// prompt in the transcript counts as typed there.
	terminalPromptTime = 2 * time.Minute

	lockStopped = "The agent stopped. You can read the screen, but you cannot type."
	lockSession = "The agent has a new session. Connecting to it…"
	lockPaused  = "Typing is paused. Send /unpause in the chat."
	lockUnknown = "Rex does not answer, so typing is off."
)

// shownError is an error that the page shows as it is.
type shownError string

func (e shownError) Error() string { return string(e) }

func miniAppHost(address string) string {
	u, err := url.Parse(address)
	if err != nil {
		return ""
	}
	return u.Host
}

// livePane is the part of rex.Live that a terminal uses.
type livePane interface {
	Events() <-chan rex.LiveEvent
	Resize(ctx context.Context, cols, rows int) error
	Release(ctx context.Context) error
	Process(ctx context.Context) (rex.Process, error)
	Write(ctx context.Context, data string) error
	Close()
}

type paneTerminal struct {
	d      *daemon
	thread int64
	conv   int64
	pane   store.Pane
	live   livePane
	out    chan miniapp.TerminalEvent
	end    chan struct{}
	once   sync.Once
	shown  atomic.Bool // the page has the pane at its size
}

// OpenTerminal opens the pane of a topic's agent (any goroutine).
func (d *daemon) OpenTerminal(ctx context.Context, p miniapp.Page, cols, rows int) (miniapp.Terminal, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*terminalCall)
	defer cancel()
	th, err := d.st.Thread(ctx, p.Thread)
	if err != nil {
		return nil, shownError("This topic is gone.")
	}
	if th.Status == store.ThreadClosed {
		return nil, shownError("This topic is closed.")
	}
	f, pane, err := d.baseFacts(ctx, th)
	if err != nil || !f.PaneExists {
		return nil, shownError("There is no pane for this topic now.")
	}
	defer d.lockPaneSize(pane.Block)()
	live, err := d.dialPane(ctx, pane, cols, rows)
	if errors.Is(err, errNoEndpoint) {
		return nil, shownError("Rex is not reachable.")
	}
	if err != nil {
		d.log.Warn("terminal: open", "thread", th.ID, "err", err)
		d.paneLeft.Store(pane.Block, d.now())
		go d.giveSizeBack(pane) // the pane can have the page's size already
		return nil, shownError("Rex did not open the pane.")
	}
	d.log.Info("terminal opened", "thread", th.ID)
	t := newPaneTerminal(d, th, pane, live)
	t.shown.Store(true)
	d.terminals.Store(t, true)
	return t, nil
}

var errNoEndpoint = errors.New("rex does not tell its address")

// dialPane connects to a pane. A rex command takes about 20 ms, so the server's
// address is kept, and asked for again only when nothing answers there. The
// pane's size is read over the connection. The caller holds lockPaneSize.
func (d *daemon) dialPane(ctx context.Context, pane store.Pane, cols, rows int) (*rex.Live, error) {
	dial := func(endpoint string) (*rex.Live, error) {
		return rex.DialLiveAfter(ctx, endpoint, pane.Session, pane.Block, cols, rows, func(size func(context.Context) (rex.PaneSize, error)) {
			d.keepPaneSize(ctx, pane, size)
		})
	}
	if known, _ := d.rexEndpoint.Load().(string); known != "" {
		live, err := dial(known)
		var refused *rex.CallError
		if err == nil || errors.As(err, &refused) || ctx.Err() != nil {
			return live, err
		}
	}
	w, err := d.rx.Whoami(ctx)
	if err != nil {
		return nil, errNoEndpoint
	}
	d.rexEndpoint.Store(w.Endpoint)
	return dial(w.Endpoint)
}

func newPaneTerminal(d *daemon, th store.Thread, pane store.Pane, live livePane) *paneTerminal {
	t := &paneTerminal{d: d, thread: th.ID, conv: th.CurrentConversationID, pane: pane, live: live,
		out: make(chan miniapp.TerminalEvent), end: make(chan struct{})}
	go func() {
		defer close(t.out)
		for e := range live.Events() {
			select {
			case t.out <- miniapp.TerminalEvent(e):
			case <-t.end:
				return
			case <-d.ctx.Done():
				return
			}
		}
	}()
	return t
}

func (t *paneTerminal) Events() <-chan miniapp.TerminalEvent { return t.out }

func (t *paneTerminal) Close() {
	t.once.Do(func() {
		close(t.end)
		t.live.Close()
		if _, opened := t.d.terminals.LoadAndDelete(t); opened {
			t.d.paneLeft.Store(t.pane.Block, t.d.now())
			go t.d.giveSizeBack(t.pane)
		}
	})
}

func (t *paneTerminal) Resize(cols, rows int) error {
	ctx, cancel := context.WithTimeout(t.d.ctx, terminalCall)
	defer cancel()
	defer t.d.lockPaneSize(t.pane.Block)()
	t.d.keepPaneSize(ctx, t.pane, nil) // a hidden page comes back: a window can have changed the size
	t.shown.Store(true)
	return t.live.Resize(ctx, cols, rows)
}

func (t *paneTerminal) Release() {
	ctx, cancel := context.WithTimeout(t.d.ctx, terminalCall)
	defer cancel()
	_ = t.live.Release(ctx)
	t.shown.Store(false)
	t.d.paneLeft.Store(t.pane.Block, t.d.now())
	go t.d.giveSizeBack(t.pane)
}

func (t *paneTerminal) Lock() string {
	ctx, cancel := context.WithTimeout(t.d.ctx, terminalCall)
	defer cancel()
	reason := t.lock(ctx)
	if reason == lockSession {
		t.Close() // the page connects again, to the new session
	}
	return reason
}

// lock is why nothing may be typed now, or "". The topic must still have the
// same session in the same pane, and that agent must be in front.
func (t *paneTerminal) lock(ctx context.Context) string {
	if t.d.paused.Load() {
		return lockPaused
	}
	th, err := t.d.st.Thread(ctx, t.thread)
	if err != nil || th.Status != store.ThreadLive {
		return lockStopped
	}
	if th.CurrentConversationID != t.conv {
		return lockSession // such as after /clear
	}
	pane, ok, err := t.d.st.PaneByConversation(ctx, t.conv)
	if err != nil || !ok || !pane.GoneAt.IsZero() || pane.Block != t.pane.Block {
		return lockStopped
	}
	if pane.Session != t.pane.Session {
		return lockSession // its tab moved to another Rex session
	}
	proc, err := t.live.Process(ctx)
	if err != nil {
		return lockUnknown
	}
	if !registry.AgentInFront(proc, pane.PID, pane.ProcessName) {
		return lockStopped
	}
	return ""
}

// Input types data once, or not at all. It never types it again.
func (t *paneTerminal) Input(data string) miniapp.InputResult {
	// Ctrl+Z would suspend the agent and leave the user at the shell.
	data = strings.ReplaceAll(data, "\x1a", "")
	if data == "" {
		return miniapp.InputRefused
	}
	ctx, cancel := context.WithTimeout(t.d.ctx, terminalCall)
	defer cancel()
	unlock, err := t.d.beginPaneInput(ctx, t.pane.Session, t.pane.Block)
	if err != nil {
		return miniapp.InputRefused
	}
	defer unlock()
	select {
	case <-t.end: // the page went away while this waited
		return miniapp.InputRefused
	default:
	}
	if t.lock(ctx) != "" {
		return miniapp.InputRefused
	}
	if strings.ContainsAny(data, "\r\n") {
		t.d.terminalEnter.Store(t.thread, t.d.now())
	}
	err = t.live.Write(ctx, data)
	var refused *rex.CallError
	switch {
	case err == nil:
		return miniapp.InputTyped
	case errors.As(err, &refused):
		return miniapp.InputRefused
	default:
		return miniapp.InputUnknown
	}
}

// AnswerNote reads the screen first, so that the topic's message knows this very
// note, and then does what the button under that message does.
func (t *paneTerminal) AnswerNote(key, label string) string {
	d := t.d
	th, err := d.st.Thread(d.ctx, t.thread)
	if err != nil {
		return "Not sent: this topic is gone."
	}
	conv, err := d.st.Conversation(d.ctx, th.CurrentConversationID)
	if err != nil || conv.Runtime != agents.Claude || conv.ID != t.pane.ConversationID {
		return "Not sent: the agent session changed."
	}
	if vt, err := d.rx.CaptureVT(d.ctx, t.pane.Session, t.pane.Block); err == nil {
		text, _ := styledText(vt)
		if n, ok := parseNoteRating(string(text)); ok && n.choice(key) == label {
			return d.answerRating(th, t.pane, key, label)
		}
	}
	d.checkNote(th, conv, t.pane, true)
	r := d.noteRecord(th.ID)
	if text, failed := d.answerNote(th, r.Msg, key, choiceHash(r.Note.Head+label)); failed {
		return text
	}
	return ""
}

// typedInTerminal tells whether a prompt that rex-tg did not type itself came
// from the topic's Terminal.
func (d *daemon) typedInTerminal(thread int64, now time.Time) bool {
	at, ok := d.terminalEnter.Load(thread)
	return ok && now.Sub(at.(time.Time)) < terminalPromptTime
}

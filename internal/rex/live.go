package rex

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

// Live is an open connection to one pane: its output as it comes, its size,
// and its input. It is one Rex client of its own, over the server's socket
// (rex.control.v1 and rex.data.terminal.v1), because the CLI has no command
// for this.
//
// While Live owns the pane, the pane has the size that Live asked for. Rex
// gives the pane back to the other clients when Live releases it, closes, or
// loses its connection.
type Live struct {
	c       *websocket.Conn
	data    *websocket.Conn
	session string
	block   string
	events  chan LiveEvent
	ctx     context.Context
	cancel  context.CancelFunc

	mu     sync.Mutex
	n      int
	wait   map[string]chan json.RawMessage
	closed bool
}

// LiveEvent is one step of the pane's output. Exactly one field is set.
type LiveEvent struct {
	Data []byte // more output
	// Seed is the whole screen and its history, to start from. When output came
	// while it was read, a better one follows soon, and no Data before it.
	Seed []byte
	Cols int // the new size, with Rows
	Rows int
	Exit bool // the pane's own program ended
}

// CallError is Rex's refusal of a call: the call did nothing.
type CallError struct{ Method, Code, Message string }

func (e *CallError) Error() string { return "rex: " + e.Method + ": " + e.Code + ": " + e.Message }

const (
	liveRevision  = 31 // the revision of the control API that this was written for
	liveCallTime  = 8 * time.Second
	liveReadLimit = 4 << 20
	seedQuiet     = 15 * time.Millisecond
	seedLimit     = time.Second // a pane that never rests
)

// The sizes that a pane can get here.
const (
	MinLiveCols, MaxLiveCols = 20, 400
	MinLiveRows, MaxLiveRows = 4, 200
)

type obj = map[string]any

// DialLive connects to a pane of the server at endpoint (Whoami.Endpoint; only
// a unix socket) and gives the pane the size cols × rows. Close ends it.
func DialLive(ctx context.Context, endpoint, session, block string, cols, rows int) (*Live, error) {
	return DialLiveAfter(ctx, endpoint, session, block, cols, rows, nil)
}

// DialLiveAfter is DialLive, but it calls before once it is connected and has
// not changed the pane yet. size reads the pane's size over this connection.
func DialLiveAfter(ctx context.Context, endpoint, session, block string, cols, rows int, before func(size func(context.Context) (PaneSize, error))) (*Live, error) {
	socket, err := socketPath(endpoint)
	if err != nil {
		return nil, err
	}
	l := newLive(session, block)
	if err := l.dial(ctx, socket, cols, rows, before); err != nil {
		l.Close()
		return nil, err
	}
	return l, nil
}

func socketPath(endpoint string) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "unix" || u.Path == "" {
		return "", errors.New("rex: live: the server has no local socket")
	}
	return u.Path, nil
}

func newLive(session, block string) *Live {
	ctx, cancel := context.WithCancel(context.Background())
	return &Live{session: session, block: block, events: make(chan LiveEvent, 64), ctx: ctx, cancel: cancel, wait: map[string]chan json.RawMessage{}}
}

func dialSocket(ctx context.Context, socket, path, protocol string) (*websocket.Conn, error) {
	hc := &http.Client{Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}}
	c, resp, err := websocket.Dial(ctx, "ws://rex"+path, &websocket.DialOptions{HTTPClient: hc, Subprotocols: []string{protocol}})
	if err != nil {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		return nil, fmt.Errorf("rex: live: %w", err)
	}
	c.SetReadLimit(liveReadLimit)
	return c, nil
}

func (l *Live) dial(ctx context.Context, socket string, cols, rows int, before func(func(context.Context) (PaneSize, error))) error {
	ctx, cancel := context.WithTimeout(ctx, 2*liveCallTime)
	defer cancel()
	if err := l.connect(ctx, socket, obj{"kind": "other", "platform": "web", "name": "rex-tg terminal"}); err != nil {
		return err
	}
	if before != nil {
		before(l.size)
	}
	if err := l.Resize(ctx, cols, rows); err != nil {
		return err
	}
	return l.openData(ctx, socket)
}

// connect opens the control connection and joins the session.
func (l *Live) connect(ctx context.Context, socket string, client obj) error {
	var err error
	if l.c, err = dialSocket(ctx, socket, "/api/control", "rex.control.v1"); err != nil {
		return err
	}
	hello, _ := json.Marshal(obj{"type": "hello", "api_revision": liveRevision,
		"client": client})
	if err := l.c.Write(ctx, websocket.MessageText, hello); err != nil {
		return fmt.Errorf("rex: live: hello: %w", err)
	}
	_, b, err := l.c.Read(ctx)
	if err != nil {
		return fmt.Errorf("rex: live: welcome: %w", err)
	}
	var w struct {
		Type     string `json:"type"`
		Protocol string `json:"protocol"`
	}
	if json.Unmarshal(b, &w) != nil || w.Type != "welcome" || w.Protocol != "rex.control.v1" {
		return errors.New("rex: live: the server gave another welcome")
	}
	go l.readControl()
	return l.call(ctx, "session.attach", obj{"session_id": l.session}, nil)
}

func (l *Live) readControl() {
	defer l.cancel()
	for {
		_, b, err := l.c.Read(l.ctx)
		if err != nil {
			return
		}
		var m struct {
			Type string `json:"type"`
			ID   string `json:"id"`
		}
		if json.Unmarshal(b, &m) != nil || m.Type != "response" {
			continue
		}
		l.mu.Lock()
		ch := l.wait[m.ID]
		delete(l.wait, m.ID)
		l.mu.Unlock()
		if ch != nil {
			ch <- b
		}
	}
}

// call runs one method and waits for its answer. An error that is not a
// CallError leaves open whether the call ran.
func (l *Live) call(ctx context.Context, method string, payload obj, out any) error {
	ctx, cancel := context.WithTimeout(ctx, liveCallTime)
	defer cancel()
	ch := make(chan json.RawMessage, 1)
	l.mu.Lock()
	l.n++
	id := strconv.Itoa(l.n)
	l.wait[id] = ch
	l.mu.Unlock()
	defer func() {
		l.mu.Lock()
		delete(l.wait, id)
		l.mu.Unlock()
	}()
	b, err := json.Marshal(obj{"type": "request", "id": id, "method": method, "payload": payload})
	if err != nil {
		return &CallError{Method: method, Code: "bad_request", Message: "not JSON"}
	}
	if err := l.c.Write(ctx, websocket.MessageText, b); err != nil {
		return fmt.Errorf("rex: %s: %w", method, err)
	}
	select {
	case r := <-ch:
		var m struct {
			Payload json.RawMessage `json:"payload"`
			Error   *struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(r, &m); err != nil {
			return fmt.Errorf("rex: %s: %w", method, err)
		}
		if m.Error != nil {
			return &CallError{Method: method, Code: m.Error.Code, Message: m.Error.Message}
		}
		if out != nil {
			if err := json.Unmarshal(m.Payload, out); err != nil {
				return fmt.Errorf("rex: %s: %w", method, err)
			}
		}
		return nil
	case <-l.ctx.Done():
		return fmt.Errorf("rex: %s: the connection closed", method)
	case <-ctx.Done():
		return fmt.Errorf("rex: %s: %w", method, ctx.Err())
	}
}

func (l *Live) terminal(ctx context.Context, method string, args obj, out any) error {
	return l.call(ctx, "com.superlogical.terminal."+method, obj{"session_id": l.session, "block_id": l.block, "args": args}, out)
}

func (l *Live) size(ctx context.Context) (PaneSize, error) {
	var r blockSize
	if err := l.terminal(ctx, "size", obj{}, &r); err != nil {
		return PaneSize{}, err
	}
	return r.paneSize()
}

func (l *Live) blocks() obj { return obj{"session_id": l.session, "block_ids": []string{l.block}} }

// Resize takes the pane and gives it this size, within the limits.
func (l *Live) Resize(ctx context.Context, cols, rows int) error {
	own := l.blocks()
	own["mode"] = "take"
	if err := l.call(ctx, "session.own_block", own, nil); err != nil {
		return err
	}
	return l.terminal(ctx, "resize", obj{
		"columns": min(max(cols, MinLiveCols), MaxLiveCols),
		"rows":    min(max(rows, MinLiveRows), MaxLiveRows),
	}, nil)
}

// Release gives the pane back, so it takes the size of the Mac again.
func (l *Live) Release(ctx context.Context) error {
	return l.call(ctx, "session.disown_block", l.blocks(), nil)
}

// Process is Client.Process over this connection.
func (l *Live) Process(ctx context.Context) (Process, error) {
	var p Process
	err := l.terminal(ctx, "process", obj{}, &p)
	return p, err
}

// Write types data. Two writes can swap, so the caller waits for one before
// the next. After an error that is not a CallError the data may have been
// typed: it must not be sent again.
func (l *Live) Write(ctx context.Context, data string) error {
	return l.terminal(ctx, "write", obj{"data": data}, nil)
}

// Events is the pane's output. It is closed when the connection ends.
func (l *Live) Events() <-chan LiveEvent { return l.events }

// SetPaneSize gives a pane a size and lets go of it.
func SetPaneSize(ctx context.Context, endpoint, session, block string, cols, rows int) error {
	l, err := DialLive(ctx, endpoint, session, block, cols, rows)
	if err == nil {
		l.Close()
	}
	return err
}

// GrowPane makes a pane of cols × was at least rows high. back gives it its size
// back and must be called.
func GrowPane(ctx context.Context, endpoint, session, block string, cols, was, rows int) (back func() error, err error) {
	if was >= rows {
		return func() error { return nil }, nil
	}
	// Rex keeps the last size when no window shows the pane, so the old size is
	// set before the pane is given back. A new connection does it when this one
	// failed: dialing sets the size.
	rest := context.WithoutCancel(ctx)
	again := func() error {
		ctx, cancel := context.WithTimeout(rest, liveCallTime)
		defer cancel()
		return SetPaneSize(ctx, endpoint, session, block, cols, was)
	}
	l, err := DialLive(ctx, endpoint, session, block, cols, rows)
	if err != nil {
		return nil, errors.Join(err, again()) // the pane may be tall already
	}
	go func() {
		for range l.events { // the output is not used
		}
	}()
	return func() error {
		defer l.Close()
		ctx, cancel := context.WithTimeout(rest, liveCallTime)
		defer cancel()
		if err := l.Resize(ctx, cols, was); err != nil {
			return again()
		}
		return nil
	}, nil
}

// Close ends the connection. Rex gives the pane back by itself.
func (l *Live) Close() {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return
	}
	l.closed = true
	l.mu.Unlock()
	l.cancel()
	for _, c := range []*websocket.Conn{l.data, l.c} {
		if c != nil {
			_ = c.CloseNow()
		}
	}
}

func (l *Live) openData(ctx context.Context, socket string) error {
	var t struct {
		Ticket string `json:"ticket"`
	}
	if err := l.call(ctx, "data.connect", obj{"session_id": l.session, "block_id": l.block,
		"data_ref_id": "terminal", "subprotocol": "rex.data.terminal.v1"}, &t); err != nil {
		return err
	}
	ticket, err := base64.RawURLEncoding.DecodeString(t.Ticket)
	if err != nil {
		return errors.New("rex: live: bad data ticket")
	}
	if l.data, err = dialSocket(ctx, socket, "/api/data", "rex.data.terminal.v1"); err != nil {
		return err
	}
	if err := l.data.Write(ctx, websocket.MessageBinary, append([]byte{1}, ticket...)); err != nil {
		return fmt.Errorf("rex: live: data: %w", err)
	}
	_, w, err := l.data.Read(ctx)
	if err != nil {
		return fmt.Errorf("rex: live: data: %w", err)
	}
	if len(w) != 32 || w[0] != 0x81 {
		return errors.New("rex: live: the data stream was refused")
	}
	go l.stream(strconv.FormatUint(binary.LittleEndian.Uint64(w[24:]), 10))
	return nil
}

func (l *Live) emit(e LiveEvent) {
	select {
	case l.events <- e:
	case <-l.ctx.Done():
	}
}

// stream reads the output. Rex starts with a snapshot in its own format, which
// is skipped; the seed is a text redraw of the pane instead. The redraw is
// exact when no output came while it was read. Else it is still sent at once, so
// that the page has something to show, and it is read again until the pane rests.
func (l *Live) stream(nonce string) {
	var (
		seeder sync.WaitGroup
		mu     sync.Mutex // orders the seed and the output
		seeded bool
		count  atomic.Int64
		once   sync.Once
	)
	seed := func() {
		defer seeder.Done()
		limit := time.Now().Add(seedLimit)
		for try := 1; ; try++ {
			n := count.Load()
			vt, err := l.redraw()
			if err != nil {
				l.cancel()
				return
			}
			if try == 1 {
				l.emit(LiveEvent{Seed: []byte(vt)})
			}
			select {
			case <-time.After(seedQuiet):
			case <-l.ctx.Done():
				return
			}
			mu.Lock()
			if exact := count.Load() == n; exact || time.Now().After(limit) {
				if !exact || try > 1 {
					l.emit(LiveEvent{Seed: []byte(vt)})
				}
				seeded = true
				mu.Unlock()
				return
			}
			mu.Unlock()
		}
	}
	defer func() {
		l.cancel()
		seeder.Wait()
		close(l.events)
	}()
	split := &streamSplitter{mark: []byte("\x1b_rex1;" + nonce + ";")}
	for {
		_, b, err := l.data.Read(l.ctx)
		if err != nil {
			return
		}
		split.feed(b, func(out []byte) {
			mu.Lock()
			defer mu.Unlock()
			count.Add(int64(len(out)))
			if seeded {
				l.emit(LiveEvent{Data: bytes.Clone(out)})
			}
		}, func(m streamMessage) {
			switch m.Type {
			case "resize":
				l.emit(LiveEvent{Cols: m.Cols, Rows: m.Rows})
			case "child_exited":
				l.emit(LiveEvent{Exit: true})
			}
			once.Do(func() { seeder.Add(1); go seed() })
		})
	}
}

func (l *Live) redraw() (string, error) {
	args := obj{"format": "vt"}
	for _, x := range []string{"cursor", "modes", "style", "scrolling_region", "charsets", "keyboard", "tabstops"} {
		args["extra_"+x] = true
	}
	var out struct {
		Content string `json:"content"`
	}
	err := l.terminal(l.ctx, "format", args, &out)
	return out.Content, err
}

// streamMessage is one of Rex's own messages in the output.
type streamMessage struct {
	Type string `json:"type"`
	Cols int    `json:"cols"`
	Rows int    `json:"rows"`
}

// streamSplitter cuts Rex's own messages (ESC _ rex1;<nonce>;<json> ESC \) out
// of the output, and drops everything before the first one: the snapshot. A
// message can be split over reads.
type streamSplitter struct {
	mark  []byte
	carry []byte
	live  bool
}

func (p *streamSplitter) feed(b []byte, out func([]byte), msg func(streamMessage)) {
	b = append(p.carry, b...)
	p.carry = nil
	emit := func(o []byte) {
		if p.live && len(o) > 0 {
			out(o)
		}
	}
	for len(b) > 0 {
		i := bytes.Index(b, p.mark)
		if i < 0 { // keep an end that may start a mark
			keep := min(len(b), len(p.mark)-1)
			for keep > 0 && !bytes.Equal(b[len(b)-keep:], p.mark[:keep]) {
				keep--
			}
			emit(b[:len(b)-keep])
			p.carry = bytes.Clone(b[len(b)-keep:])
			return
		}
		emit(b[:i])
		end := bytes.Index(b[i:], []byte("\x1b\\"))
		if end < 0 {
			p.carry = bytes.Clone(b[i:])
			return
		}
		var m streamMessage
		_ = json.Unmarshal(b[i+len(p.mark):i+end], &m)
		p.live = true
		msg(m)
		b = b[i+end+2:]
	}
}

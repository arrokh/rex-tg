package rex

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"
)

// A rex command takes about 20 ms and 30 ms of CPU, and the registry's scan asks
// two things about every pane. So questions about a block go over the server's
// socket, where the same answer takes 0.2 ms. The command stays as the way back:
// whatever fails here is asked again with it, and its errors are the ones that
// callers know. That is only right for questions, which change nothing.

const (
	readTimeout = 3 * time.Second
	readIdle    = time.Second      // a connection closes soon: it is no lasting client of Rex
	readRetry   = 30 * time.Second // after a connection that failed
)

// WithSocketReads asks about blocks over the server's socket.
func WithSocketReads() Option {
	return func(c *Client) { c.reads = &readPool{open: map[string]*reader{}} }
}

type readPool struct {
	mu       sync.Mutex
	open     map[string]*reader // by session: a connection sees the blocks of one
	endpoint string
	off      time.Time // no try before
}

type reader struct {
	l     *Live
	users int
	idle  *time.Timer
}

// ask returns the raw answer of a block method that only reads. ok is false
// when the command must be used.
func (c *Client) ask(ctx context.Context, session, block, method string, args obj) (answer json.RawMessage, ok bool) {
	if c.reads == nil || !strings.HasPrefix(session, "session:") || !strings.HasPrefix(block, "block:") {
		return nil, false
	}
	caller := ctx
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	r := c.reads.take(ctx, c, session)
	if r == nil {
		return nil, false
	}
	err := r.l.call(ctx, "com.superlogical.terminal."+method, obj{"session_id": session, "block_id": block, "args": args}, &answer)
	var refused *CallError
	c.reads.release(session, r, err != nil && !errors.As(err, &refused) && caller.Err() == nil)
	return answer, err == nil && len(answer) > 0
}

func (p *readPool) take(ctx context.Context, c *Client, session string) *reader {
	p.mu.Lock()
	defer p.mu.Unlock()
	if r := p.open[session]; r != nil {
		if r.l.ctx.Err() == nil {
			r.users++
			r.idle.Stop()
			return r
		}
		delete(p.open, session)
	}
	if time.Now().Before(p.off) {
		return nil
	}
	var l *Live
	var refused *CallError // Rex is there, but not this session: only that one goes to the command
	err := errors.New("no address yet")
	if p.endpoint != "" {
		l, err = dialReads(ctx, p.endpoint, session)
	}
	if err != nil && !errors.As(err, &refused) { // the first time, or Rex started again
		var w Whoami
		if w, err = c.Whoami(ctx); err == nil {
			p.endpoint = w.Endpoint
			l, err = dialReads(ctx, p.endpoint, session)
		}
	}
	if err != nil {
		if !errors.As(err, &refused) && !errors.Is(ctx.Err(), context.Canceled) {
			p.off = time.Now().Add(readRetry)
		}
		return nil
	}
	r := &reader{l: l, users: 1}
	r.idle = time.AfterFunc(readIdle, func() { p.close(session, r) })
	r.idle.Stop()
	p.open[session] = r
	return r
}

func (p *readPool) release(session string, r *reader, broken bool) {
	p.mu.Lock()
	r.users--
	last := r.users == 0
	if last {
		r.idle.Reset(readIdle)
	}
	p.mu.Unlock()
	if broken {
		r.l.Close() // the others ask with the command
	}
}

func (p *readPool) close(session string, r *reader) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if r.users > 0 {
		return
	}
	if p.open[session] == r {
		delete(p.open, session)
	}
	r.l.Close()
}

// dialReads connects to a session as a rex command does.
func dialReads(ctx context.Context, endpoint, session string) (*Live, error) {
	socket, err := socketPath(endpoint)
	if err != nil {
		return nil, err
	}
	l := newLive(session, "")
	if err := l.connect(ctx, socket, obj{"kind": "cli", "platform": "macos", "name": "rex-tg"}); err != nil {
		l.Close()
		return nil, err
	}
	return l, nil
}

// blockCall runs a block method that only reads and returns its JSON.
func (c *Client) blockCall(ctx context.Context, session, block, method string) ([]byte, error) {
	if answer, ok := c.ask(ctx, session, block, method, obj{}); ok {
		return answer, nil
	}
	return c.run(ctx, "block call "+method, nil, "block", "call", "-s", session, "-b", block, method)
}

func (c *Client) blockCallJSON(ctx context.Context, session, block, method string, v any) error {
	out, err := c.blockCall(ctx, session, block, method)
	if err != nil {
		return err
	}
	return parseOutput("block call "+method, out, v)
}

// screen reads the text of a block as rex capture --trim prints it.
func (c *Client) screen(ctx context.Context, session, block, format string) (string, bool) {
	answer, ok := c.ask(ctx, session, block, "format", obj{"format": format, "trim": true})
	var out struct {
		Content *string `json:"content"`
	}
	if !ok || json.Unmarshal(answer, &out) != nil || out.Content == nil {
		return "", false
	}
	if strings.HasSuffix(*out.Content, "\n") {
		return *out.Content, true
	}
	return *out.Content + "\n", true
}

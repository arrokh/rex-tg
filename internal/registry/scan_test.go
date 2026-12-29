package registry

import (
	"context"
	"sync"
	"testing"
	"time"

	"rex-tg/internal/agents"
	"rex-tg/internal/rex"
)

// gatedRex holds chosen calls. A call reads the fake first and then waits, so
// its answer is as old as the moment it began.
type gatedRex struct {
	*fakeRex
	entered chan string   // a held call announces itself
	release chan struct{} // one receive per held call; closed lets all go

	mu            sync.Mutex
	hold          map[string]bool // call names to hold
	running, most int             // Blocks, Process, and ProgramStatus calls
}

func (g *gatedRex) enter() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.running++
	g.most = max(g.most, g.running)
}

// leave holds the call when its name is chosen.
func (g *gatedRex) leave(name string) {
	g.mu.Lock()
	held := g.hold[name]
	g.mu.Unlock()
	if held {
		g.entered <- name
		<-g.release
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.running--
}

// stopHolding lets later calls of name pass.
func (g *gatedRex) stopHolding(name string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.hold, name)
}

func (g *gatedRex) Blocks(ctx context.Context, s string) ([]rex.Block, error) {
	g.enter()
	out, err := g.fakeRex.Blocks(ctx, s)
	g.leave("blocks " + s)
	return out, err
}

func (g *gatedRex) Process(ctx context.Context, s, b string) (rex.Process, error) {
	g.enter()
	out, err := g.fakeRex.Process(ctx, s, b)
	g.leave("process " + b)
	return out, err
}

func (g *gatedRex) ProgramStatus(ctx context.Context, s, b string) ([]rex.StatusRecord, error) {
	g.enter()
	out, err := g.fakeRex.ProgramStatus(ctx, s, b)
	g.leave("status " + b)
	return out, err
}

// setStatus replaces the status records of a block.
func (f *fakeRex) setStatus(b string, recs ...rex.StatusRecord) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status[b] = recs
}

// gate puts a gatedRex that holds the named calls in front of the registry.
func (e *env) gate(hold ...string) *gatedRex {
	g := &gatedRex{fakeRex: e.rx, entered: make(chan string, 100), release: make(chan struct{}), hold: map[string]bool{}}
	for _, name := range hold {
		g.hold[name] = true
	}
	e.reg.rx = g
	return g
}

type scanResult struct {
	ch  []Change
	err error
}

func (e *env) startScan() <-chan scanResult {
	done := make(chan scanResult, 1)
	go func() {
		ch, err := e.reg.Scan(e.ctx)
		done <- scanResult{ch, err}
	}()
	return done
}

// during runs a scan, holds the named call, runs f while it is held, and
// returns the scan's changes.
func (e *env) during(call string, f func()) []Change {
	e.t.Helper()
	g := e.gate(call)
	done := e.startScan()
	<-g.entered
	g.stopHolding(call) // f and the second read must pass
	f()
	close(g.release)
	res := <-done
	if res.err != nil {
		e.t.Fatal(res.err)
	}
	return res.ch
}

func TestAgentsDoesNotWaitForScan(t *testing.T) {
	e := newEnv(t)
	e.rx.setBlock(sess1, "b1", claudeProc(100, cwdA))
	e.claudeHook("b1", "SessionStart", "c1", "startup", e.at(1))
	e.during("process b1", func() {
		views, err := e.reg.Agents(e.ctx)
		if err != nil || len(views) != 1 {
			t.Errorf("views = %+v, %v", views, err)
		}
		if e.reg.scanMu.TryLock() {
			t.Error("a second scan could start")
			e.reg.scanMu.Unlock()
		}
	})
}

// A scan that is reading a prompt must finish before rex-tg may type.
func TestReadyWaitsForScan(t *testing.T) {
	e := newEnv(t)
	e.rx.setBlock(sess1, "b1", claudeProc(100, cwdA))
	e.claudeHook("b1", "SessionStart", "c1", "startup", e.at(1))
	pane, _, err := e.st.PaneByBlock(e.ctx, e.reg.opt.Host, "b1")
	if err != nil {
		t.Fatal(err)
	}
	answered := make(chan struct{})
	e.during("process b1", func() {
		go func() {
			_, _, _ = e.reg.Ready(e.ctx, pane.ID, e.at(2))
			close(answered)
		}()
		select {
		case <-answered:
			t.Error("Ready answered from the state before the scan")
		case <-time.After(50 * time.Millisecond):
		}
	})
	<-answered
}

func TestScanDoesNotUndoHook(t *testing.T) {
	e := newEnv(t)
	e.rx.setBlock(sess1, "b1", shellProc(1))
	e.claudeHook("b1", "SessionStart", "c0", "startup", e.at(1)) // rejected: no agent yet
	e.rx.setBlock(sess1, "b2", claudeProc(200, cwdA))
	e.claudeHook("b2", "SessionStart", "c2", "startup", e.at(1))
	e.rx.setBlock(sess1, "b2", shellProc(2)) // the scan reads this, then an agent starts again
	ch := e.during("process b2", func() {
		e.rx.setBlock(sess1, "b2", claudeProc(300, cwdA))
		e.claudeHook("b2", "SessionStart", "c3", "startup", e.at(10))
	})
	if len(ch) != 0 {
		t.Errorf("changes = %v", kinds(ch))
	}
	if p := e.pane("b2"); p.ConversationID != e.conv(agents.Claude, "c3").ID || p.PID != 300 {
		t.Errorf("pane = %+v", p)
	}
}

func TestScanDoesNotLoseAgentThatStarts(t *testing.T) {
	e := newEnv(t)
	e.rx.setBlock(sess1, "b1", shellProc(1))
	e.during("process b1", func() {
		e.rx.setBlock(sess1, "b1", claudeProc(100, cwdA))
		e.claudeHook("b1", "SessionStart", "c1", "startup", e.at(10))
	})
	if p := e.pane("b1"); p.ConversationID != e.conv(agents.Claude, "c1").ID {
		t.Errorf("pane = %+v", p)
	}
}

func TestScanDoesNotUndoStatusEvent(t *testing.T) {
	e := newEnv(t)
	e.rx.setBlock(sess1, "b1", claudeProc(100, cwdA))
	e.claudeHook("b1", "SessionStart", "c1", "startup", e.at(1))
	// A record without a time counts as new when it is applied.
	e.rx.status["b1"] = []rex.StatusRecord{{State: "working"}}
	e.during("status b1", func() {
		e.rx.setStatus("b1", rex.StatusRecord{State: "idle", UpdatedAt: e.at(20)})
		e.status("b1", "idle", "", e.at(20))
	})
	if got := e.pane("b1").State; got != "idle" {
		t.Errorf("state = %q", got)
	}
}

func TestScanDoesNotUndoTranscriptSignal(t *testing.T) {
	e := newEnv(t)
	e.rx.setBlock(sess1, "b1", claudeProc(100, cwdA))
	e.claudeHook("b1", "SessionStart", "c1", "startup", e.at(1))
	e.rx.status["b1"] = []rex.StatusRecord{{State: "working"}}
	e.during("status b1", func() {
		e.rx.setStatus("b1")
		if _, err := e.reg.TranscriptSignal(e.ctx, e.conv(agents.Claude, "c1").ID, Signal{State: "idle", At: e.at(20)}); err != nil {
			t.Error(err)
		}
	})
	if got := e.pane("b1").State; got != "idle" {
		t.Errorf("state = %q", got)
	}
}

func TestScanDoesNotEndBusyWindow(t *testing.T) {
	e := newEnv(t)
	e.rx.setBlock(sess1, "b1", claudeProc(100, cwdA))
	e.claudeHook("b1", "SessionStart", "c1", "startup", e.at(1))
	e.rx.status["b1"] = []rex.StatusRecord{{State: "working"}}
	e.during("status b1", func() {
		e.rx.setStatus("b1")
		if err := e.reg.MarkTyped(e.ctx, e.pane("b1").ID, e.now); err != nil {
			t.Error(err)
		}
	})
	if e.pane("b1").BusyUntil.IsZero() {
		t.Error("the busy window is gone")
	}
}

func TestScanDoesNotReviveClosedPane(t *testing.T) {
	e := newEnv(t)
	e.rx.setBlock(sess1, "b1", claudeProc(100, cwdA))
	e.claudeHook("b1", "SessionStart", "c1", "startup", e.at(1))
	ch := e.during("process b1", func() {
		e.rx.removeBlock(sess1, "b1")
		e.event(rex.BlockClosed, "b1")
	})
	if len(ch) != 0 || e.pane("b1").GoneAt.IsZero() {
		t.Errorf("changes = %v, pane = %+v", kinds(ch), e.pane("b1"))
	}
}

func TestScanKeepsPaneThatAppearsAfterListing(t *testing.T) {
	e := newEnv(t)
	e.rx.setBlock(sess1, "b1", claudeProc(100, cwdA))
	ch := e.during("blocks "+sess1, func() {
		e.rx.setBlock(sess1, "b2", claudeProc(200, cwdA))
		e.claudeHook("b2", "SessionStart", "c2", "startup", e.at(10))
	})
	if has(ch, PaneGone) || !e.pane("b2").GoneAt.IsZero() || e.pane("b2").ConversationID == 0 {
		t.Errorf("changes = %v, pane = %+v", kinds(ch), e.pane("b2"))
	}
}

func TestScanFindsPaneThatMovesDuringReads(t *testing.T) {
	const sess2 = "session:two"
	e := newEnv(t)
	e.rx.setBlock(sess2, "b0", shellProc(1))
	e.rx.setBlock(sess1, "b1", claudeProc(100, cwdA))
	e.claudeHook("b1", "SessionStart", "c1", "startup", e.at(1))
	// Both listings are from before the move: the block is in the old session,
	// and its process read there fails.
	g := e.gate("blocks "+sess1, "blocks "+sess2)
	done := e.startScan()
	<-g.entered
	<-g.entered
	e.rx.removeBlock(sess1, "b1")
	e.rx.setBlock(sess2, "b1", claudeProc(100, cwdA))
	close(g.release)
	res := <-done
	if res.err != nil {
		t.Fatal(res.err)
	}
	ch := res.ch
	if has(ch, PaneGone) || has(ch, SessionStopped) || !e.pane("b1").GoneAt.IsZero() {
		t.Fatalf("changes = %v, pane = %+v", kinds(ch), e.pane("b1"))
	}
	ch = mustScan(e)
	wantKinds(t, ch, PaneMoved)
	if e.pane("b1").Session != sess2 {
		t.Errorf("pane = %+v", e.pane("b1"))
	}
}

// At most scanCalls calls run at once, and the changes keep the listing's
// order.
func TestScanLimitsCallsAndKeepsOrder(t *testing.T) {
	e := newEnv(t)
	var sessions, blocks []string
	for _, s := range []string{"1", "2", "3", "4", "5", "6"} {
		sessions = append(sessions, "session:"+s)
		for _, b := range []string{"a", "b"} {
			id := "b" + s + b
			blocks = append(blocks, id)
			e.rx.setBlock("session:"+s, id, claudeProc(100+len(blocks), "/w/"+id))
			e.rx.status[id] = []rex.StatusRecord{{State: "idle", UpdatedAt: e.at(3)}}
		}
	}
	var hold []string
	for _, s := range sessions {
		hold = append(hold, "blocks "+s)
	}
	for _, b := range blocks {
		hold = append(hold, "process "+b, "status "+b)
	}
	g := e.gate(hold...)
	done := e.startScan()
	// The listings come first, one call each: each release lets the next begin.
	for range scanCalls {
		<-g.entered
	}
	for range len(sessions) - scanCalls {
		g.release <- struct{}{}
		<-g.entered
	}
	for range scanCalls {
		g.release <- struct{}{}
	}
	// Then the blocks. scanCalls reads are held together; after that, release
	// calls until the scan ends.
	for range scanCalls {
		<-g.entered
	}
	var res scanResult
	for running := true; running; {
		select {
		case g.release <- struct{}{}:
		case <-g.entered:
		case res = <-done:
			running = false
		}
	}
	if res.err != nil {
		t.Fatal(res.err)
	}
	if g.most != scanCalls {
		t.Errorf("most calls at once = %d", g.most)
	}
	var want, got []int64
	for _, b := range blocks {
		want = append(want, e.pane(b).ID)
	}
	for _, c := range res.ch {
		if c.Kind == StateChanged {
			got = append(got, c.PaneID)
		}
	}
	if len(got) != len(want) {
		t.Fatalf("state changes = %v, want %v", got, want)
	}
	for i := range got {
		if got[i] != want[i] || (i > 0 && got[i] < got[i-1]) {
			t.Fatalf("order = %v, want %v", got, want)
		}
	}
}

// A failed call keeps every pane, also one that Rex no longer lists.
func TestScanWithFailedReadMarksNothingGone(t *testing.T) {
	e := newEnv(t)
	e.rx.setBlock(sess1, "b1", claudeProc(100, cwdA))
	e.rx.setBlock(sess1, "b2", claudeProc(200, cwdA))
	e.claudeHook("b1", "SessionStart", "c1", "startup", e.at(1))
	e.rx.removeBlock(sess1, "b1")
	e.rx.procErr = errTest
	mustScan(e)
	if p := e.pane("b1"); !p.GoneAt.IsZero() {
		t.Errorf("pane = %+v", p)
	}
}

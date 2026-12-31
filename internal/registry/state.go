package registry

import (
	"context"
	"fmt"
	"time"

	"rex-tg/internal/rex"
	"rex-tg/internal/store"
)

func validState(s string) bool {
	switch s {
	case "idle", "working", "done", "blocked", "error":
		return true
	}
	return false
}

func maxTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// signal merges one state signal into a pane's state. The newest signal wins.
// A prompt (prompt true) always means working, even when a newer-looking but
// stale done is on record. A working signal clears the busy window.
func (r *Registry) signal(ctx context.Context, pane store.Pane, mem *paneMem, state, kind, msg string, at time.Time, prompt bool, now time.Time) ([]Change, error) {
	if !validState(state) {
		return nil, nil
	}
	if at.IsZero() {
		at = now
	}
	if mem.asking() {
		// A worker's prompt is open. A hook reports that prompt too, as if it
		// were the agent's: only the agent's own record tells (applyRecord).
		if state != "blocked" && !at.Before(mem.behindAt) {
			mem.behind, mem.behindAt = state, at
		}
		return nil, nil
	}
	if at.Before(mem.stateAt) {
		return nil, nil // older than what we know, also a replayed prompt line
	}
	if state != "blocked" {
		kind = ""
	}
	if state == "blocked" && mem.state != "blocked" {
		mem.before = mem.state
	}
	prevState, prevKind := mem.state, mem.kind
	switch state {
	case "working":
		if prompt {
			// Never earlier than the idle we saw, so Ready stays false.
			mem.lastWorking = maxTime(at, mem.lastIdle)
			at = maxTime(at, mem.stateAt)
		} else {
			mem.lastWorking = at
		}
		if !pane.BusyUntil.IsZero() {
			if err := r.st.SetPaneBusyUntil(ctx, pane.ID, time.Time{}); err != nil {
				return nil, fmt.Errorf("registry: clear busy: %w", err)
			}
		}
	case "idle", "done":
		mem.lastIdle = at
	}
	mem.state, mem.kind, mem.stateAt = state, kind, at
	if err := r.st.SetPaneState(ctx, pane.ID, state, kind, at); err != nil {
		return nil, fmt.Errorf("registry: save pane state: %w", err)
	}
	if prevState == state && prevKind == kind {
		return nil, nil
	}
	return []Change{{Kind: StateChanged, PaneID: pane.ID, ConversationID: pane.ConversationID,
		State: state, StateKind: kind, Msg: msg}}, nil
}

// workerStatus merges the status record of one of the agent's workers. Only a
// permission prompt changes the pane's state, and its end gives the pane back
// the state of the agent.
func (r *Registry) workerStatus(ctx context.Context, pane store.Pane, mem *paneMem, rec rex.StatusRecord, now time.Time) ([]Change, error) {
	if !mem.hasProc {
		return nil, nil
	}
	old, known := mem.asks[rec.ID]
	if !rec.WorkerPrompt() {
		delete(mem.asks, rec.ID)
		if !known || old.over || mem.asking() {
			return nil, nil
		}
		return r.asksOver(ctx, pane, mem, now)
	}
	if known && old.at.Equal(rec.UpdatedAt) {
		return nil, nil
	}
	var ch []Change
	if !mem.asking() {
		mem.behind, mem.behindAt = mem.state, mem.stateAt
		if mem.state == "blocked" && mem.own != "blocked" {
			// The hook of the same prompt came first, or this is a restart.
			mem.behind, mem.behindAt = mem.before, time.Time{}
		}
		var err error
		if ch, err = r.signal(ctx, pane, mem, rec.State, rec.Kind, rec.Msg, maxTime(rec.UpdatedAt, mem.stateAt), false, now); err != nil {
			return nil, err
		}
	}
	if mem.asks == nil {
		mem.asks = map[string]workerAsk{}
	}
	mem.asks[rec.ID] = workerAsk{at: rec.UpdatedAt}
	return ch, nil
}

// asksOver gives the pane the state of the agent again, after the last
// worker's prompt ended.
func (r *Registry) asksOver(ctx context.Context, pane store.Pane, mem *paneMem, now time.Time) ([]Change, error) {
	state := mem.behind
	mem.behind, mem.behindAt = "", time.Time{}
	switch state {
	case "blocked":
		return nil, nil // the agent has a prompt of its own
	case "":
		state = "working" // not known: nothing is typed until the agent reports
	}
	return r.signal(ctx, pane, mem, state, "", "", maxTime(now, mem.stateAt), false, now)
}

// clearState forgets a pane's state (its agent left).
func (r *Registry) clearState(ctx context.Context, paneID int64, mem *paneMem) error {
	mem.state, mem.kind = "", ""
	mem.stateAt, mem.lastWorking, mem.lastIdle = time.Time{}, time.Time{}, time.Time{}
	mem.asks, mem.behind, mem.behindAt, mem.own, mem.before = nil, "", time.Time{}, "", ""
	if err := r.st.SetPaneState(ctx, paneID, "", "", time.Time{}); err != nil {
		return fmt.Errorf("registry: clear pane state: %w", err)
	}
	if err := r.st.SetPaneBusyUntil(ctx, paneID, time.Time{}); err != nil {
		return fmt.Errorf("registry: clear busy: %w", err)
	}
	return nil
}

// TranscriptSignal merges a state signal from the daemon's tailers. A Signal
// with State working and Kind "prompt" is a prompt line.
func (r *Registry) TranscriptSignal(ctx context.Context, convID int64, sig Signal) ([]Change, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	pane, ok, err := r.st.PaneByConversation(ctx, convID)
	if err != nil || !ok {
		return nil, err
	}
	r.touch(pane.Block)
	return r.transcriptSignal(ctx, pane, r.memFor(ctx, pane), sig)
}

// RestoreSignal merges the last transcript signal of a session again after a
// restart: the old process may have stopped before it saved the pane's state.
// A state that is as new or newer wins, as always. A pane without a state gets
// the signal only when its agent process is older than the signal: otherwise
// an earlier process wrote it, and says nothing about this one.
func (r *Registry) RestoreSignal(ctx context.Context, convID int64, sig Signal) ([]Change, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	pane, ok, err := r.st.PaneByConversation(ctx, convID)
	if err != nil || !ok {
		return nil, err
	}
	r.touch(pane.Block)
	mem := r.memFor(ctx, pane)
	// The database keeps milliseconds.
	if !sig.At.Truncate(time.Millisecond).After(mem.stateAt) {
		return nil, nil
	}
	if mem.state == "" {
		// ps gives whole seconds. Without a start time nothing is proven.
		start, err := r.opt.ProcStart(pane.PID)
		if err != nil || start.IsZero() || !sig.At.After(start.Add(time.Second)) {
			return nil, nil
		}
	}
	return r.transcriptSignal(ctx, pane, mem, sig)
}

func (r *Registry) transcriptSignal(ctx context.Context, pane store.Pane, mem *paneMem, sig Signal) ([]Change, error) {
	if sig.Kind == PromptGone && mem.asking() {
		if sig.At.Before(mem.stateAt) {
			return nil, nil // another prompt came after the screen was read
		}
		for id, a := range mem.asks {
			// A newer prompt can have come after the screen was read.
			a.over = a.over || !a.at.After(sig.At)
			mem.asks[id] = a
		}
		if mem.asking() {
			return nil, nil
		}
		return r.asksOver(ctx, pane, mem, r.opt.Now())
	}
	if sig.State == "blocked" && !mem.asking() && len(mem.asks) > 0 {
		// A worker's prompt that was taken for gone is on the screen after all.
		state, at := mem.state, mem.stateAt
		ch, err := r.signal(ctx, pane, mem, sig.State, sig.Kind, "", sig.At, false, r.opt.Now())
		if err != nil || mem.state != "blocked" {
			return ch, err
		}
		mem.behind, mem.behindAt = state, at
		for id, a := range mem.asks {
			a.over = false
			mem.asks[id] = a
		}
		return ch, nil
	}
	prompt := sig.State == "working" && sig.Kind == "prompt"
	kind := sig.Kind
	if prompt {
		kind = ""
	}
	return r.signal(ctx, pane, mem, sig.State, kind, "", sig.At, prompt, r.opt.Now())
}

// Ready tells whether the pane is in its ordinary ready state for queued
// input. When not, the reason says why. Ready needs an idle or done signal
// newer than the last working signal. Silence never counts as idle. A blocked
// pane, an error state, or a pane that was typed into a moment ago is not
// ordinarily ready; the daemon may separately allow guarded recovery input
// after a fresh Rex status confirms an error or a settled state.
// Reasons of Ready that the daemon tells apart.
const (
	// ReasonWorking: the agent works and nothing else stops typing, so a
	// message may steer the run (input.while_busy).
	ReasonWorking = "the agent is working"
	// ReasonBlocked: the agent waits for an answer to a prompt.
	ReasonBlocked = "the agent is waiting for an answer to a prompt"
	// ReasonError: the agent reported an error, not readiness.
	ReasonError = "the agent is in an error state"
	// ReasonJustTyped: a message was typed and the agent has not taken it.
	ReasonJustTyped = "a message was just typed; waiting for the agent to take it"
)

func (r *Registry) Ready(ctx context.Context, paneID int64, now time.Time) (bool, string, error) {
	// Not from before a running scan: the scan may be reading that a prompt is
	// open now, and a message typed on the old state would answer it.
	r.scanMu.Lock()
	defer r.scanMu.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	pane, err := r.st.Pane(ctx, paneID)
	if err != nil {
		return false, "", fmt.Errorf("registry: ready: %w", err)
	}
	if !pane.GoneAt.IsZero() {
		return false, "the pane is closed", nil
	}
	if pane.ConversationID == 0 {
		return false, "no agent session runs in the pane", nil
	}
	mem := r.memFor(ctx, pane)
	switch {
	case mem.state == "blocked":
		return false, ReasonBlocked, nil
	case pane.BusyUntil.After(now):
		return false, ReasonJustTyped, nil
	case mem.state == "working":
		return false, ReasonWorking, nil
	case mem.state == "error":
		return false, ReasonError, nil
	case mem.lastIdle.IsZero() || !mem.lastIdle.After(mem.lastWorking):
		return false, "no idle signal yet", nil
	}
	return true, "", nil
}

// MarkTaken ends the busy window of MarkTyped: the agent showed that it took
// what was typed, and that was no message, so no turn starts.
func (r *Registry) MarkTaken(ctx context.Context, paneID int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.st.SetPaneBusyUntil(ctx, paneID, time.Time{}); err != nil {
		return fmt.Errorf("registry: mark taken: %w", err)
	}
	return nil
}

// MarkTyped starts the busy window after rex-tg typed a message into the
// pane. A working signal or a prompt clears it.
func (r *Registry) MarkTyped(ctx context.Context, paneID int64, now time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.st.SetPaneBusyUntil(ctx, paneID, now.Add(r.opt.BusyAfterTyping)); err != nil {
		return fmt.Errorf("registry: mark typed: %w", err)
	}
	// A status that a scan read before the typing must not end the busy window.
	if r.touched != nil {
		pane, err := r.st.Pane(ctx, paneID)
		if err != nil {
			return fmt.Errorf("registry: mark typed: %w", err)
		}
		r.touch(pane.Block)
	}
	return nil
}

// Agents lists the panes that run an agent, including unresolved ones.
func (r *Registry) Agents(ctx context.Context) ([]AgentView, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	panes, err := r.st.Panes(ctx)
	if err != nil {
		return nil, fmt.Errorf("registry: agents: %w", err)
	}
	var out []AgentView
	for _, p := range panes {
		if p.Host != r.opt.Host {
			continue
		}
		mem := r.memFor(ctx, p)
		v := AgentView{Pane: p, Resolution: "unresolved"}
		switch {
		case p.ConversationID != 0:
			c, err := r.st.Conversation(ctx, p.ConversationID)
			if err != nil {
				return nil, fmt.Errorf("registry: agents: %w", err)
			}
			v.Conversation, v.Runtime = &c, c.Runtime
			v.Resolution = p.Source
			if v.Resolution == "" {
				v.Resolution = "scan"
			}
			if t, ok, err := r.st.ThreadByConversation(ctx, c.ID); err != nil {
				return nil, fmt.Errorf("registry: agents: %w", err)
			} else if ok {
				v.Thread = &t
			}
		case mem.hasProc:
			v.Runtime = mem.proc.rt
		default:
			continue
		}
		out = append(out, v)
	}
	return out, nil
}

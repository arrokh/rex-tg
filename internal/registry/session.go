package registry

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"time"

	"rex-tg/internal/agents"
	"rex-tg/internal/rex"
	"rex-tg/internal/store"
)

// session is what a hook or the guess resolver knows about a session.
type session struct {
	ID, Transcript, CWD, Title string
	Started                    time.Time
	moved                      time.Time // when it went to the background; zero for a session in a terminal
	verifiedResumeHook         bool
	verifiedResumeStatus       bool
	resumeProcess              *rex.Process // physical process read with the verified resume evidence
}

// syncPane compares a pane's foreground process with what the registry knows.
// It stops a session whose process left, tracks a new agent process, and, when
// guess is true, tries to resolve a pane that has an agent but no session.
func (r *Registry) syncPane(ctx context.Context, rexSession, block, label string, proc rex.Process, guess bool, now time.Time) ([]Change, error) {
	fg := proc.Foreground
	rt, isAgent := Detect(r.opt.Rules, fg)
	pane, exists, err := r.st.PaneByBlock(ctx, r.opt.Host, block)
	if err != nil {
		return nil, fmt.Errorf("registry: find pane: %w", err)
	}
	if !exists && !isAgent {
		return nil, nil
	}
	// A pane's name can change in Rex at any time, and a pane that a hook
	// reported first has no name yet. Topic names follow it.
	out := movedChange(pane, exists, rexSession)
	if !exists || !pane.GoneAt.IsZero() || pane.Session != rexSession || (label != "" && label != pane.Label) {
		if pane, err = r.st.UpsertPane(ctx, r.opt.Host, block, rexSession, label, now); err != nil {
			return nil, fmt.Errorf("registry: upsert pane: %w", err)
		}
	}
	mem := r.memFor(ctx, pane)
	if mem.hasProc && (!isAgent || mem.proc.pid != fg.PID || mem.proc.name != fg.Name) {
		ch, err := r.stopOccupant(ctx, pane, mem)
		if err != nil {
			return nil, err
		}
		out = append(out, ch...)
		if pane, err = r.st.Pane(ctx, pane.ID); err != nil {
			return nil, fmt.Errorf("registry: reload pane: %w", err)
		}
	}
	if !isAgent {
		return out, nil
	}
	if !mem.hasProc {
		r.opt.Logger.Info("agent process detected", "runtime", rt, "block", block, "session_resolved", pane.ConversationID != 0)
		mem.hasProc = true
		mem.proc = procIdent{pid: fg.PID, name: fg.Name, rt: rt, cwd: fg.CWD, start: r.startOf(fg.PID, now)}
	}
	if guess && pane.ConversationID == 0 && !r.recreateTargetForPane(pane) {
		ch, err := r.guess(ctx, pane, mem, now)
		if err != nil {
			return nil, err
		}
		out = append(out, ch...)
	}
	return out, nil
}

// stopOccupant handles an agent process that left the pane. The session
// stops; its topic goes offline when it was the topic's current session.
func (r *Registry) stopOccupant(ctx context.Context, pane store.Pane, mem *paneMem) ([]Change, error) {
	conv := pane.ConversationID
	mem.hasProc = false
	mem.proc = procIdent{}
	if err := r.clearState(ctx, pane.ID, mem); err != nil {
		return nil, err
	}
	if conv == 0 {
		return nil, nil
	}
	if err := r.st.SetPaneOccupant(ctx, pane.ID, 0, 0, "", ""); err != nil {
		return nil, fmt.Errorf("registry: clear occupant: %w", err)
	}
	out := []Change{{Kind: SessionStopped, PaneID: pane.ID, ConversationID: conv, Block: pane.Block}}
	off, err := r.topicOffline(ctx, conv, pane.ID, ReasonAgentExited)
	return append(out, off...), err
}

// topicOffline sets the topic offline when conv is its current session and it
// is live.
func (r *Registry) topicOffline(ctx context.Context, conv, paneID int64, reason string) ([]Change, error) {
	th, ok, err := r.st.ThreadByConversation(ctx, conv)
	if err != nil {
		return nil, fmt.Errorf("registry: find topic: %w", err)
	}
	if !ok || th.CurrentConversationID != conv || th.Status != store.ThreadLive {
		return nil, nil
	}
	changed, err := r.st.SetThreadStatusIf(ctx, th.ID, store.ThreadLive, store.ThreadOffline)
	if err != nil {
		return nil, fmt.Errorf("registry: topic offline: %w", err)
	}
	if !changed { // a close or another registry transition won the race
		return nil, nil
	}
	return []Change{{Kind: TopicOffline, PaneID: paneID, ConversationID: conv, ThreadID: th.ID, Reason: reason}}, nil
}

// movedChange reports that an open pane is now in another Rex session.
func movedChange(pane store.Pane, exists bool, session string) []Change {
	if !exists || !pane.GoneAt.IsZero() || pane.Session == "" || pane.Session == session {
		return nil
	}
	return []Change{{Kind: PaneMoved, PaneID: pane.ID, ConversationID: pane.ConversationID, Block: pane.Block, FromSession: pane.Session, ToSession: session}}
}

// paneClosedOrMoved handles a block that left its Rex session. A tab that
// moves to another session closes its blocks in the old one, but they keep
// their IDs and processes. The pane is gone only when no session has it. When
// Rex cannot answer, the pane stays as it is until the next scan.
func (r *Registry) paneClosedOrMoved(ctx context.Context, pane store.Pane, now time.Time) ([]Change, error) {
	session, err := r.sessionForBlock(ctx, pane.Block)
	if err != nil {
		return nil, err
	}
	if session == "" {
		return r.paneGone(ctx, pane, now)
	}
	proc, err := r.rx.Process(ctx, session, pane.Block)
	if rex.IsGone(err) {
		return r.paneGone(ctx, pane, now)
	}
	if err != nil {
		return nil, fmt.Errorf("registry: process of %s: %w", pane.Block, err)
	}
	return r.syncPane(ctx, session, pane.Block, "", proc, true, now)
}

// paneGone handles a closed Rex block.
func (r *Registry) paneGone(ctx context.Context, pane store.Pane, now time.Time) ([]Change, error) {
	conv := pane.ConversationID
	if err := r.st.MarkPaneGone(ctx, pane.ID, now); err != nil {
		return nil, fmt.Errorf("registry: mark pane gone: %w", err)
	}
	delete(r.panes, pane.ID)
	out := []Change{{Kind: PaneGone, PaneID: pane.ID, ConversationID: conv, Block: pane.Block}}
	if conv == 0 {
		return out, nil
	}
	off, err := r.topicOffline(ctx, conv, pane.ID, ReasonPaneClosed)
	return append(out, off...), err
}

// readHeader reads the session identity from a transcript file.
func (r *Registry) readHeader(rt agents.Runtime, path string) (agents.Header, error) {
	a, ok := r.adapter(rt)
	if !ok {
		return agents.Header{}, fmt.Errorf("registry: no adapter for %s", rt)
	}
	f, err := os.Open(path)
	if err != nil {
		return agents.Header{}, err
	}
	defer f.Close()
	return a.ReadHeader(f)
}

// guess resolves a pane that has an agent but no hook report: the newest
// transcript of the runtime in the same folder that changed after the process
// started, when it is the only one that fits.
func (r *Registry) guess(ctx context.Context, pane store.Pane, mem *paneMem, now time.Time) ([]Change, error) {
	rt, cwd := mem.proc.rt, mem.proc.cwd
	a, ok := r.adapter(rt)
	if !ok || cwd == "" {
		return nil, nil
	}
	cands, err := a.TranscriptCandidates(r.opt.Home, cwd, mem.proc.start)
	if err != nil {
		return nil, fmt.Errorf("registry: transcript candidates: %w", err)
	}
	// Another unresolved agent of the same runtime in the same folder makes
	// every file ambiguous.
	for id, other := range r.panes {
		if id == pane.ID || !other.hasProc || other.proc.rt != rt || other.proc.cwd != cwd {
			continue
		}
		op, err := r.st.Pane(ctx, id)
		if err == nil && op.GoneAt.IsZero() && op.ConversationID == 0 {
			return nil, nil
		}
	}
	var fit []session
	for _, path := range cands {
		if a.IsSubagentTranscript(path) {
			continue
		}
		h, err := r.readHeader(rt, path)
		if err != nil || h.SessionID == "" {
			continue // not readable yet, or not a session file
		}
		if c, found, err := r.st.ConversationByNative(ctx, rt, h.SessionID); err == nil && found {
			if p, running, err := r.st.PaneByConversation(ctx, c.ID); err == nil && running && p.ID != pane.ID {
				continue // runs in another pane
			}
		}
		fit = append(fit, session{ID: h.SessionID, Transcript: path, CWD: firstNonEmpty(h.CWD, cwd), Title: h.Title, Started: h.StartedAt})
	}
	if len(fit) != 1 {
		return nil, nil // none, or unresolved because several fit
	}
	ch, _, err := r.adopt(ctx, pane, mem, rt, fit[0], "", store.SourceGuess, now)
	return ch, err
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func (r *Registry) recreateTargetForPane(pane store.Pane) bool {
	for _, target := range r.recreateTargets {
		if target.Host == pane.Host && target.Session == pane.Session && pane.Block != target.OldBlock &&
			(target.Block == "" || pane.Block == target.Block) {
			return true
		}
	}
	return false
}

// classify decides whether a session was resumed, and the word for the
// divider. Without a hook source it uses the saved cursor, then the age of
// the file against the process (design section 6).
func classify(source string, hasCursor bool, started, procStart time.Time) (resume bool, label string) {
	switch source {
	case "resume":
		return true, ""
	case "startup", "clear", "new", "fork", "compact", "reload":
		return false, source
	}
	if hasCursor {
		return true, ""
	}
	if !started.IsZero() && !procStart.IsZero() && started.Before(procStart) {
		return true, ""
	}
	return false, "startup"
}

func startFor(resume, hasCursor bool) TailStart {
	switch {
	case !resume:
		return TailStart{FromStart: true}
	case hasCursor:
		return TailStart{}
	}
	return TailStart{AtEnd: true, Backfill: true}
}

// AdoptVerifiedCodexStatus adopts only the original Codex conversation named by
// a fresh checked status card from the fenced replacement process.
func (r *Registry) AdoptVerifiedCodexStatus(ctx context.Context, evidence VerifiedCodexStatus) ([]Change, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	target, guarded := r.recreateTargets[evidence.ConversationID]
	if !guarded || target.Host != r.opt.Host || target.Session == "" || target.Block == "" ||
		target.Block == target.OldBlock || target.OldPID <= 0 || target.PID <= 0 || target.PID == target.OldPID ||
		target.Executable == "" || target.Verify == nil || evidence.NativeID == "" || evidence.Transcript == "" || evidence.CWD == "" {
		return nil, false, nil
	}
	r.touch(target.Block)
	thread, old, current, err := r.st.CurrentTopicConversation(ctx, target.ThreadID, evidence.ConversationID)
	if err != nil || !current || thread.Status != store.ThreadOffline || thread.ChatID != target.ChatID ||
		thread.MessageThreadID != target.MessageThreadID || old.Runtime != agents.Codex || old.NativeID != evidence.NativeID ||
		old.Transcript != evidence.Transcript || old.CWD != evidence.CWD {
		return nil, false, err
	}
	if !target.Verify(ctx) {
		return nil, false, nil
	}
	pane, found, err := r.st.PaneByBlock(ctx, target.Host, target.Block)
	if err != nil || !found || !pane.GoneAt.IsZero() || pane.Session != target.Session ||
		pane.ConversationID != 0 || pane.LastConversationID != 0 || pane.Source != "" || pane.ID == 0 {
		return nil, false, err
	}
	proc, err := r.rx.Process(ctx, target.Session, target.Block)
	runtime, isAgent := Detect(r.opt.Rules, proc.Foreground)
	if err != nil || !isAgent || runtime != agents.Codex || proc.Foreground.CWD != evidence.CWD ||
		!AgentInFront(proc, target.PID, proc.Foreground.Name) || !proc.DirectExecutable(target.PID, target.Executable) {
		return nil, false, err
	}
	header, err := r.readHeader(agents.Codex, evidence.Transcript)
	if err != nil || header.SessionID != evidence.NativeID || header.CWD != evidence.CWD {
		return nil, false, err
	}
	statuses, err := r.rx.ProgramStatus(ctx, target.Session, target.Block)
	if err != nil {
		return nil, false, err
	}
	owned, idle := 0, false
	var idleAt time.Time
	for _, status := range statuses {
		if status.Owner == nil || status.Owner.PID != target.PID {
			continue
		}
		owned++
		idle = status.State == "idle"
		idleAt = status.UpdatedAt
	}
	if owned != 1 || !idle {
		return nil, false, nil
	}
	mem := r.memFor(ctx, pane)
	if mem.hasProc && (mem.proc.pid != target.PID || mem.proc.rt != agents.Codex || mem.proc.cwd != evidence.CWD) {
		return nil, false, nil
	}
	mem.hasProc = true
	mem.proc = procIdent{pid: target.PID, name: proc.Foreground.Name, rt: agents.Codex,
		cwd: evidence.CWD, start: r.startOf(target.PID, pane.SeenAt)}
	physical := proc
	s := session{ID: evidence.NativeID, Transcript: evidence.Transcript, CWD: evidence.CWD,
		verifiedResumeStatus: true, resumeProcess: &physical}
	changes, adopted, err := r.adopt(ctx, pane, mem, agents.Codex, s, "resume", store.SourceVerifiedStatus, r.opt.Now())
	if err != nil || !adopted {
		return changes, adopted, err
	}
	pane, err = r.st.Pane(ctx, pane.ID)
	if err != nil {
		return nil, false, fmt.Errorf("registry: reload verified Codex pane: %w", err)
	}
	stateChanges, err := r.signal(ctx, pane, mem, "idle", "", "", idleAt, false, r.opt.Now())
	if err != nil {
		return nil, false, err
	}
	return append(changes, stateChanges...), true, nil
}

// adopt records that session s runs in the pane and applies the topic rules of
// design section 7. The bool is false when a recreate fence rejects the report,
// so a later report cannot hide its retry ordering. how is a verified source;
// source is the hook's source or reason ("" when unknown).
func (r *Registry) adopt(ctx context.Context, pane store.Pane, mem *paneMem, rt agents.Runtime, s session, source, how string, now time.Time) ([]Change, bool, error) {
	if s.ID == "" || s.Transcript == "" {
		return nil, false, nil
	}
	if s.Started.IsZero() && source == "" {
		if h, err := r.readHeader(rt, s.Transcript); err == nil {
			s.Started = h.StartedAt
		}
	}
	old, found, err := r.st.ConversationByNative(ctx, rt, s.ID)
	if err != nil {
		return nil, false, fmt.Errorf("registry: find conversation: %w", err)
	}
	if target, guarded := r.recreateTargets[old.ID]; found && guarded {
		if !s.verifiedResumeHook && !s.verifiedResumeStatus || s.Transcript != old.Transcript || s.CWD != old.CWD ||
			pane.Host != target.Host || pane.Session != target.Session || pane.Block == target.OldBlock ||
			mem.proc.pid <= 0 || mem.proc.pid == target.OldPID {
			return nil, false, nil
		}
		if target.Block == "" {
			// The spool can retry this hook after NewWindow identifies the block.
			return nil, false, errors.New("managed resume tab has not been confirmed yet")
		}
		if pane.Block != target.Block {
			return nil, false, nil
		}
		if target.Verify != nil && !target.Verify(ctx) {
			return nil, false, nil
		}
		if (rt == agents.Claude || rt == agents.Codex) && (s.resumeProcess == nil || !s.resumeProcess.DirectExecutable(target.PID, target.Executable)) {
			return nil, false, nil
		}
		th, _, current, err := r.st.CurrentTopicConversation(ctx, target.ThreadID, old.ID)
		if err != nil || !current || th.Status != store.ThreadOffline || th.ChatID != target.ChatID || th.MessageThreadID != target.MessageThreadID {
			return nil, false, err
		}
		h, err := r.readHeader(rt, old.Transcript)
		if err != nil || h.SessionID != old.NativeID || h.CWD != old.CWD {
			return nil, false, err
		}
	}
	if found && pane.ConversationID == old.ID {
		// Same session as before. Keep pid, name, and source current.
		if pane.PID != mem.proc.pid || pane.ProcessName != mem.proc.name || (how == store.SourceHook && pane.Source != how) {
			src := pane.Source
			if how == store.SourceHook {
				src = how
			}
			if err := r.st.SetPaneOccupant(ctx, pane.ID, old.ID, mem.proc.pid, mem.proc.name, src); err != nil {
				return nil, false, fmt.Errorf("registry: update occupant: %w", err)
			}
		}
		if !s.moved.IsZero() && s.CWD != "" && s.CWD != old.CWD { // v0.8.16 took it from the report
			old.CWD = s.CWD
			if _, err := r.st.UpsertConversation(ctx, old); err != nil {
				return nil, false, fmt.Errorf("registry: save the session's folder: %w", err)
			}
		}
		return nil, true, nil
	}
	knownConversation := found
	conv, err := r.st.UpsertConversation(ctx, store.Conversation{
		Runtime: rt, NativeID: s.ID, Transcript: s.Transcript, CWD: s.CWD, Title: s.Title, FirstSeenAt: now,
	})
	if err != nil {
		return nil, false, fmt.Errorf("registry: save conversation: %w", err)
	}
	_, hasCursor, err := r.st.Cursor(ctx, conv.Transcript)
	if err != nil {
		return nil, false, fmt.Errorf("registry: read cursor: %w", err)
	}
	prevOcc := pane.ConversationID
	prevLast := pane.LastConversationID
	oldPane, movedFrom, err := r.st.PaneByConversation(ctx, conv.ID)
	if err != nil {
		return nil, false, fmt.Errorf("registry: find pane of session: %w", err)
	}
	if err := r.st.SetPaneOccupant(ctx, pane.ID, conv.ID, mem.proc.pid, mem.proc.name, how); err != nil {
		return nil, false, fmt.Errorf("registry: set occupant: %w", err)
	}

	var out []Change
	if prevOcc != 0 {
		out = append(out, Change{Kind: SessionStopped, PaneID: pane.ID, ConversationID: prevOcc, Block: pane.Block})
	}
	if movedFrom && oldPane.ID != pane.ID {
		out = append(out, Change{Kind: SessionStopped, PaneID: oldPane.ID, ConversationID: conv.ID, Block: oldPane.Block})
		r.touch(oldPane.Block)
		if om, ok := r.panes[oldPane.ID]; ok {
			om.hasProc = false
			if err := r.clearState(ctx, oldPane.ID, om); err != nil {
				return nil, false, err
			}
		}
	}

	missing := false
	if _, err := os.Stat(conv.Transcript); err != nil && errors.Is(err, fs.ErrNotExist) {
		missing = true // the agent writes the file at the first prompt
	}
	resumeHint, label := classify(source, hasCursor, s.Started, mem.proc.start)
	startFor := func(resume, hasCursor bool) TailStart {
		if !s.moved.IsZero() && !hasCursor {
			return TailStart{FromStart: true, After: s.moved}
		}
		if missing {
			return TailStart{FromStart: true}
		}
		return startFor(resume, hasCursor)
	}
	newDivider := func(resume bool) string {
		if !s.moved.IsZero() && source != "clear" {
			return "" // the same conversation goes on
		}
		if resume {
			return fmt.Sprintf("%s · resumed", rt)
		}
		return fmt.Sprintf("%s · new session (%s)", rt, label)
	}
	var taken int64 // topic that now shows conv

	// Keep history-aware lookup here: if this resumed session used to own
	// a topic now occupied by another live session, it must not take it over.
	th, hasTopic, err := r.st.ThreadLinkByConversation(ctx, conv.ID)
	if err != nil {
		return nil, false, fmt.Errorf("registry: find topic: %w", err)
	}
	if hasTopic {
		busy := false
		if th.CurrentConversationID != conv.ID && th.Status == store.ThreadLive {
			cp, running, err := r.st.PaneByConversation(ctx, th.CurrentConversationID)
			if err != nil {
				return nil, false, fmt.Errorf("registry: find pane of topic: %w", err)
			}
			busy = running && cp.ID != pane.ID
		}
		if busy {
			out = append(out, Change{Kind: ResumeBusy, PaneID: pane.ID, ConversationID: conv.ID, ThreadID: th.ID})
		} else {
			if th.CurrentConversationID != conv.ID {
				if err := r.st.TakeOver(ctx, th.ID, conv.ID); err != nil {
					return nil, false, fmt.Errorf("registry: resume: %w", err)
				}
			}
			taken = th.ID
			out = append(out, Change{Kind: Resume, PaneID: pane.ID, ConversationID: conv.ID, ThreadID: th.ID,
				Divider: newDivider(true), Start: startFor(true, hasCursor)})
			if th.Status == store.ThreadOffline {
				changed, err := r.st.SetThreadStatusIf(ctx, th.ID, store.ThreadOffline, store.ThreadLive)
				if err != nil {
					return nil, false, fmt.Errorf("registry: topic live: %w", err)
				}
				if changed {
					out = append(out, Change{Kind: TopicLive, PaneID: pane.ID, ConversationID: conv.ID, ThreadID: th.ID})
				}
			}
		}
	} else {
		// A new session. It takes over the topic of the session that ran in
		// this pane just before, when that topic is not live elsewhere.
		prev := prevOcc
		if prev == 0 {
			prev = prevLast
		}
		var tx store.Thread
		takeOver := false
		if prev != 0 && prev != conv.ID {
			t, ok, err := r.st.ThreadByConversation(ctx, prev)
			if err != nil {
				return nil, false, fmt.Errorf("registry: find topic: %w", err)
			}
			if ok && t.CurrentConversationID == prev {
				pp, running, err := r.st.PaneByConversation(ctx, prev)
				if err != nil {
					return nil, false, fmt.Errorf("registry: find pane of topic: %w", err)
				}
				tx, takeOver = t, !running || pp.ID == pane.ID
			}
		}
		if takeOver {
			if err := r.st.TakeOver(ctx, tx.ID, conv.ID); err != nil {
				return nil, false, fmt.Errorf("registry: take over: %w", err)
			}
			taken = tx.ID
			out = append(out, Change{Kind: TakeOver, PaneID: pane.ID, ConversationID: conv.ID, ThreadID: tx.ID,
				Divider: newDivider(resumeHint), Start: startFor(resumeHint, hasCursor)})
			if tx.Status == store.ThreadOffline {
				changed, err := r.st.SetThreadStatusIf(ctx, tx.ID, store.ThreadOffline, store.ThreadLive)
				if err != nil {
					return nil, false, fmt.Errorf("registry: topic live: %w", err)
				}
				if changed {
					out = append(out, Change{Kind: TopicLive, PaneID: pane.ID, ConversationID: conv.ID, ThreadID: tx.ID})
				}
			}
		} else {
			out = append(out, Change{Kind: SessionStarted, PaneID: pane.ID, ConversationID: conv.ID, Block: pane.Block,
				Start: startFor(resumeHint, hasCursor), ProcessStartedAt: mem.proc.start, NewConversation: !knownConversation})
		}
	}

	// The session that was replaced is not running any more. Its topic goes
	// offline unless another session took it over.
	if prevOcc != 0 && prevOcc != conv.ID {
		if t, ok, err := r.st.ThreadByConversation(ctx, prevOcc); err != nil {
			return nil, false, fmt.Errorf("registry: find topic: %w", err)
		} else if ok && t.ID != taken {
			off, err := r.topicOffline(ctx, prevOcc, pane.ID, ReasonReplaced)
			if err != nil {
				return nil, false, err
			}
			out = append(out, off...)
		}
	}
	return out, true, nil
}

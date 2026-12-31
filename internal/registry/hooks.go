package registry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"rex-tg/internal/agents"
	"rex-tg/internal/rex"
	"rex-tg/internal/store"
)

type hookPayload struct {
	HookEventName    string `json:"hook_event_name"`
	EmittedMS        int64  `json:"emitted_ms"`
	SessionID        string `json:"session_id"`
	TranscriptPath   string `json:"transcript_path"`
	CWD              string `json:"cwd"`
	Source           string `json:"source"`
	NotificationType string `json:"notification_type"`
	Reason           string `json:"reason"`
	SessionFile      string `json:"session_file"`
}

// hookState maps a hook event to a state signal.
func hookState(rt agents.Runtime, event string, p hookPayload) (state, kind string, prompt, ok bool) {
	if rt == agents.Pi {
		switch event {
		case "agent_start":
			return "working", "", true, true
		case "agent_end":
			return "idle", "", false, true
		}
		return "", "", false, false
	}
	switch event {
	case "UserPromptSubmit":
		return "working", "", true, true
	case "Stop":
		return "idle", "", false, true
	case "PermissionRequest":
		return "blocked", "permission", false, true
	case "Notification":
		if p.NotificationType == "permission_prompt" {
			return "blocked", "permission", false, true
		}
	}
	return "", "", false, false
}

// Hook applies one hook report. The report is accepted only when the pane's
// foreground process belongs to the reporting runtime, which rejects reports
// from nested agents that inherit REX_BLOCK. Reports older than the pane's
// current process are ignored, and session changes are applied in time order.
func (r *Registry) Hook(ctx context.Context, rep HookReport) ([]Change, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if rep.RexBlock == "" || !rep.Runtime.Valid() {
		return nil, nil
	}
	moved, skip, err := r.backgroundReport(ctx, &rep)
	if err != nil {
		return nil, err
	}
	if skip {
		r.opt.Logger.Debug("hook ignored: a background session without a pane", "event", rep.Event)
		return nil, nil
	}
	r.touch(rep.RexBlock)
	if rep.RexSession == "" {
		session, err := r.sessionForBlock(ctx, rep.RexBlock)
		if err != nil {
			return nil, err
		}
		if session == "" {
			return nil, nil
		}
		rep.RexSession = session
	}
	now := r.opt.Now()
	at := rep.At
	if at.IsZero() {
		at = now
	}
	proc, err := r.rx.Process(ctx, rep.RexSession, rep.RexBlock)
	if rex.IsGone(err) {
		session, resolveErr := r.sessionForBlock(ctx, rep.RexBlock)
		if resolveErr != nil {
			return nil, resolveErr
		}
		if session == "" || session == rep.RexSession {
			return nil, nil
		}
		rep.RexSession = session
		proc, err = r.rx.Process(ctx, rep.RexSession, rep.RexBlock)
	}
	if err != nil {
		return nil, fmt.Errorf("registry: process of %s: %w", rep.RexBlock, err)
	}
	fg := proc.Foreground
	rt, isAgent := Detect(r.opt.Rules, fg)
	if !isAgent || rt != rep.Runtime {
		r.opt.Logger.Debug("hook rejected: foreground is not the reporting runtime",
			"runtime", rep.Runtime, "event", rep.Event, "block", rep.RexBlock, "foreground", fg.Name)
		return nil, nil
	}
	var p hookPayload
	if len(rep.Payload) > 0 {
		if err := json.Unmarshal(rep.Payload, &p); err != nil {
			return nil, fmt.Errorf("registry: hook payload: %w", err)
		}
	}
	event := rep.Event
	if event == "" {
		event = p.HookEventName
	}

	// The hook subprocess can write its spool file after a newer run starts.
	if rt == agents.Pi && p.EmittedMS > 0 {
		emitted := time.UnixMilli(p.EmittedMS)
		if emitted.After(at) {
			return nil, nil
		}
		at = emitted
	}

	pane, exists, err := r.st.PaneByBlock(ctx, r.opt.Host, rep.RexBlock)
	if err != nil {
		return nil, fmt.Errorf("registry: find pane: %w", err)
	}
	out := movedChange(pane, exists, rep.RexSession)
	if !exists || !pane.GoneAt.IsZero() || pane.Session != rep.RexSession {
		if pane, err = r.st.UpsertPane(ctx, r.opt.Host, rep.RexBlock, rep.RexSession, "", now); err != nil {
			return nil, fmt.Errorf("registry: upsert pane: %w", err)
		}
	}
	mem := r.memFor(ctx, pane)
	if mem.hasProc && (mem.proc.pid != fg.PID || mem.proc.name != fg.Name) {
		// A new process of the same runtime replaced the old one unseen.
		ch, err := r.stopOccupant(ctx, pane, mem)
		if err != nil {
			return nil, err
		}
		out = append(out, ch...)
		if pane, err = r.st.Pane(ctx, pane.ID); err != nil {
			return nil, fmt.Errorf("registry: reload pane: %w", err)
		}
	}
	if !mem.hasProc {
		fallback := time.Time{}
		if exists {
			fallback = pane.SeenAt
		}
		mem.hasProc = true
		mem.proc = procIdent{pid: fg.PID, name: fg.Name, rt: rt, cwd: fg.CWD, start: r.startOf(fg.PID, fallback)}
	}
	if at.Before(mem.proc.start) {
		r.opt.Logger.Debug("hook ignored: older than the process", "event", event, "at", at)
		return out, nil
	}

	// Settlement must not adopt another session or dismiss a blocked prompt.
	if rt == agents.Pi && event == "agent_settled" {
		if p.EmittedMS <= 0 || !at.After(mem.stateAt) || pane.ConversationID == 0 || mem.state == "blocked" || p.SessionID == "" || p.SessionFile == "" {
			return out, nil
		}
		c, err := r.st.Conversation(ctx, pane.ConversationID)
		if err != nil {
			return out, err
		}
		if c.Runtime != rt || c.NativeID != p.SessionID || c.Transcript != p.SessionFile {
			return out, nil
		}
		ch, err := r.signal(ctx, pane, mem, "idle", "", "", at, false, now)
		return append(out, ch...), err
	}

	s, source, ok := r.hookSession(ctx, rep.Runtime, event, p)
	if ok {
		// A managed resume must name its native transcript and directory in the
		// start hook itself. Header/permission-hook fallbacks and cached process
		// CWD are useful for ordinary discovery but are not adoption proof.
		startPath := ""
		switch {
		case rt == agents.Pi && event == "session_start":
			startPath = p.SessionFile
		case (rt == agents.Claude || rt == agents.Codex) && event == "SessionStart":
			startPath = p.TranscriptPath
		}
		s.moved, s.CWD = moved.Started, firstNonEmpty(moved.CWD, s.CWD)
		s.verifiedResumeHook = startPath != "" && startPath == s.Transcript && p.CWD != "" && p.CWD == fg.CWD
		if (rt == agents.Claude || rt == agents.Codex) && s.verifiedResumeHook {
			s.resumeProcess = &proc
		}
		if a, have := r.adapter(rt); have && a.IsSubagentTranscript(s.Transcript) {
			return out, nil
		}
		if !at.Before(mem.hookAt) {
			ch, adopted, err := r.adopt(ctx, pane, mem, rt, s, source, store.SourceHook, now)
			if err != nil {
				return nil, err
			}
			if adopted {
				mem.hookAt = at
			}
			out = append(out, ch...)
			if pane, err = r.st.Pane(ctx, pane.ID); err != nil {
				return nil, fmt.Errorf("registry: reload pane: %w", err)
			}
		}
	}

	if state, kind, prompt, ok := hookState(rep.Runtime, event, p); ok {
		ch, err := r.signal(ctx, pane, mem, state, kind, "", at, prompt, now)
		if err != nil {
			return nil, err
		}
		out = append(out, ch...)
	}
	return out, nil
}

// sessionForBlock finds the Rex session of a block when a hook has no usable
// REX_SESSION. The supported resolver handles current Rex directly; older
// servers and callers without it keep the exact enumeration fallback.
func (r *Registry) sessionForBlock(ctx context.Context, block string) (string, error) {
	if resolver, ok := r.rx.(interface {
		ResolveBlockSession(context.Context, string) (rex.BlockSessionResolution, error)
	}); ok {
		resolution, err := resolver.ResolveBlockSession(ctx, block)
		switch {
		case errors.Is(err, rex.ErrBlockSessionResolverUnsupported):
			// The server explicitly lacks target.resolve; enumerate exactly.
		case err != nil:
			return "", fmt.Errorf("registry: resolve session for hook block %s: %w", block, err)
		default:
			switch resolution.Status {
			case rex.BlockSessionResolved:
				if resolution.SessionID == "" {
					return "", fmt.Errorf("registry: resolve session for hook block %s: empty session ID", block)
				}
				return resolution.SessionID, nil
			case rex.BlockSessionNotFound, rex.BlockSessionAmbiguous:
				return "", nil
			default:
				return "", fmt.Errorf("registry: resolve session for hook block %s: unknown status %q", block, resolution.Status)
			}
		}
	}
	return r.sessionForBlockByScan(ctx, block)
}

// sessionForBlockByScan is the exact compatibility path for Rex servers or
// callers that do not support target.resolve.
func (r *Registry) sessionForBlockByScan(ctx context.Context, block string) (string, error) {
	pane, ok, err := r.st.PaneByBlock(ctx, r.opt.Host, block)
	if err != nil {
		return "", fmt.Errorf("registry: find pane for hook: %w", err)
	}
	if ok && pane.GoneAt.IsZero() && pane.Session != "" {
		blocks, err := r.rx.Blocks(ctx, pane.Session)
		if err == nil {
			for _, b := range blocks {
				if b.ID == block {
					return pane.Session, nil
				}
			}
		}
	}
	sessions, err := r.rx.Sessions(ctx)
	if err != nil {
		return "", fmt.Errorf("registry: list sessions for hook: %w", err)
	}
	found := ""
	for _, s := range sessions {
		blocks, err := r.rx.Blocks(ctx, s.ID)
		if err != nil {
			return "", fmt.Errorf("registry: list blocks for hook in %s: %w", s.ID, err)
		}
		for _, b := range blocks {
			if b.ID != block {
				continue
			}
			if found != "" && found != s.ID {
				return "", nil // an ambiguous block is never adopted
			}
			found = s.ID
		}
	}
	return found, nil
}

// hookSession extracts the session that a hook names. It returns false when
// the event does not identify one.
func (r *Registry) hookSession(ctx context.Context, rt agents.Runtime, event string, p hookPayload) (session, string, bool) {
	if rt == agents.Pi {
		switch event {
		case "session_start", "agent_start", "agent_end":
		default:
			return session{}, "", false
		}
		if p.SessionFile == "" {
			return session{}, "", false
		}
		s := session{ID: p.SessionID, Transcript: p.SessionFile, CWD: p.CWD}
		if s.ID == "" {
			if h, err := r.readHeader(rt, p.SessionFile); err == nil && h.SessionID != "" {
				s.ID, s.CWD, s.Title, s.Started = h.SessionID, firstNonEmpty(s.CWD, h.CWD), h.Title, h.StartedAt
			} else {
				// pi writes the file at the first prompt: use <time>_<id>.jsonl.
				name := strings.TrimSuffix(filepath.Base(p.SessionFile), ".jsonl")
				if i := strings.LastIndex(name, "_"); i >= 0 {
					name = name[i+1:]
				}
				s.ID = name
			}
			if s.ID == "" {
				return session{}, "", false
			}
		}
		source := ""
		if event == "session_start" {
			source = p.Reason
		}
		return s, source, true
	}
	if event == "SessionEnd" || p.SessionID == "" {
		return session{}, "", false
	}
	s := session{ID: p.SessionID, Transcript: p.TranscriptPath, CWD: p.CWD}
	if s.Transcript == "" {
		// PermissionRequest carries no path. Use the one we know.
		c, found, err := r.st.ConversationByNative(ctx, rt, p.SessionID)
		if err != nil || !found {
			return session{}, "", false
		}
		s.Transcript = c.Transcript
	}
	source := ""
	if event == "SessionStart" {
		source = p.Source
	}
	return s, source, true
}

// RexEvent applies one event from `rex events`.
func (r *Registry) RexEvent(ctx context.Context, ev rex.Event) ([]Change, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.touch(ev.BlockID)
	now := r.opt.Now()
	switch ev.Type {
	case rex.BlockClosed:
		pane, ok, err := r.st.PaneByBlock(ctx, r.opt.Host, ev.BlockID)
		if err != nil || !ok || !pane.GoneAt.IsZero() {
			return nil, err
		}
		return r.paneClosedOrMoved(ctx, pane, now)
	case rex.ProcessChanged:
		proc, err := r.rx.Process(ctx, ev.SessionID, ev.BlockID)
		if err != nil {
			return nil, fmt.Errorf("registry: process of %s: %w", ev.BlockID, err)
		}
		return r.syncPane(ctx, ev.SessionID, ev.BlockID, "", proc, true, now)
	case rex.ProgramStatusChanged:
		if ev.Status == nil {
			return nil, nil
		}
		var out []Change
		pane, ok, err := r.st.PaneByBlock(ctx, r.opt.Host, ev.BlockID)
		if err != nil {
			return nil, fmt.Errorf("registry: find pane: %w", err)
		}
		if !ok || !pane.GoneAt.IsZero() || !r.memFor(ctx, pane).hasProc {
			// A status can arrive before the process change.
			proc, err := r.rx.Process(ctx, ev.SessionID, ev.BlockID)
			if err != nil {
				return nil, fmt.Errorf("registry: process of %s: %w", ev.BlockID, err)
			}
			if out, err = r.syncPane(ctx, ev.SessionID, ev.BlockID, "", proc, true, now); err != nil {
				return nil, err
			}
			if pane, ok, err = r.st.PaneByBlock(ctx, r.opt.Host, ev.BlockID); err != nil || !ok {
				return out, err
			}
		}
		if ev.Status.ID != "" {
			ch, err := r.workerStatus(ctx, pane, r.memFor(ctx, pane), *ev.Status, now)
			return append(out, ch...), err
		}
		ch, err := r.applyRecord(ctx, pane, *ev.Status, ev.Received, now)
		return append(out, ch...), err
	}
	return nil, nil
}

// applyRecords merges all status records of a pane, as a scan reads them.
func (r *Registry) applyRecords(ctx context.Context, pane store.Pane, recs []rex.StatusRecord, now time.Time) ([]Change, error) {
	var out []Change
	mem := r.memFor(ctx, pane)
	var agent *rex.StatusRecord
	seen := map[string]bool{}
	for i, rec := range recs {
		seen[rec.ID] = true
		if rec.ID == "" && (agent == nil || rec.UpdatedAt.After(agent.UpdatedAt)) {
			agent = &recs[i]
		}
	}
	own := func() error {
		if agent == nil {
			return nil
		}
		ch, err := r.applyRecord(ctx, pane, *agent, time.Time{}, now)
		out = append(out, ch...)
		return err
	}
	// While a worker's prompt is open, the agent's state is only kept behind
	// it. So it is read before a prompt ends, and after a prompt is found.
	asking := mem.asking()
	if asking {
		if err := own(); err != nil {
			return out, err
		}
	}
	for id := range mem.asks {
		if !seen[id] { // the record was cleared, which ends its prompt
			recs = append(recs, rex.StatusRecord{ID: id})
		}
	}
	for _, rec := range recs {
		if rec.ID == "" {
			continue
		}
		ch, err := r.workerStatus(ctx, pane, mem, rec, now)
		if err != nil {
			return out, err
		}
		out = append(out, ch...)
	}
	if !asking {
		if err := own(); err != nil {
			return out, err
		}
	}
	return out, nil
}

func (r *Registry) applyRecord(ctx context.Context, pane store.Pane, rec rex.StatusRecord, received, now time.Time) ([]Change, error) {
	at := rec.UpdatedAt
	if at.IsZero() {
		at = received
	}
	mem := r.memFor(ctx, pane)
	if !mem.hasProc {
		return nil, nil
	}
	mem.own = rec.State
	if mem.asking() && rec.State == "blocked" {
		mem.behind, mem.behindAt = rec.State, at // the agent has a prompt of its own too
	}
	return r.signal(ctx, pane, mem, rec.State, rec.Kind, rec.Msg, at, false, now)
}

// logScanErr logs a failed call of a scan. A session or block that closed
// during the scan is normal (the next scan sees it gone), so it is a debug
// line, not a warning.
func (r *Registry) logScanErr(msg, key, id string, err error) {
	if rex.IsGone(err) {
		r.opt.Logger.Debug(msg, key, id, "err", err)
		return
	}
	r.opt.Logger.Warn(msg, key, id, "err", err)
}

// scanCalls is how many rex calls a scan runs at once.
const scanCalls = 4

// blockRead is what Rex said about one block.
type blockRead struct {
	proc      rex.Process
	procErr   error
	status    []rex.StatusRecord // read only when an agent is in front
	statusErr error
}

func (r *Registry) readBlock(ctx context.Context, session, block string) (b blockRead) {
	b.proc, b.procErr = r.rx.Process(ctx, session, block)
	if b.procErr != nil {
		return b
	}
	if _, isAgent := Detect(r.opt.Rules, b.proc.Foreground); isAgent {
		b.status, b.statusErr = r.rx.ProgramStatus(ctx, session, block)
	}
	return b
}

// sessionRead is what Rex said about one session. reads[i] is of blocks[i].
type sessionRead struct {
	blocks []rex.Block
	err    error
	reads  []blockRead
}

// readSessions reads the blocks of all sessions. It takes no lock.
func (r *Registry) readSessions(ctx context.Context, sessions []rex.Session) []sessionRead {
	out := make([]sessionRead, len(sessions))
	var wg sync.WaitGroup
	free := make(chan struct{}, scanCalls)
	run := func(f func()) {
		free <- struct{}{}
		wg.Add(1)
		go func() {
			defer func() { <-free; wg.Done() }()
			f()
		}()
	}
	for i, sess := range sessions {
		run(func() { out[i].blocks, out[i].err = r.rx.Blocks(ctx, sess.ID) })
	}
	wg.Wait()
	for i, sess := range sessions {
		if out[i].err != nil {
			continue
		}
		out[i].reads = make([]blockRead, len(out[i].blocks))
		for j, b := range out[i].blocks {
			run(func() { out[i].reads[j] = r.readBlock(ctx, sess.ID, b.ID) })
		}
	}
	wg.Wait()
	return out
}

// touch records that the registry learned something about a block while a
// scan reads Rex. The caller holds r.mu.
//
// Every method that learns about a block calls it, also when nothing changes:
// what a scan read before may be older. The scan then drops its read of that
// block and reads it again under the lock. Without a running scan, touched is
// nil and there is nothing to record.
func (r *Registry) touch(block string) {
	if r.touched != nil {
		r.touched[block] = true
	}
}

// Scan reads all Rex sessions and blocks. It finds agents that started while
// the daemon was away, retries the guess for unresolved panes, takes in the
// current Rex status of every agent, and marks panes gone that Rex no longer
// lists. When Rex cannot be read completely, no pane is marked gone.
//
// Rex is slow to read, so Scan reads it without r.mu and takes the lock only
// to apply the results. Scans run one at a time.
func (r *Registry) Scan(ctx context.Context) ([]Change, error) {
	r.scanMu.Lock()
	defer r.scanMu.Unlock()

	r.mu.Lock()
	r.touched = map[string]bool{}
	// Taken before the reads, so that they never look newer than they are.
	now := r.opt.Now()
	r.mu.Unlock()

	sessions, err := r.rx.Sessions(ctx)
	var reads []sessionRead
	if err == nil {
		reads = r.readSessions(ctx, sessions)
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	defer func() { r.touched = nil }()
	if err != nil {
		return nil, fmt.Errorf("registry: list sessions: %w", err)
	}
	var out []Change
	seen := map[string]bool{}
	complete := true
	for i, sess := range sessions {
		if err := reads[i].err; err != nil {
			complete = false
			r.logScanErr("scan: list blocks", "session", sess.ID, err)
			continue
		}
		for j, b := range reads[i].blocks {
			seen[b.ID] = true
			read, readAt := reads[i].reads[j], now
			if r.touched[b.ID] {
				read, readAt = r.readBlock(ctx, sess.ID, b.ID), r.opt.Now()
			}
			if read.procErr != nil {
				complete = false
				r.logScanErr("scan: process", "block", b.ID, read.procErr)
				continue
			}
			ch, err := r.syncPane(ctx, sess.ID, b.ID, b.Label, read.proc, false, readAt)
			if err != nil {
				return out, err
			}
			out = append(out, ch...)
			pane, ok, err := r.st.PaneByBlock(ctx, r.opt.Host, b.ID)
			if err != nil {
				return out, fmt.Errorf("registry: find pane: %w", err)
			}
			if !ok || !r.memFor(ctx, pane).hasProc {
				continue
			}
			if read.statusErr != nil {
				r.logScanErr("scan: program status", "block", b.ID, read.statusErr)
				continue
			}
			ch, err = r.applyRecords(ctx, pane, read.status, readAt)
			if err != nil {
				return out, err
			}
			out = append(out, ch...)
		}
	}
	// Resolve only after every pane is known, so that two unresolved agents
	// of one runtime in one folder see each other.
	panes, err := r.st.Panes(ctx)
	if err != nil {
		return out, fmt.Errorf("registry: list panes: %w", err)
	}
	for _, p := range panes {
		mem := r.memFor(ctx, p)
		if p.Host != r.opt.Host || !seen[p.Block] || p.ConversationID != 0 || !mem.hasProc {
			continue
		}
		ch, err := r.guess(ctx, p, mem, now)
		if err != nil {
			return out, err
		}
		out = append(out, ch...)
	}
	if !complete {
		return out, nil
	}
	panes, err = r.st.Panes(ctx)
	if err != nil {
		return out, fmt.Errorf("registry: list panes: %w", err)
	}
	for _, p := range panes {
		if p.Host != r.opt.Host || seen[p.Block] {
			continue
		}
		// A tab that moved while the sessions were read can be in none of
		// the lists, and so can a pane that appeared after them.
		// paneClosedOrMoved asks Rex again before it marks a pane gone.
		ch, err := r.paneClosedOrMoved(ctx, p, now)
		if err != nil {
			r.logScanErr("scan: find pane", "block", p.Block, err)
			continue
		}
		out = append(out, ch...)
	}
	return out, nil
}

// Package registry owns panes, sessions, and agent state (design sections
// 4.4, 6, and 7).
//
// It reads Rex through the RexAPI interface and writes pane, conversation,
// and topic-status rows through *store.Store. It never talks to Telegram.
// Every method returns Change values that the daemon acts on: post dividers
// and notices, start or stop tailers.
package registry

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"rex-tg/internal/agents"
	"rex-tg/internal/agents/claude"
	"rex-tg/internal/agents/codex"
	"rex-tg/internal/agents/pi"
	"rex-tg/internal/rex"
	"rex-tg/internal/store"
)

// RexAPI is the part of the Rex CLI wrapper that the registry uses.
type RexAPI interface {
	Sessions(ctx context.Context) ([]rex.Session, error)
	Blocks(ctx context.Context, session string) ([]rex.Block, error)
	Process(ctx context.Context, session, block string) (rex.Process, error)
	ProgramStatus(ctx context.Context, session, block string) ([]rex.StatusRecord, error)
}

// Signal is a state signal from a transcript tailer. State is working, idle,
// done, blocked, or error. Kind is the blocked kind (permission, question,
// auth), or "prompt" with State working for a prompt line: a prompt always
// means working, even after a stale done. Kind PromptGone with State working
// says that the screen of a blocked pane shows no prompt any more.
type Signal struct {
	State, Kind string
	At          time.Time
}

// PromptGone is the Kind of a Signal for a prompt that left the screen.
const PromptGone = "prompt-gone"

// AgentView is one row of /agents.
type AgentView struct {
	Pane         store.Pane
	Runtime      agents.Runtime
	Conversation *store.Conversation
	Resolution   string // hook, scan, guess, unresolved
	Thread       *store.Thread
	Subtitle     string // a safe Rex window, terminal, or pane label for display

	// The daemon adds these for its lists.
	Place    Place
	Title    string // the title that the agent shows in its terminal, when the session has none
	UserName string // the name that the user gave with /rename
}

// Place is where Rex shows a pane. A position counts from 1; 0 is unknown.
type Place struct {
	Session    string // the session's name, or ""
	Window     string // the tab's ID
	Tab        string // the tab's name, or ""
	SessionPos int
	TabPos     int
	PanePos    int // in the tab
}

// ChangeKind names what happened.
type ChangeKind string

// Change kinds.
const (
	SessionStarted ChangeKind = "session_started" // a resolved session now runs in a pane
	SessionStopped ChangeKind = "session_stopped" // the session left the pane (stop its tailer)
	TakeOver       ChangeKind = "take_over"       // a new session took over a topic
	Resume         ChangeKind = "resume"          // a session of a topic runs again
	ResumeBusy     ChangeKind = "resume_busy"     // resumed while its topic is live elsewhere
	TopicOffline   ChangeKind = "topic_offline"
	TopicLive      ChangeKind = "topic_live"
	StateChanged   ChangeKind = "state_changed" // State "blocked" means a prompt is open
	PaneGone       ChangeKind = "pane_gone"     // ConversationID is the session that ran there, if any
	PaneMoved      ChangeKind = "pane_moved"    // the pane's tab moved to another Rex session; its agent runs on
)

// TailStart tells where the tailer of a session starts. All false means the
// saved cursor.
//
// After, with FromStart, leaves out events up to that time: the transcript
// begins with a copy of lines that the topic already has.
type TailStart struct {
	FromStart, AtEnd, Backfill bool
	After                      time.Time
}

// Change is one thing the daemon should act on.
type Change struct {
	Kind                             ChangeKind
	PaneID, ConversationID, ThreadID int64
	Block                            string
	State, StateKind, Msg            string // StateChanged
	Divider                          string // TakeOver, Resume
	Start                            TailStart
	ProcessStartedAt                 time.Time // SessionStarted: process start used to avoid auto-opening old sessions on restart
	NewConversation                  bool      // SessionStarted: this conversation was first registered now
	Reason                           string    // TopicOffline: why the session stopped (Reason* constants)
	FromSession, ToSession           string    // PaneMoved: Rex session IDs
}

// Why a topic went offline (Change.Reason).
const (
	ReasonPaneClosed  = "pane closed"  // the Rex pane was closed
	ReasonAgentExited = "agent exited" // the agent process left; the pane is still open
	ReasonReplaced    = "replaced"     // another session took the pane
)

// Options configure a Registry.
type Options struct {
	Host     string // Rex host ID stored with panes; default "local"
	Home     string // the user's home folder, for transcript lookups
	Rules    Rules
	Adapters map[agents.Runtime]agents.Adapter // default: the three real adapters
	Now      func() time.Time                  // default time.Now
	Logger   *slog.Logger                      // default: discard
	// ProcStart returns the start time of a process. Default: `ps -o lstart= -p <pid>`.
	// When it fails, the time the registry first saw the process is used.
	ProcStart func(pid int) (time.Time, error)
	// ParentPID returns the parent of a process. Default: `ps -o ppid= -p <pid>`.
	ParentPID func(pid int) (int, error)
	// BusyAfterTyping is how long MarkTyped keeps a pane busy. Default 15 s.
	BusyAfterTyping time.Duration
}

type procIdent struct {
	pid   int
	name  string
	rt    agents.Runtime
	cwd   string
	start time.Time
}

type paneMem struct {
	hasProc     bool
	proc        procIdent
	hookAt      time.Time // newest session-bearing hook applied
	state, kind string
	stateAt     time.Time
	lastWorking time.Time
	lastIdle    time.Time

	// A worker's permission prompt blocks the pane whatever the agent itself
	// reports meanwhile. behind is what the agent last reported.
	asks     map[string]workerAsk // by status record ID
	behind   string
	behindAt time.Time
	own      string // the state in the agent's own status record
	before   string // the state before the pane was blocked
}

type workerAsk struct {
	at   time.Time
	over bool // the screen shows no prompt any more, but the record is still there
}

// asking tells whether a worker's permission prompt is open.
func (m *paneMem) asking() bool {
	for _, a := range m.asks {
		if !a.over {
			return true
		}
	}
	return false
}

// Registry is the pane and session registry. It is safe for concurrent use;
// calls run one at a time, but Scan reads Rex without the lock.
type Registry struct {
	st  *store.Store
	rx  RexAPI
	opt Options

	scanMu          sync.Mutex // one scan at a time; taken before mu
	mu              sync.Mutex
	touched         map[string]bool // by block ID, while a scan reads Rex (see touch)
	panes           map[int64]*paneMem
	recreateTargets map[int64]RecreateResumeTarget
}

// New returns a Registry.
func New(st *store.Store, rx RexAPI, opt Options) *Registry {
	if opt.Host == "" {
		opt.Host = "local"
	}
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.Logger == nil {
		opt.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if opt.ProcStart == nil {
		opt.ProcStart = psStart
	}
	if opt.ParentPID == nil {
		opt.ParentPID = psParent
	}
	if opt.BusyAfterTyping <= 0 {
		opt.BusyAfterTyping = 15 * time.Second
	}
	if opt.Adapters == nil {
		opt.Adapters = map[agents.Runtime]agents.Adapter{
			agents.Pi: pi.New(), agents.Claude: claude.New(), agents.Codex: codex.New(),
		}
	}
	return &Registry{st: st, rx: rx, opt: opt, panes: map[int64]*paneMem{}}
}

// psStart runs `ps -o lstart= -p <pid>` and parses the answer.
func psStart(pid int) (time.Time, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ps", "-o", "lstart=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return time.Time{}, fmt.Errorf("registry: ps for pid %d: %w", pid, err)
	}
	return parsePSStart(string(out))
}

func parsePSStart(s string) (time.Time, error) {
	f := strings.Fields(s)
	if len(f) != 5 {
		return time.Time{}, fmt.Errorf("registry: unexpected ps lstart %q", strings.TrimSpace(s))
	}
	t, err := time.ParseInLocation("Mon Jan 2 15:04:05 2006", strings.Join(f, " "), time.Local)
	if err != nil {
		return time.Time{}, fmt.Errorf("registry: parse ps lstart %q: %w", strings.TrimSpace(s), err)
	}
	return t, nil
}

// memFor returns the in-memory record of a pane, filling it from the row the
// first time (after a restart).
func (r *Registry) memFor(ctx context.Context, p store.Pane) *paneMem {
	if m, ok := r.panes[p.ID]; ok {
		return m
	}
	m := &paneMem{state: p.State, kind: p.StateKind, stateAt: p.StateAt}
	switch p.State {
	case "working":
		m.lastWorking = p.StateAt
	case "idle", "done":
		m.lastIdle = p.StateAt
	}
	if p.ConversationID != 0 && p.PID != 0 {
		m.hasProc = true
		m.proc = procIdent{pid: p.PID, name: p.ProcessName}
		if c, err := r.st.Conversation(ctx, p.ConversationID); err == nil {
			m.proc.rt, m.proc.cwd = c.Runtime, c.CWD
		}
		m.proc.start = r.startOf(p.PID, p.SeenAt)
	}
	r.panes[p.ID] = m
	return m
}

func (r *Registry) startOf(pid int, fallback time.Time) time.Time {
	if t, err := r.opt.ProcStart(pid); err == nil && !t.IsZero() {
		return t
	}
	return fallback
}

func (r *Registry) adapter(rt agents.Runtime) (agents.Adapter, bool) {
	a, ok := r.opt.Adapters[rt]
	return a, ok && a != nil
}

// RecreateResumeTarget fences hook adoption during a managed resume. An
// empty Block means Rex has not yet identified the replacement pane.
type RecreateResumeTarget struct {
	Host, Session, Block, OldBlock    string
	OldPID                            int
	ThreadID, ChatID, MessageThreadID int64
	PID                               int                        // pinned direct child for managed Claude and Codex
	Executable                        string                     // exact executable path for that child
	Verify                            func(context.Context) bool // rechecks managed physical proof before adoption
}

// VerifiedCodexStatus carries identity printed by one checked native /status
// command; the registry still rechecks the fenced topic and physical process.
type VerifiedCodexStatus struct {
	ConversationID int64
	NativeID       string
	Transcript     string
	CWD            string
}

func (r *Registry) RequireRecreateResumeTarget(convID int64, target RecreateResumeTarget) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.recreateTargets == nil {
		r.recreateTargets = make(map[int64]RecreateResumeTarget)
	}
	r.recreateTargets[convID] = target
}

func (r *Registry) ClearRecreateResumeTarget(convID int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.recreateTargets, convID)
}

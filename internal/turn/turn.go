// Package turn tracks one topic's agent turn and renders the live progress
// message and the end-of-turn summary (design sections 4.2, 4.4, 8.1-8.5).
//
// The package is pure. Every method takes the current time, nothing starts a
// goroutine or timer, and Tick drives everything that depends on time. The
// caller carries out the returned Actions in order.
package turn

import (
	"strings"
	"time"

	"rex-tg/internal/agents"
)

// State is the state of an agent pane, as the registry merges it (design 4.4).
type State string

// Pane states.
const (
	StateIdle    State = "idle"
	StateWorking State = "working"
	StateDone    State = "done"
	StateBlocked State = "blocked"
	StateError   State = "error"
	StateStopped State = "stopped" // the agent process went away
)

// Settings are the per-topic display settings.
type Settings struct {
	Mode           string // progress (default), block, or final
	Verbose        string // off (default), on, or full
	Reasoning      bool
	ShowMacPrompts bool
	// MacNotice holds turns that start on the Mac: instead of the prompt,
	// progress, and answer, the topic gets one static notice with the latest
	// Mac prompt. A message from Telegram ends the hold. ShowMacPrompts counts
	// only when MacNotice is off.
	MacNotice bool
}

// Config holds timing and size limits. Zero fields take their defaults.
type Config struct {
	ProgressDelay time.Duration // default 5s
	// SummaryAfter keeps the summary of a turn that ended with its answer
	// only when the turn took this long or longer; a shorter one deletes
	// its progress message and leaves just the answer. An error, a stop,
	// or an interrupted turn always keeps its summary. Zero keeps all.
	SummaryAfter time.Duration
	AnswerGrace  time.Duration // default 5s
	// StoppedGrace is the wait for the last lines of an agent that stopped.
	// Its lines were written before it exited, so they are read by the time
	// the stop is seen; a short wait is enough. Default 2s.
	StoppedGrace time.Duration
	Redact       func(string) string
}

func (c Config) withDefaults() Config {
	if c.ProgressDelay <= 0 {
		c.ProgressDelay = 5 * time.Second
	}
	if c.AnswerGrace <= 0 {
		c.AnswerGrace = 5 * time.Second
	}
	if c.StoppedGrace <= 0 {
		c.StoppedGrace = 2 * time.Second
	}
	if c.Redact == nil {
		c.Redact = func(s string) string { return s }
	}
	return c
}

// Action is an instruction for the caller. The concrete types are Post,
// ShowProgress, NormalizeProgress, FinishProgress, RemoveProgress, MacNotice,
// MacBack, and HeldAnswer.
type Action interface{ isAction() }

// Post asks the caller to send a new message. Key is the key of the event that
// caused it, so the outbox can drop duplicates. Kind is answer, block, tool,
// output, prompt, or reasoning. HTML overrides Markdown when set.
type Post struct {
	Key      string
	Kind     string
	Markdown string
	HTML     string
	Silent   bool
}

// ShowProgress asks for a new, silent progress message.
type ShowProgress struct{ HTML string }

// NormalizeProgress edits a rich progress message restored from an older
// version into the static working status. Restore emits it once per recovery;
// a later restart may repeat this idempotent edit. New turns never emit it.
type NormalizeProgress struct{ HTML string }

// FinishProgress asks to edit the progress message into the summary. It can
// come twice for one turn when a late answer corrects the summary.
type FinishProgress struct{ HTML string }

// RemoveProgress asks to delete the progress message: a short turn that
// ended with its answer leaves no summary (Config.SummaryAfter).
type RemoveProgress struct{}

// MacNotice asks to show that the session is in use on the Mac. The caller
// posts one notice, silently, and updates its prompt when it changes until a
// MacBack.
type MacNotice struct{ HTML string }

// MacBack says that a message from Telegram ended the hold. The caller stops
// editing the notice; the next MacNotice posts a new one.
type MacBack struct{}

// HeldAnswer is the answer of a held turn. It is not posted; the caller keeps
// the newest one, so that the notice can offer it.
type HeldAnswer struct {
	Key      string
	Markdown string
}

func (Post) isAction()              {}
func (ShowProgress) isAction()      {}
func (NormalizeProgress) isAction() {}
func (FinishProgress) isAction()    {}
func (RemoveProgress) isAction()    {}
func (MacNotice) isAction()         {}
func (MacBack) isAction()           {}
func (HeldAnswer) isAction()        {}

type phase string

const (
	phNone   phase = ""
	phActive phase = "active"
	phEnding phase = "ending" // idle/done/error seen, waiting out AnswerGrace
	phEnded  phase = "ended"  // finished; kept so a late answer can correct the summary
)

const (
	callRunning = 0
	callOK      = 1
	callFailed  = 2
)

type call struct {
	id, name string
	kind     agents.ToolKind
	label    string
	status   int
}

// Tracker follows one topic's turns. It is not safe for concurrent use.
type Tracker struct {
	cfg    Config
	set    Settings
	remote bool // TerminalPrompt, for the next event

	ph      phase
	start   time.Time
	endedAt time.Time
	graceAt time.Time
	endKind string // idle, done, error (State), final, error (answer)

	calls []call

	commentary        string // latest commentary text
	commentaryKey     string
	commentaryPending bool // commentary came after the last tool call and is not posted
	commentarySeen    bool
	answered          bool
	errText           string

	shown             bool
	removed           bool   // the turn's progress message was deleted (SummaryAfter)
	finishHeld        bool   // legacy snapshot: flush this summary on the next tick
	normalizeProgress bool   // an older active snapshot has a rich progress message
	lastHTML          string // last HTML recorded for the progress message

	// The hold of turns that start on the Mac (Settings.MacNotice). onMac,
	// macPrompt, and macNote last across turns; quiet belongs to one
	// turn.
	onMac     bool   // the last prompt that a person typed came from the Mac
	macPrompt string // that prompt, redacted and cut
	macNote   string // the last notice HTML asked for
	quiet     bool   // this turn is held: nothing of it is posted

	replyPosted         bool // text already queued for this turn; do not add a late Working
	awaitingPromptReply bool // a steered Telegram prompt needs a separate reply message
}

// New returns a Tracker with no turn in progress.
func New(cfg Config, s Settings) *Tracker {
	return &Tracker{cfg: cfg.withDefaults(), set: s}
}

// OnMac reports whether the session is in use on the Mac: a hold of Mac
// turns runs (Settings.MacNotice).
func (t *Tracker) OnMac() bool { return t.onMac && t.set.MacNotice }

// Running tells whether a turn is running: a prompt now joins it.
func (t *Tracker) Running() bool { return t.ph == phActive }

// Streaming tells whether a draft of the agent's text belongs to the topic
// now (design section 8.1a): a turn runs, it is shown on Telegram (not held
// for the Mac), its answer is not out yet, no steered reply is pending, and the
// mode is not final (answers only). text is the agent's latest commentary,
// redacted; it is "" in block mode, where each block is posted as a message.
func (t *Tracker) Streaming() (text string, ok bool) {
	if (t.ph != phActive && t.ph != phEnding) || t.quiet || t.answered || t.awaitingPromptReply || t.set.Mode == "final" {
		return "", false
	}
	if t.set.Mode == "block" {
		return "", true
	}
	return t.cfg.Redact(t.commentary), true
}

// MacNoticeHTML is the last notice of the Mac hold that the tracker asked
// for, or "" (it is part of the Snapshot, so it survives a restart).
func (t *Tracker) MacNoticeHTML() string { return t.macNote }

// SetSettings changes the display settings. They apply from the next event.
func (t *Tracker) SetSettings(s Settings) {
	t.set = s
	t.dropHoldIfOff()
}

// dropHoldIfOff ends a Mac hold when MacNotice is off, so a turn held before
// the setting changed (a restart with a new config) still shows its answer.
func (t *Tracker) dropHoldIfOff() {
	if !t.set.MacNotice {
		t.onMac, t.quiet, t.macNote = false, false, ""
	}
}

func (t *Tracker) progressMode() bool {
	return t.set.Mode == "" || t.set.Mode == "progress"
}

func (t *Tracker) startTurn(now time.Time) {
	*t = Tracker{cfg: t.cfg, set: t.set, ph: phActive, start: now,
		onMac: t.onMac, macPrompt: t.macPrompt, macNote: t.macNote,
		quiet: t.onMac && t.set.MacNotice}
}

// post appends a Post. A held turn posts nothing.
func (t *Tracker) post(out []Action, p Post) []Action {
	if t.quiet {
		return out
	}
	if (p.Kind == "answer" || p.Kind == "block") && strings.TrimSpace(p.Markdown) != "" {
		t.replyPosted = true
	}
	return append(out, p)
}

// SteeredPrompt marks a Telegram prompt delivered while this turn was working.
// Its first non-final assistant text is posted separately from progress.
func (t *Tracker) SteeredPrompt() {
	if t.ph != phActive || !t.progressMode() {
		return
	}
	t.awaitingPromptReply = true
	t.commentary, t.commentaryKey, t.commentaryPending = "", "", false
}

// ToTelegram ends a hold as a message from Telegram does, without a prompt
// (/last): a turn that still runs is shown.
func (t *Tracker) ToTelegram() []Action {
	if !t.onMac && !t.quiet {
		return nil
	}
	t.onMac, t.quiet, t.macNote = false, false, ""
	return []Action{MacBack{}}
}

// TerminalPrompt says that the prompt of the next event was typed in the Mini
// App's Terminal. The user is not at the Mac then: the topic shows the prompt
// and the answer, and holds nothing.
func (t *Tracker) TerminalPrompt() { t.remote = true }

// Event feeds one transcript event. echo is true for a prompt that came from
// Telegram.
func (t *Tracker) Event(ev agents.Event, echo bool, now time.Time) []Action {
	remote := t.remote && !echo && !ev.Auto
	t.remote = false
	var out []Action
	r := t.cfg.Redact
	switch ev.Kind {
	case agents.UserPrompt:
		if t.ph == phEnding {
			out = t.finalize(out, now)
		}
		mac := !echo && !ev.Auto && !remote // typed on the Mac
		hold := mac && t.set.MacNotice
		if (echo || remote) && t.onMac {
			t.onMac, t.macNote = false, ""
			out = append(out, MacBack{})
		}
		if hold {
			t.onMac, t.macPrompt = true, truncate(strings.TrimSpace(r(ev.Text)), maxMacPrompt)
		}
		if t.ph != phActive {
			out = t.flushHeld(out, now)
			t.startTurn(now)
		}
		if echo || remote {
			t.quiet = false // the rest of this turn is shown
		}
		if hold { // also a turn that Telegram saw so far: the newest prompt decides
			t.quiet, t.awaitingPromptReply = true, false
			if t.shown {
				t.shown, t.lastHTML = false, ""
				out = append(out, RemoveProgress{})
			}
		}
		switch {
		case hold:
			out = t.macNotice(out)
		case remote:
			out = t.post(out, Post{Key: ev.Key, Kind: "prompt", Markdown: userPrompt("🖥 You (in the Terminal):", r(ev.Text)), Silent: true})
		case mac && t.set.ShowMacPrompts:
			out = t.post(out, Post{Key: ev.Key, Kind: "prompt", Markdown: macPrompt(r(ev.Text))})
		}

	case agents.ToolCall:
		if ev.Tool == nil {
			return nil
		}
		out = t.beginIfNeeded(out, now)
		t.calls = append(t.calls, call{id: ev.Tool.CallID, name: ev.Tool.Name, kind: ev.Tool.Kind, label: ev.Tool.Label})
		t.commentaryPending = false
		if t.set.Verbose == "on" || t.set.Verbose == "full" {
			out = t.post(out, Post{Key: ev.Key, Kind: "tool", Markdown: "🔧 " + toolText(r, ev.Tool.Name, ev.Tool.Label), Silent: true})
		}

	case agents.ToolResult:
		if ev.Tool == nil {
			return nil
		}
		name := ev.Tool.Name
		for i := len(t.calls) - 1; i >= 0; i-- {
			if t.calls[i].id != "" && t.calls[i].id == ev.Tool.CallID {
				if t.ph == phActive || t.ph == phEnding {
					t.calls[i].status = callOK
					if !ev.Tool.OK {
						t.calls[i].status = callFailed
					}
				}
				if name == "" {
					name = t.calls[i].name
				}
				break
			}
		}
		if t.set.Verbose == "full" {
			if o := strings.TrimSpace(r(ev.Tool.Output)); o != "" {
				if name == "" {
					name = "Tool"
				}
				out = t.post(out, Post{Key: ev.Key, Kind: "output", Silent: true,
					HTML: "<b>" + escape(r(name)) + "</b> output:\n<blockquote expandable>" + escape(o) + "</blockquote>"})
			}
		}

	case agents.Thinking:
		out = t.beginIfNeeded(out, now)
		if t.set.Reasoning {
			if md := italic(r(ev.Text)); md != "" {
				out = t.post(out, Post{Key: ev.Key, Kind: "reasoning", Markdown: md, Silent: true})
			}
		}

	case agents.AssistantText:
		switch ev.Phase {
		case agents.Final, agents.Error:
			out = t.answer(out, ev, now)
		default:
			out = t.beginIfNeeded(out, now)
			if t.awaitingPromptReply && t.progressMode() && strings.TrimSpace(ev.Text) != "" {
				t.awaitingPromptReply = false
				t.commentary, t.commentaryKey, t.commentaryPending = "", "", false
				t.commentarySeen = true
				out = t.post(out, Post{Key: ev.Key, Kind: "answer", Markdown: r(ev.Text)})
				break
			}
			if !t.progressMode() {
				t.awaitingPromptReply = false
			}
			t.commentary = ev.Text
			t.commentaryKey = ev.Key
			t.commentaryPending = true
			t.commentarySeen = true
			if t.set.Mode == "block" {
				out = t.post(out, Post{Key: ev.Key, Kind: "block", Markdown: r(ev.Text)})
			}
		}

	case agents.TurnEnd:
		if t.ph == phActive {
			t.toEnding(string(StateDone), now)
		}
	}
	return out
}

// beginIfNeeded starts a new turn when none is running. During the grace
// period the event only adds to the ended turn.
func (t *Tracker) beginIfNeeded(out []Action, now time.Time) []Action {
	if t.ph == phNone || t.ph == phEnded {
		out = t.flushHeld(out, now)
		t.startTurn(now)
	}
	return out
}

// flushHeld emits a held FinishProgress, so the old progress message is closed
// before a new turn starts.
func (t *Tracker) flushHeld(out []Action, now time.Time) []Action {
	if t.finishHeld {
		return t.emitFinish(out)
	}
	return out
}

// answer handles a Final or Error-phase text.
func (t *Tracker) answer(out []Action, ev agents.Event, now time.Time) []Action {
	t.awaitingPromptReply = false
	isErr := ev.Phase == agents.Error
	text := t.cfg.Redact(ev.Text)
	held := t.held()
	if strings.TrimSpace(text) != "" {
		if held {
			out = append(out, HeldAnswer{Key: ev.Key, Markdown: text})
		} else {
			out = append(out, Post{Key: ev.Key, Kind: "answer", Markdown: text})
		}
	}
	kind := "final"
	if isErr {
		kind = "error"
		t.errText = text
	}
	switch t.ph {
	case phNone:
		// A lone answer: no turn to finish.
		return out
	case phActive, phEnding:
		t.ph = phEnded
		t.endedAt = now
		t.endKind = kind
		t.answered = true
		if t.shown {
			out = t.finish(out)
		}
	case phEnded:
		t.answered = true
		if kind == "final" && t.endKind == "error" && t.errText != "" {
			kind = "error" // keep the error summary
		}
		t.endKind = kind
		if t.shown {
			out = t.finishIfChanged(out)
		}
	}
	if t.quiet || t.OnMac() {
		out = t.macNotice(out)
	}
	return out
}

// held reports whether an answer now belongs to a held turn: the turn is
// held, or no turn runs while the session is in use on the Mac.
func (t *Tracker) held() bool {
	return t.quiet || (t.ph == phNone && t.onMac && t.set.MacNotice)
}

// macNotice updates the Mac hold notice only when its content changes.
func (t *Tracker) macNotice(out []Action) []Action {
	h := macNoticeHTML(t.macPrompt)
	// A failure needs attention even when the last prompt did not change.
	switch t.endKind {
	case "error":
		h += "\n⚠️ ended with an error"
	case string(StateStopped):
		h += "\n🔴 agent stopped"
	}
	if h == t.macNote {
		return out
	}
	t.macNote = h
	return append(out, MacNotice{HTML: h})
}

func (t *Tracker) toEnding(kind string, now time.Time) {
	t.ph = phEnding
	t.endKind = kind
	t.endedAt = now
	t.graceAt = now.Add(t.cfg.AnswerGrace)
}

// finalize ends a turn that waited out its grace period.
func (t *Tracker) finalize(out []Action, now time.Time) []Action {
	if t.ph != phEnding {
		return out
	}
	if t.progressMode() && !t.answered && t.commentaryPending && strings.TrimSpace(t.commentary) != "" {
		md := t.cfg.Redact(t.commentary)
		if t.quiet {
			out = append(out, HeldAnswer{Key: t.commentaryKey, Markdown: md})
		} else {
			out = append(out, Post{Key: t.commentaryKey, Kind: "answer", Markdown: md})
		}
		t.answered = true
		t.commentaryPending = false
	}
	t.ph = phEnded
	t.awaitingPromptReply = false
	if t.shown {
		out = t.finish(out)
	}
	if t.quiet || t.OnMac() {
		out = t.macNotice(out)
	}
	return out
}

// finish emits the final summary immediately.
func (t *Tracker) finish(out []Action) []Action { return t.emitFinish(out) }

func (t *Tracker) emitFinish(out []Action) []Action {
	if t.shortWithAnswer() {
		t.lastHTML, t.finishHeld, t.removed = "", false, true
		return append(out, RemoveProgress{})
	}
	h := t.summaryHTML()
	t.lastHTML, t.finishHeld = h, false
	return append(out, FinishProgress{HTML: h})
}

// shortWithAnswer tells a turn that ended with its answer in less than
// SummaryAfter: its summary would only fill the topic.
func (t *Tracker) shortWithAnswer() bool {
	if t.cfg.SummaryAfter <= 0 || !t.answered {
		return false
	}
	switch t.endKind {
	case "error", string(StateStopped):
		return false
	}
	return t.endedAt.Sub(t.start) < t.cfg.SummaryAfter
}

func (t *Tracker) finishIfChanged(out []Action) []Action {
	if t.removed {
		return out // the progress message is gone; the answer stands alone
	}
	if t.finishHeld {
		return out // the held finish is rendered when it is emitted
	}
	if h := t.summaryHTML(); h != t.lastHTML {
		return t.finish(out)
	}
	return out
}

// State feeds a pane state from the registry.
func (t *Tracker) State(st State, now time.Time) []Action {
	var out []Action
	switch st {
	case StateWorking, StateBlocked:
		switch t.ph {
		case phEnding:
			t.ph = phActive
			t.endKind = ""
		case phActive:
		default:
			out = t.flushHeld(out, now)
			t.startTurn(now)
		}
	case StateIdle, StateDone, StateError, StateStopped:
		if t.ph != phActive {
			return nil
		}
		t.toEnding(string(st), now)
		if st == StateStopped && t.cfg.StoppedGrace < t.cfg.AnswerGrace {
			t.graceAt = now.Add(t.cfg.StoppedGrace)
		}
	}
	return out
}

// Tick advances the progress message and the end of a grace period.
func (t *Tracker) Tick(now time.Time) []Action {
	var out []Action
	if t.ph == phActive && t.normalizeProgress {
		t.normalizeProgress = false
		return []Action{NormalizeProgress{HTML: t.progressHTML()}}
	}
	switch t.ph {
	case phEnding:
		if !now.Before(t.graceAt) {
			out = t.finalize(out, now)
		}
		return out
	case phEnded:
		if t.finishHeld { // flush a held summary from an older snapshot
			out = t.emitFinish(out)
		}
		return out
	case phActive:
	default:
		return nil
	}
	if t.quiet || !t.progressMode() {
		return nil
	}
	if !t.shown {
		if !t.replyPosted && now.Sub(t.start) >= t.cfg.ProgressDelay {
			h := t.progressHTML()
			t.shown, t.lastHTML = true, h
			out = append(out, ShowProgress{HTML: h})
		}
		return out
	}
	return out
}

// Progress returns the text of the running turn's progress message, and whether
// that message is meant to be shown now.
func (t *Tracker) Progress() (html string, shown bool) {
	return t.progressHTML(), t.ph == phActive && t.shown && !t.quiet && t.progressMode()
}

// ProgressGone tells the tracker that the progress message was deleted outside
// rex-tg. The next Tick of a running turn shows a new one; a finished turn is
// not finished again.
func (t *Tracker) ProgressGone() {
	t.shown = false
	t.finishHeld = false
}

// SnapshotCall is one tool call in a Snapshot.
type SnapshotCall struct {
	ID     string          `json:"id,omitempty"`
	Name   string          `json:"name"`
	Kind   agents.ToolKind `json:"kind,omitempty"`
	Label  string          `json:"label,omitempty"`
	Status int             `json:"status"` // 0 running, 1 ok, 2 failed
}

// Snapshot is everything needed to continue a turn after a restart. It is
// JSON-serializable.
type Snapshot struct {
	Phase               string         `json:"phase"` // "", active, ending, ended
	Start               time.Time      `json:"start"`
	EndedAt             time.Time      `json:"ended_at"`
	GraceAt             time.Time      `json:"grace_at"`
	EndKind             string         `json:"end_kind,omitempty"`
	Calls               []SnapshotCall `json:"calls,omitempty"`
	Commentary          string         `json:"commentary,omitempty"`
	CommentaryKey       string         `json:"commentary_key,omitempty"`
	CommentaryPending   bool           `json:"commentary_pending,omitempty"`
	CommentarySeen      bool           `json:"commentary_seen,omitempty"`
	Answered            bool           `json:"answered,omitempty"`
	ReplyPosted         bool           `json:"reply_posted,omitempty"`
	ErrText             string         `json:"err_text,omitempty"`
	Shown               bool           `json:"shown,omitempty"`
	FinishHeld          bool           `json:"finish_held,omitempty"`
	LastHTML            string         `json:"last_html,omitempty"`
	OnMac               bool           `json:"on_mac,omitempty"`
	MacPrompt           string         `json:"mac_prompt,omitempty"`
	MacNote             string         `json:"mac_note,omitempty"`
	Quiet               bool           `json:"quiet,omitempty"`
	AwaitingPromptReply bool           `json:"awaiting_prompt_reply,omitempty"`
}

// Active reports whether the snapshot holds a turn that has not ended.
func (s Snapshot) Active() bool { return s.Phase == string(phActive) || s.Phase == string(phEnding) }

// Snapshot captures the tracker's state.
func (t *Tracker) Snapshot() Snapshot {
	s := Snapshot{
		Phase: string(t.ph), Start: t.start, EndedAt: t.endedAt, GraceAt: t.graceAt, EndKind: t.endKind,
		Commentary: t.commentary, CommentaryKey: t.commentaryKey,
		CommentaryPending: t.commentaryPending, CommentarySeen: t.commentarySeen,
		Answered: t.answered, ReplyPosted: t.replyPosted, ErrText: t.errText,
		Shown: t.shown, FinishHeld: t.finishHeld, LastHTML: t.lastHTML,
		OnMac: t.onMac, MacPrompt: t.macPrompt, MacNote: t.macNote, Quiet: t.quiet,
		AwaitingPromptReply: t.awaitingPromptReply,
	}
	for _, c := range t.calls {
		s.Calls = append(s.Calls, SnapshotCall{ID: c.id, Name: c.name, Kind: c.kind, Label: c.label, Status: c.status})
	}
	return s
}

// Restore rebuilds a Tracker from a Snapshot.
func Restore(cfg Config, s Settings, snap Snapshot) *Tracker {
	t := New(cfg, s)
	t.ph = phase(snap.Phase)
	t.start, t.endedAt, t.graceAt, t.endKind = snap.Start, snap.EndedAt, snap.GraceAt, snap.EndKind
	t.commentary, t.commentaryKey = snap.Commentary, snap.CommentaryKey
	t.commentaryPending, t.commentarySeen = snap.CommentaryPending, snap.CommentarySeen
	t.answered, t.errText = snap.Answered, snap.ErrText
	t.replyPosted = snap.ReplyPosted
	t.shown, t.finishHeld = snap.Shown, snap.FinishHeld
	t.lastHTML = snap.LastHTML
	t.onMac, t.macPrompt, t.macNote, t.quiet = snap.OnMac, snap.MacPrompt, snap.MacNote, snap.Quiet
	t.awaitingPromptReply = snap.AwaitingPromptReply
	t.normalizeProgress = t.ph == phActive && t.shown && t.lastHTML != t.progressHTML()
	t.dropHoldIfOff()
	for _, c := range snap.Calls {
		t.calls = append(t.calls, call{id: c.ID, name: c.Name, kind: c.Kind, label: c.Label, status: c.Status})
	}
	return t
}

// macPrompt shows a prompt typed on the Mac. A prompt of several lines starts
// on its own line, so a code fence at its start still opens a code block.
func macPrompt(text string) string {
	return userPrompt("💻 You (on Mac):", text)
}

func userPrompt(who, text string) string {
	if strings.Contains(text, "\n") {
		return who + "\n\n" + text
	}
	return who + " " + text
}

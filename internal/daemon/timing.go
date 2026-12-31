package daemon

import (
	"time"

	"rex-tg/internal/config"
)

// Timing holds the daemon's fixed waits. A zero field keeps its production
// value. Tests shorten them, so they do not sleep through real-time waits;
// nothing else should set them.
type Timing struct {
	Tick             time.Duration // main loop tick (250 ms)
	Prep             time.Duration // least time between two readiness checks of a topic (500 ms)
	TailPoll         time.Duration // transcript poll when no file event comes (500 ms)
	TailerGrace      time.Duration // how long the tailer of an ended session keeps reading (2 s)
	TailRestart      time.Duration // pause before a follower that failed starts again (5 s)
	VimPoll          time.Duration // screen read interval after a vim key; vimPolls reads (40 ms)
	VimRetry         time.Duration // pause before the next try after a vim editor did not react (3 s)
	Spool            time.Duration // spool folder poll when no file event comes (1 s)
	AnswerGrace      time.Duration // a turn's wait for its answer after idle (5 s)
	StoppedGrace     time.Duration // a turn's wait for the last lines after its agent stopped (2 s)
	NewAgentWait     time.Duration // how long /new waits for the new agent to report its session (90 s)
	NewAgentPoll     time.Duration // how often /new looks for that report (1 s)
	RecreateExitWait time.Duration // how long /recreate waits for the exact old process to exit (15 s)
	CheckDelay       time.Duration // the wait before a reply whose send got no answer is checked (60 s)
	UpdateCheck      time.Duration // how often the daemon checks whether its binary was replaced (20 s)
	RequestLog       time.Duration // interval for local Telegram attempt totals (5 min)
	BoardEdit        time.Duration // least time between two edits of the live /agents board (3 s)
	BoardDebounce    time.Duration // settle routine /agents status churn (12 s)
	BoardRefresh     time.Duration // recheck the local agent list for missed changes (60 s)
	RemindCheck      time.Duration // how often open alerts are checked for a reminder (5 s)
	AutomationCheck  time.Duration // how often due automation triggers are checked (5 s)
	Draft            time.Duration // least time between two drafts of a topic's text (0: [display] stream_interval)
	DraftKeep        time.Duration // a draft that did not change is sent again after this, before it fades (20 s)
	LiveCheck        time.Duration // how often the live folder of pi's extension is read (400 ms)
	DeadlineWarn     time.Duration // a prompt with a time limit is reminded of this long before it blocks (30 s)
	AlertFollow      time.Duration // after an answer, when the screen is read for the next question; again at 3x (1 s)
	LongPoll         time.Duration // how long a getUpdates call waits for updates, whole seconds (60 s)
	WaitNotice       time.Duration // how long a message waits before it gets the waiting notice (3 s)
	ControlCoreWait  time.Duration // how long a control panel request waits for the core (10 s)
	ControlOpenWait  time.Duration // how long the panel's open waits for the topic (30 s)
	ControlRunWait   time.Duration // how long a panel request waits for a background action (35 s)
	AutoNameWait     time.Duration // how long /rename without a name waits for the name (90 s)
	NoteCheck        time.Duration // how often the screen is read for a note of Claude Code (3 s)
	NoteAfter        time.Duration // how long after the last work it is read (60 s)
	NoteKeyWait      time.Duration // how long a note may take to accept a digit (3 s)
	SizeSettle       time.Duration // how long Rex gets to give a pane back to a window on the Mac (300 ms)
	ProgressMove     time.Duration // how long a newer message stands below the working message before that moves down (2 s)
	SwitchWait       time.Duration // how long the agent may take to react to a setting change (6 s)
	SwitchPoll       time.Duration // how often the screen is read during a setting change (80 ms)
	VoiceModelPoll   time.Duration // how often setup checks a model Hex downloads in the background (2 s)
	// PromptRecheck is how often the screen of a blocked pane is read to see
	// whether its prompt was answered, in its first minute (3 s).
	PromptRecheck time.Duration
	PromptDraw    time.Duration // how long an alert waits for the agent to draw its prompt (5 s)
}

// withDefaults fills the zero fields with the production values.
func (t Timing) withDefaults() Timing {
	def := func(v *time.Duration, d time.Duration) {
		if *v <= 0 {
			*v = d
		}
	}
	def(&t.Tick, 250*time.Millisecond)
	def(&t.Prep, 500*time.Millisecond)
	def(&t.TailPoll, 500*time.Millisecond)
	def(&t.TailerGrace, 2*time.Second)
	def(&t.TailRestart, 5*time.Second)
	def(&t.VimPoll, 40*time.Millisecond)
	def(&t.VimRetry, 3*time.Second)
	def(&t.Spool, time.Second)
	def(&t.AnswerGrace, 5*time.Second)
	def(&t.StoppedGrace, 2*time.Second)
	def(&t.NewAgentWait, 90*time.Second)
	def(&t.NewAgentPoll, time.Second)
	def(&t.RecreateExitWait, 15*time.Second)
	def(&t.CheckDelay, 60*time.Second)
	def(&t.UpdateCheck, 20*time.Second)
	def(&t.RequestLog, 5*time.Minute)
	def(&t.BoardEdit, 3*time.Second)
	def(&t.BoardDebounce, 12*time.Second)
	def(&t.BoardRefresh, 60*time.Second)
	def(&t.RemindCheck, 5*time.Second)
	def(&t.AutomationCheck, 5*time.Second)
	def(&t.DraftKeep, 20*time.Second)
	def(&t.LiveCheck, 400*time.Millisecond)
	def(&t.DeadlineWarn, 30*time.Second)
	def(&t.AlertFollow, time.Second)
	def(&t.LongPoll, config.DefaultLongPoll)
	def(&t.WaitNotice, 3*time.Second)
	def(&t.PromptRecheck, 3*time.Second)
	def(&t.PromptDraw, 5*time.Second)
	def(&t.ControlCoreWait, 10*time.Second)
	def(&t.ControlOpenWait, 30*time.Second)
	def(&t.ControlRunWait, 35*time.Second)
	def(&t.AutoNameWait, 90*time.Second)
	def(&t.NoteCheck, 3*time.Second)
	def(&t.NoteAfter, time.Minute)
	def(&t.NoteKeyWait, 3*time.Second)
	def(&t.SizeSettle, 300*time.Millisecond)
	def(&t.ProgressMove, 2*time.Second)
	def(&t.SwitchWait, 6*time.Second)
	def(&t.SwitchPoll, 80*time.Millisecond)
	def(&t.VoiceModelPoll, 2*time.Second)
	return t
}

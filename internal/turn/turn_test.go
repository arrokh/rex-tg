package turn_test

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rex-tg/internal/agents"
	"rex-tg/internal/turn"
)

var update = flag.Bool("update", false, "rewrite golden files")

var t0 = time.Date(2026, 11, 11, 10, 0, 0, 0, time.UTC)

func at(sec float64) time.Time { return t0.Add(time.Duration(sec * float64(time.Second))) }

func golden(t *testing.T, name, got string) {
	t.Helper()
	p := filepath.Join("testdata", name+".golden")
	if *update {
		if err := os.WriteFile(p, []byte(got+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSuffix(string(want), "\n") != got {
		t.Errorf("golden %s mismatch\n--- got\n%s\n--- want\n%s", name, got, want)
	}
}

func prompt(key, text string) agents.Event {
	return agents.Event{Kind: agents.UserPrompt, Key: key, Text: text}
}
func text(key string, p agents.Phase, s string) agents.Event {
	return agents.Event{Kind: agents.AssistantText, Key: key, Phase: p, Text: s}
}
func call(key, id, name string, k agents.ToolKind, label string) agents.Event {
	return agents.Event{Kind: agents.ToolCall, Key: key, Tool: &agents.Tool{CallID: id, Name: name, Kind: k, Label: label}}
}
func result(key, id string, ok bool, out string) agents.Event {
	return agents.Event{Kind: agents.ToolResult, Key: key, Tool: &agents.Tool{CallID: id, OK: ok, Output: out}}
}

type h struct {
	t *testing.T
	k *turn.Tracker
}

func newH(t *testing.T, cfg turn.Config, s turn.Settings) *h {
	// Existing event timelines exercise the explicit two-second setting.
	if cfg.ProgressDelay == 0 {
		cfg.ProgressDelay = 2 * time.Second
	}
	return &h{t, turn.New(cfg, s)}
}
func (x *h) ev(e agents.Event, sec float64) []turn.Action { return x.k.Event(e, false, at(sec)) }
func (x *h) tick(sec float64) []turn.Action               { return x.k.Tick(at(sec)) }

func types(as []turn.Action) string {
	var p []string
	for _, a := range as {
		p = append(p, strings.TrimPrefix(fmt.Sprintf("%T", a), "turn."))
	}
	return strings.Join(p, ",")
}

// find returns the first action of type T.
func find[T turn.Action](t *testing.T, as []turn.Action) T {
	t.Helper()
	for _, a := range as {
		if v, ok := a.(T); ok {
			return v
		}
	}
	var z T
	t.Fatalf("no %T in [%s]", z, types(as))
	return z
}

var progress = turn.Settings{Mode: "progress"}

func TestDefaultProgressSkipsShortTurns(t *testing.T) {
	for _, quick := range []bool{true, false} {
		k := turn.New(turn.Config{}, progress)
		k.Event(prompt("p", "hi"), false, at(0))
		if got := k.Tick(at(4.9)); len(got) != 0 {
			t.Fatalf("early progress: %s", types(got))
		}
		if quick {
			if got := k.Event(text("a", agents.Final, "Hello"), false, at(4.95)); types(got) != "Post" {
				t.Fatalf("quick answer: %s", types(got))
			}
			if got := k.Tick(at(10)); len(got) != 0 {
				t.Fatalf("unnecessary cleanup: %s", types(got))
			}
		} else if got := k.Tick(at(5)); types(got) != "ShowProgress" {
			t.Fatalf("long turn: %s", types(got))
		}
	}
}

func TestQuickAnswerNoProgress(t *testing.T) {
	x := newH(t, turn.Config{}, progress)
	x.ev(prompt("p1", "hi"), 0)
	as := x.ev(text("a1", agents.Final, "Hello"), 1.5)
	if types(as) != "Post" {
		t.Fatalf("got %s", types(as))
	}
	p := as[0].(turn.Post)
	if p.Key != "a1" || p.Kind != "answer" || p.Markdown != "Hello" || p.Silent {
		t.Errorf("post = %+v", p)
	}
	if got := x.tick(1.6); types(got) != "" {
		t.Errorf("tick after answer: %s", types(got))
	}
	if got := x.tick(30); got != nil {
		t.Errorf("late tick: %s", types(got))
	}
}

func TestWorkingProgressIsStatic(t *testing.T) {
	x := newH(t, turn.Config{}, progress)
	x.ev(prompt("p1", "private task text"), 0)
	x.ev(call("c1", "t1", "Read", agents.ToolRead, "private/file.go"), 0.5)
	if got := x.tick(1.9); len(got) != 0 {
		t.Fatalf("before delay: %s", types(got))
	}
	show := find[turn.ShowProgress](t, x.tick(2)).HTML
	if show != "⏳ Working…" {
		t.Fatalf("progress = %q", show)
	}

	x.ev(text("m1", agents.Commentary, "private commentary"), 2.2)
	x.ev(call("c2", "t2", "Bash", agents.ToolShell, "private command"), 2.3)
	x.ev(result("r2", "t2", true, "private output"), 2.4)
	for _, sec := range []float64{3, 60, 3600} {
		if got := x.tick(sec); len(got) != 0 {
			t.Fatalf("progress changed at %gs: %s", sec, types(got))
		}
	}

	as := x.ev(text("a1", agents.Final, "Done."), 3601)
	if types(as) != "Post,FinishProgress" || as[1].(turn.FinishProgress).HTML != "✅ Done" {
		t.Fatalf("final output = %s", types(as))
	}
}

func TestProgressDoesNotRepostAfterToolPosts(t *testing.T) {
	x := newH(t, turn.Config{}, turn.Settings{Mode: "progress", Verbose: "on"})
	x.ev(prompt("p", "go"), 0)
	x.tick(2)
	if got := x.ev(call("c1", "t1", "Read", agents.ToolRead, "a.go"), 2.5); types(got) != "Post" {
		t.Fatalf("tool post = %s", types(got))
	}
	if got := x.tick(3); len(got) != 0 {
		t.Fatalf("tool post caused progress work: %s", types(got))
	}
}

func TestIdleGraceCommentaryBecomesAnswer(t *testing.T) {
	x := newH(t, turn.Config{}, progress)
	x.ev(prompt("p", "go"), 0)
	x.ev(call("c1", "t1", "Read", agents.ToolRead, "a.go"), 0.5)
	x.ev(result("r1", "t1", true, ""), 0.6)
	x.ev(text("m1", agents.Commentary, "The answer is 42"), 1)
	x.tick(2)
	if as := x.k.State(turn.StateIdle, at(10)); len(as) != 0 {
		t.Fatalf("state idle: %s", types(as))
	}
	if got := x.tick(14.9); len(got) != 0 {
		t.Fatalf("within grace: %s", types(got))
	}
	as := x.tick(15)
	if types(as) != "Post,FinishProgress" {
		t.Fatalf("got %s", types(as))
	}
	p := as[0].(turn.Post)
	if p.Key != "m1" || p.Kind != "answer" || p.Markdown != "The answer is 42" || p.Silent {
		t.Errorf("post = %+v", p)
	}
	fin := as[1].(turn.FinishProgress).HTML
	if fin != "✅ Done" {
		t.Errorf("summary: %q", fin)
	}
	golden(t, "summary_idle_commentary", fin)
}

func TestCommentaryBeforeToolIsNotAnswer(t *testing.T) {
	x := newH(t, turn.Config{}, progress)
	x.ev(prompt("p", "go"), 0)
	x.ev(text("m1", agents.Commentary, "Looking"), 0.5)
	x.ev(call("c1", "t1", "Read", agents.ToolRead, "a.go"), 1)
	x.tick(2)
	x.k.State(turn.StateDone, at(3))
	as := x.tick(8)
	if types(as) != "FinishProgress" {
		t.Fatalf("got %s", types(as))
	}
	if as[0].(turn.FinishProgress).HTML != "✅ Done" {
		t.Errorf("%q", as[0])
	}
}

func TestEarlySteeredReplyAvoidsLateWorking(t *testing.T) {
	k := turn.New(turn.Config{}, progress)
	k.Event(prompt("p1", "start"), true, at(0))
	k.Event(prompt("p2", "question"), true, at(1))
	k.SteeredPrompt()
	if got := k.Event(text("r", agents.Commentary, "reply"), false, at(2)); types(got) != "Post" {
		t.Fatal(types(got))
	}
	k = turn.Restore(turn.Config{}, progress, k.Snapshot())
	if got := k.Tick(at(6)); len(got) != 0 {
		t.Fatalf("late Working: %s", types(got))
	}
	if got := k.Event(text("a", agents.Final, "final"), false, at(7)); types(got) != "Post" {
		t.Fatalf("lost final: %s", types(got))
	}
	k.Event(prompt("p3", "next"), true, at(8))
	if got := k.Tick(at(14)); types(got) != "ShowProgress" {
		t.Fatalf("next turn: %s", types(got))
	}
}

func TestSteeredPromptCommentaryIsPostedOutsideProgress(t *testing.T) {
	x := newH(t, turn.Config{}, progress)
	x.k.Event(prompt("p1", "start work"), true, at(0))
	x.ev(call("c1", "t1", "Read", agents.ToolRead, "a.go"), 0.5)
	x.ev(text("m1", agents.Commentary, "Working through the task"), 0.6)
	x.ev(call("c2", "t2", "Bash", agents.ToolShell, "run tests"), 1)
	show := find[turn.ShowProgress](t, x.tick(2))
	if show.HTML != "⏳ Working…" {
		t.Fatalf("progress = %q", show.HTML)
	}

	// This prompt joins the running Telegram turn. Its first commentary is a
	// reply to the new prompt, not another progress headline.
	x.k.Event(prompt("p2", "quick question"), true, at(2.2))
	x.k.SteeredPrompt()
	x.k = turn.Restore(turn.Config{}, progress, x.k.Snapshot())
	if _, ok := x.k.Streaming(); ok {
		t.Fatal("stale draft remained open while waiting for the steered prompt reply")
	}
	actions := x.k.Event(text("m2", agents.Commentary, "Here is the answer"), false, at(2.5))
	if types(actions) != "Post" {
		t.Fatalf("commentary after a steered prompt: got %s, want a separate Post", types(actions))
	}
	answer := find[turn.Post](t, actions)
	if answer.Key != "m2" || answer.Kind != "answer" || answer.Markdown != "Here is the answer" || answer.Silent {
		t.Fatalf("separate answer = %+v", answer)
	}

	x.ev(call("c3", "t3", "Edit", agents.ToolEdit, "a.go"), 2.6)
	if got := x.tick(4); len(got) != 0 {
		t.Fatalf("tool activity edited the stable progress: %s", types(got))
	}
}

func TestIdleNothingIsInterrupted(t *testing.T) {
	x := newH(t, turn.Config{}, progress)
	x.k.State(turn.StateWorking, at(0))
	x.ev(call("c1", "t1", "Bash", agents.ToolShell, "sleep 100"), 0.1)
	x.tick(2)
	x.k.State(turn.StateIdle, at(72))
	as := x.tick(77)
	if types(as) != "FinishProgress" {
		t.Fatalf("got %s", types(as))
	}
	golden(t, "summary_interrupted", as[0].(turn.FinishProgress).HTML)
}

func TestNeverShownNothingFinished(t *testing.T) {
	x := newH(t, turn.Config{}, progress)
	x.k.State(turn.StateWorking, at(0))
	x.k.State(turn.StateIdle, at(1))
	if as := x.tick(7); len(as) != 0 {
		t.Errorf("got %s", types(as))
	}
}

func TestStateErrorAndErrorAnswer(t *testing.T) {
	x := newH(t, turn.Config{}, progress)
	x.ev(prompt("p", "go"), 0)
	x.tick(2)
	x.k.State(turn.StateError, at(5))
	as := x.tick(10)
	if types(as) != "FinishProgress" || as[0].(turn.FinishProgress).HTML != "❌ Error" {
		t.Errorf("state error: %v", as)
	}

	y := newH(t, turn.Config{}, progress)
	y.ev(prompt("p", "go"), 0)
	y.ev(call("c", "t", "Read", agents.ToolRead, "a.go"), 0.5)
	y.tick(2)
	as = y.ev(text("e1", agents.Error, "rate limit <429>\nmore"), 4)
	if types(as) != "Post,FinishProgress" {
		t.Fatalf("got %s", types(as))
	}
	if p := as[0].(turn.Post); p.Kind != "answer" || p.Key != "e1" || p.Markdown != "rate limit <429>\nmore" {
		t.Errorf("post %+v", p)
	}
	golden(t, "summary_error", as[1].(turn.FinishProgress).HTML)
}

func TestLateFinalCorrectsSummary(t *testing.T) {
	x := newH(t, turn.Config{}, progress)
	x.ev(prompt("p", "go"), 0)
	x.tick(2)
	x.k.State(turn.StateIdle, at(10))
	as := x.tick(15)
	if got := as[0].(turn.FinishProgress).HTML; got != "⏹ Interrupted" {
		t.Fatalf("first summary %q", got)
	}
	as = x.ev(text("a", agents.Final, "Late answer"), 20)
	if types(as) != "Post,FinishProgress" {
		t.Fatalf("got %s", types(as))
	}
	if got := as[1].(turn.FinishProgress).HTML; got != "✅ Done" {
		t.Errorf("corrected %q", got)
	}
	// A new prompt starts a fresh turn; its final does not finish the old message.
	x.ev(prompt("p2", "again"), 30)
	as = x.ev(text("a2", agents.Final, "quick"), 31)
	if types(as) != "Post" {
		t.Errorf("got %s", types(as))
	}
}

func TestFinalDuringGrace(t *testing.T) {
	x := newH(t, turn.Config{}, progress)
	x.ev(prompt("p", "go"), 0)
	x.tick(2)
	x.k.State(turn.StateDone, at(5))
	as := x.ev(text("a", agents.Final, "ans"), 6)
	if types(as) != "Post,FinishProgress" {
		t.Fatalf("got %s", types(as))
	}
	if got := x.tick(20); len(got) != 0 {
		t.Errorf("after: %s", types(got))
	}
}

func TestWorkingDuringGraceResumes(t *testing.T) {
	x := newH(t, turn.Config{}, progress)
	x.ev(prompt("p", "go"), 0)
	x.tick(2)
	x.k.State(turn.StateIdle, at(5))
	x.k.State(turn.StateWorking, at(6))
	// The turn goes on, but the timer alone does not edit progress.
	if got := x.tick(12); len(got) != 0 {
		t.Errorf("got %s", types(got))
	}
}

func TestAgentActivityDoesNotEditStaticProgress(t *testing.T) {
	x := newH(t, turn.Config{}, progress)
	x.ev(prompt("p", "go"), 0)
	if got := find[turn.ShowProgress](t, x.tick(2)).HTML; got != "⏳ Working…" {
		t.Fatalf("show: %q", got)
	}
	for _, s := range []float64{12, 216, 660} {
		if got := x.tick(s); len(got) != 0 {
			t.Fatalf("timer-only tick %v: got %s", s, types(got))
		}
	}

	x.ev(text("m", agents.Commentary, "meaningful update"), 700)
	x.ev(call("c", "t", "Bash", agents.ToolShell, "make test"), 700)
	if got := x.tick(700); len(got) != 0 {
		t.Fatalf("agent activity edited progress: %s", types(got))
	}
	as := x.ev(text("f", agents.Final, "done"), 701)
	if types(as) != "Post,FinishProgress" || as[1].(turn.FinishProgress).HTML != "✅ Done" {
		t.Fatalf("final: %s", types(as))
	}
}

func TestBlockedTurnDoesNotEditStaticProgress(t *testing.T) {
	x := newH(t, turn.Config{}, progress)
	x.ev(prompt("p", "go"), 0)
	x.tick(2)
	x.k.State(turn.StateBlocked, at(3))
	x.tick(5) // the blocked status does not change the static message
	for _, s := range []float64{20, 100, 400} {
		if got := x.tick(s); len(got) != 0 {
			t.Fatalf("tick %v while blocked: got %s", s, types(got))
		}
	}
}

func TestNewPromptAfterEndedTurnFinishesIt(t *testing.T) {
	x := newH(t, turn.Config{}, progress)
	x.ev(prompt("p", "go"), 0)
	x.ev(text("m", agents.Commentary, "partial"), 1)
	x.tick(2)
	x.k.State(turn.StateIdle, at(3))
	as := x.ev(prompt("p2", "next"), 4)
	if types(as) != "Post,FinishProgress" {
		t.Fatalf("got %s", types(as))
	}
	if as[0].(turn.Post).Markdown != "partial" {
		t.Errorf("%+v", as[0])
	}
}

func TestBlockAndFinalModes(t *testing.T) {
	for _, mode := range []string{"block", "final"} {
		t.Run(mode, func(t *testing.T) {
			x := newH(t, turn.Config{}, turn.Settings{Mode: mode})
			x.ev(prompt("p", "go"), 0)
			as := x.ev(text("m1", agents.Commentary, "thinking out loud"), 1)
			if mode == "block" {
				if len(as) != 1 || as[0].(turn.Post).Kind != "block" || as[0].(turn.Post).Key != "m1" {
					t.Errorf("block post: %v", as)
				}
			} else if len(as) != 0 {
				t.Errorf("final mode commentary: %v", as)
			}
			x.ev(call("c", "t", "Read", agents.ToolRead, "a"), 2)
			for _, s := range []float64{3, 10, 30} {
				if got := x.tick(s); len(got) != 0 {
					t.Errorf("unexpected action in %s mode: %s", mode, types(got))
				}
			}
			x.k.State(turn.StateIdle, at(40))
			if as := x.tick(50); len(as) != 0 {
				t.Errorf("idle in %s mode: %s", mode, types(as))
			}
			as = x.ev(text("a", agents.Final, "ans"), 60)
			if types(as) != "Post" {
				t.Errorf("answer: %s", types(as))
			}
		})
	}
}

func TestVerbose(t *testing.T) {
	for _, v := range []string{"off", "on", "full"} {
		t.Run(v, func(t *testing.T) {
			x := newH(t, turn.Config{}, turn.Settings{Mode: "final", Verbose: v})
			as := x.ev(call("c1", "t1", "Bash", agents.ToolShell, "ls"), 0)
			as2 := x.ev(result("r1", "t1", true, "a & b <c>"), 1)
			switch v {
			case "off":
				if len(as)+len(as2) != 0 {
					t.Errorf("off posted")
				}
			case "on":
				p := as[0].(turn.Post)
				if p.Kind != "tool" || p.Markdown != "🔧 Bash · ls" || !p.Silent || p.Key != "c1" {
					t.Errorf("%+v", p)
				}
				if len(as2) != 0 {
					t.Errorf("on posted output")
				}
			case "full":
				if as[0].(turn.Post).Kind != "tool" {
					t.Errorf("%+v", as[0])
				}
				p := as2[0].(turn.Post)
				want := "<b>Bash</b> output:\n<blockquote expandable>a &amp; b &lt;c&gt;</blockquote>"
				if p.Kind != "output" || p.HTML != want || !p.Silent || p.Key != "r1" {
					t.Errorf("%+v", p)
				}
			}
		})
	}
	// No label: no separator.
	x := newH(t, turn.Config{}, turn.Settings{Mode: "final", Verbose: "on"})
	if p := x.ev(call("c", "t", "Task", agents.ToolSubagent, ""), 0)[0].(turn.Post); p.Markdown != "🔧 Task" {
		t.Errorf("%q", p.Markdown)
	}
}

func TestReasoning(t *testing.T) {
	th := agents.Event{Kind: agents.Thinking, Key: "k", Text: "pondering"}
	on := newH(t, turn.Config{}, turn.Settings{Mode: "final", Reasoning: true})
	as := on.ev(th, 0)
	if p := as[0].(turn.Post); p.Kind != "reasoning" || p.Markdown != "_pondering_" || !p.Silent || p.Key != "k" {
		t.Errorf("%+v", p)
	}
	off := newH(t, turn.Config{}, turn.Settings{Mode: "final"})
	if as := off.ev(th, 0); len(as) != 0 {
		t.Errorf("off posted")
	}
	// Thinking starts a turn, but no chat-action typing indicator is sent.
	if !off.k.Running() || len(off.tick(0)) != 0 {
		t.Errorf("turn not active or unexpected progress action")
	}
}

func TestMacPromptVersusEcho(t *testing.T) {
	x := newH(t, turn.Config{}, turn.Settings{Mode: "progress", ShowMacPrompts: true})
	as := x.k.Event(prompt("p1", "from the mac"), false, at(0))
	p := as[0].(turn.Post)
	if p.Kind != "prompt" || p.Markdown != "💻 You (on Mac): from the mac" || p.Silent || p.Key != "p1" {
		t.Errorf("%+v", p)
	}
	if as := x.k.Event(prompt("p2", "from telegram"), true, at(1)); len(as) != 0 {
		t.Errorf("echo posted")
	}
	off := newH(t, turn.Config{}, progress)
	if as := off.k.Event(prompt("p", "x"), false, at(0)); len(as) != 0 {
		t.Errorf("ShowMacPrompts off posted")
	}
}

// A prompt that the agent's own program wrote (a background task's
// notification) is not something the user typed on the Mac: it is never
// posted, but it still starts a turn, so the agent's answer to it is sent.
func TestAutoPromptStartsATurnUnseen(t *testing.T) {
	x := newH(t, turn.Config{}, turn.Settings{Mode: "progress", ShowMacPrompts: true})
	e := prompt("n1", "<task-notification>done</task-notification>")
	e.Auto = true
	if as := x.k.Event(e, false, at(0)); len(as) != 0 {
		t.Fatalf("auto prompt posted: %+v", as)
	}
	if !x.k.Running() || len(x.tick(0)) != 0 {
		t.Errorf("auto prompt did not start a quiet turn")
	}
}

func TestAgentTurnDoesNotEmitTypingActions(t *testing.T) {
	x := newH(t, turn.Config{}, progress)
	x.k.State(turn.StateWorking, at(0))
	for s := 0.0; s <= 16; s += 1 {
		for _, a := range x.tick(s) {
			if strings.Contains(fmt.Sprintf("%T", a), "Typing") {
				t.Fatalf("agent turn emitted a typing action: %T", a)
			}
		}
	}
	if got := types(x.tick(18)); got != "" {
		t.Errorf("idle tick: %s", got)
	}
}

func TestBlockedStateKeepsStaticProgress(t *testing.T) {
	x := newH(t, turn.Config{}, progress)
	x.ev(prompt("p", "go"), 0)
	x.ev(text("m", agents.Commentary, "Running things"), 0.5)
	x.tick(2)
	x.k.State(turn.StateBlocked, at(3))
	if got := x.tick(5); len(got) != 0 {
		t.Fatalf("blocked state changed static progress: %s", types(got))
	}
	if got := x.tick(10); len(got) != 0 {
		t.Errorf("blocked tick: %s", types(got))
	}
	x.ev(call("c", "t", "Read", agents.ToolRead, "a"), 11)
	if got := x.tick(13); len(got) != 0 {
		t.Fatalf("unblocked state changed static progress: %s", types(got))
	}
}

func TestProgressGone(t *testing.T) {
	x := newH(t, turn.Config{}, progress)
	x.ev(prompt("p", "go"), 0)
	x.tick(2)
	x.k.ProgressGone()
	as := x.tick(3)
	find[turn.ShowProgress](t, as)
	if got := x.tick(10); len(got) != 0 {
		t.Errorf("got %s", types(got))
	}
}

func TestSnapshotRoundTrip(t *testing.T) {
	cfg := turn.Config{}
	s := turn.Settings{Mode: "progress", Verbose: "on"}
	x := newH(t, cfg, s)
	x.ev(prompt("p", "go"), 0)
	x.ev(text("m", agents.Commentary, "Headline here"), 0.2)
	x.ev(call("c1", "t1", "Read", agents.ToolRead, "a.go"), 0.5)
	x.tick(2)
	x.ev(call("c2", "t2", "Bash", agents.ToolShell, "go test"), 2.5) // verbose tool output is a separate message

	raw, err := json.Marshal(x.k.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	var snap turn.Snapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		t.Fatal(err)
	}
	y := turn.Restore(cfg, s, snap)

	if got := y.Tick(at(3)); len(got) != 0 {
		t.Errorf("restored static progress changed: %s", types(got))
	}
	a := x.tick(4.5)
	b := y.Tick(at(4.5))
	if len(a) != 0 || len(b) != 0 {
		t.Errorf("tool progress must stay static:\n%v\n%v", a, b)
	}
	y.Event(result("r2", "t2", true, ""), false, at(5))
	as := y.Event(text("a", agents.Final, "ok"), false, at(7))
	fin := find[turn.FinishProgress](t, as).HTML
	if fin != "✅ Done" {
		t.Errorf("%q", fin)
	}
}

func TestRestoreNormalizesLegacyProgressOncePerRecovery(t *testing.T) {
	x := newH(t, turn.Config{}, progress)
	x.ev(prompt("p", "go"), 0)
	x.tick(2)
	snap := x.k.Snapshot()
	snap.LastHTML = "◓ Running… · ✅ 📖 Read · source.go"

	y := turn.Restore(turn.Config{}, progress, snap)
	actions := y.Tick(at(3))
	if types(actions) != "NormalizeProgress" || find[turn.NormalizeProgress](t, actions).HTML != "⏳ Working…" {
		t.Fatalf("legacy progress was not normalized: %v", actions)
	}
	if got := y.Tick(at(4)); len(got) != 0 {
		t.Fatalf("legacy progress normalized more than once: %s", types(got))
	}
}

func TestEscapingAndRedact(t *testing.T) {
	redact := func(s string) string { return strings.ReplaceAll(s, "sk-SECRET", "[redacted]") }
	x := newH(t, turn.Config{Redact: redact}, turn.Settings{Mode: "progress", Verbose: "full", Reasoning: true, ShowMacPrompts: true})
	x.ev(prompt("p", "use sk-SECRET"), 0)
	x.ev(text("m", agents.Commentary, "Checking <b> & sk-SECRET"), 0.1)
	x.ev(call("c", "t", "Bash", agents.ToolShell, "echo '<x>' & sk-SECRET"), 0.2)
	html := find[turn.ShowProgress](t, x.tick(2)).HTML
	golden(t, "escape_redact", html)

	if p := x.ev(result("r", "t", true, "<out> sk-SECRET"), 3)[0].(turn.Post); !strings.Contains(p.HTML, "&lt;out&gt; [redacted]") {
		t.Errorf("%s", p.HTML)
	}
	if p := x.ev(agents.Event{Kind: agents.ToolCall, Key: "c9", Tool: &agents.Tool{Name: "N", Label: "sk-SECRET"}}, 3.1)[0].(turn.Post); p.Markdown != "🔧 N · [redacted]" {
		t.Errorf("%s", p.Markdown)
	}
	as := x.ev(text("e", agents.Error, "bad <sk-SECRET>"), 4)
	fin := find[turn.FinishProgress](t, as).HTML
	if fin != "❌ Error" {
		t.Errorf("%s", fin)
	}
}

func TestFinishIsImmediateAfterStaticProgress(t *testing.T) {
	x := newH(t, turn.Config{}, progress)
	x.ev(prompt("p", "go"), 0)
	x.tick(2)
	x.ev(call("c", "t", "Read", agents.ToolRead, "a"), 2.5)
	if got := x.tick(62); len(got) != 0 {
		t.Fatalf("tool activity changed progress: %s", types(got))
	}
	as := x.ev(text("a", agents.Final, "ans"), 63)
	if types(as) != "Post,FinishProgress" || as[0].(turn.Post).Kind != "answer" ||
		as[1].(turn.FinishProgress).HTML != "✅ Done" {
		t.Fatalf("final output must be immediate: %s", types(as))
	}
	if got := x.tick(120); len(got) != 0 {
		t.Errorf("emitted twice: %s", types(got))
	}
}

func TestFinishImmediateWhenLastEditOld(t *testing.T) {
	x := newH(t, turn.Config{}, progress)
	x.ev(prompt("p", "go"), 0)
	x.tick(2)
	if as := x.ev(text("a", agents.Final, "ans"), 4); types(as) != "Post,FinishProgress" {
		t.Errorf("got %s", types(as))
	}
}

func TestLateFinalCorrectionUpdatesSummaryImmediately(t *testing.T) {
	x := newH(t, turn.Config{}, progress)
	x.ev(prompt("p", "go"), 0)
	x.tick(2)
	x.k.State(turn.StateIdle, at(10))
	x.tick(15) // interrupted summary at 15
	as := x.ev(text("a", agents.Final, "late"), 16)
	if types(as) != "Post,FinishProgress" || as[1].(turn.FinishProgress).HTML != "✅ Done" {
		t.Errorf("late final should update summary immediately: %s", types(as))
	}
}

func TestNewTurnDoesNotRepeatImmediateFinish(t *testing.T) {
	for name, start := range map[string]func(x *h) []turn.Action{
		"prompt": func(x *h) []turn.Action { return x.ev(prompt("p2", "next"), 4.5) },
		"state":  func(x *h) []turn.Action { return x.k.State(turn.StateWorking, at(4.5)) },
		"tool": func(x *h) []turn.Action {
			return x.ev(call("c2", "t2", "Read", agents.ToolRead, "b"), 4.5)
		},
	} {
		t.Run(name, func(t *testing.T) {
			x := newH(t, turn.Config{}, progress)
			x.ev(prompt("p", "go"), 0)
			x.tick(2)
			as := x.ev(text("a", agents.Final, "ans"), 3)
			if types(as) != "Post,FinishProgress" {
				t.Fatalf("final must be immediate: %s", types(as))
			}
			as = start(x)
			for _, action := range as {
				if _, ok := action.(turn.FinishProgress); ok {
					t.Fatalf("repeated finished summary: %s", types(as))
				}
			}
			// The new turn then shows a fresh progress message.
			find[turn.ShowProgress](t, x.tick(6.6))
		})
	}
}

func TestSnapshotFlushesLegacyHeldFinishImmediately(t *testing.T) {
	cfg := turn.Config{}
	x := newH(t, cfg, progress)
	x.ev(prompt("p", "go"), 0)
	x.tick(2)
	x.ev(text("a", agents.Final, "ans"), 3)
	snap := x.k.Snapshot()
	snap.FinishHeld = true // persisted by older versions that delayed summaries
	y := turn.Restore(cfg, progress, snap)
	as := y.Tick(at(3.5))
	if types(as) != "FinishProgress" || as[0].(turn.FinishProgress).HTML != "✅ Done" {
		t.Errorf("legacy held summary should flush immediately: %v", as)
	}
}

// A prompt of several lines starts on its own line, so a code fence at its
// start still opens a code block.
func TestMacPromptOfSeveralLines(t *testing.T) {
	x := newH(t, turn.Config{}, turn.Settings{Mode: "progress", ShowMacPrompts: true})
	as := x.k.Event(prompt("p1", "```go\nfmt.Println(1)\n```"), false, at(0))
	if p := as[0].(turn.Post); p.Markdown != "💻 You (on Mac):\n\n```go\nfmt.Println(1)\n```" {
		t.Errorf("markdown = %q", p.Markdown)
	}
}

// A turn whose agent stopped ends with a "stopped" summary.
func TestStoppedTurnSummary(t *testing.T) {
	x := newH(t, turn.Config{}, progress)
	x.ev(prompt("p", "go"), 0)
	x.tick(2)
	x.k.State(turn.StateStopped, at(7))
	if as := x.tick(8); len(as) != 0 {
		t.Fatalf("ended before the short grace: %v", types(as))
	}
	as := x.tick(9.5) // the grace for a stopped agent is 2 s, not the 5 s for an answer
	if len(as) == 0 {
		t.Fatal("no action after the stop")
	}
	if got := as[0].(turn.FinishProgress).HTML; got != "🔴 Stopped" {
		t.Fatalf("summary %q", got)
	}
}

// macHold is a topic that holds the turns that start on the Mac.
var macHold = turn.Settings{Mode: "progress", ShowMacPrompts: true, MacNotice: true}

// ticks runs Tick every second from a to b and returns all actions.
func (x *h) ticks(a, b float64) []turn.Action {
	var out []turn.Action
	for s := a; s <= b; s++ {
		out = append(out, x.tick(s)...)
	}
	return out
}

func TestMacTurnIsHeldBehindOneNotice(t *testing.T) {
	x := newH(t, turn.Config{}, macHold)
	as := x.ev(prompt("p1", "fix the login page"), 0)
	if types(as) != "MacNotice" {
		t.Fatalf("Mac prompt: %s, want one MacNotice", types(as))
	}
	n := find[turn.MacNotice](t, as)
	for _, want := range []string{"In use on the Mac", "fix the login page", "Write here to go on in Telegram"} {
		if !strings.Contains(n.HTML, want) {
			t.Errorf("notice %q lacks %q", n.HTML, want)
		}
	}
	got := append(x.ev(call("c1", "t1", "Read", agents.ToolRead, "a.go"), 1), x.ticks(1, 10)...)
	got = append(got, x.ev(text("a1", agents.Final, "Fixed it."), 11)...)
	if s := types(got); s != "HeldAnswer" {
		t.Fatalf("held turn: %s, want only HeldAnswer", s)
	}
	if a := find[turn.HeldAnswer](t, got); a.Key != "a1" || a.Markdown != "Fixed it." {
		t.Errorf("held answer = %+v", a)
	}
	if got := x.k.MacNoticeHTML(); got != n.HTML || strings.Contains(got, "done") || strings.Contains(got, "working") {
		t.Errorf("notice changed across Working/Done: %q, initial %q", got, n.HTML)
	}

	// The next turn on the Mac edits the same notice.
	as = x.ev(prompt("p2", "now the signup page"), 20)
	if n := find[turn.MacNotice](t, as); !strings.Contains(n.HTML, "now the signup page") || strings.Contains(n.HTML, "working") || strings.Contains(n.HTML, "done") {
		t.Errorf("second notice = %q", n.HTML)
	}
}

func TestMacNoticeStillReportsFailure(t *testing.T) {
	x := newH(t, turn.Config{}, macHold)
	x.ev(prompt("p", "check"), 0)
	as := x.ev(text("a", agents.Error, "failure"), 1)
	if !strings.Contains(find[turn.MacNotice](t, as).HTML, "ended with an error") {
		t.Fatal("missing Mac failure status")
	}
}

func TestTelegramMessageEndsTheMacHold(t *testing.T) {
	x := newH(t, turn.Config{}, macHold)
	x.ev(prompt("p1", "on the mac"), 0)
	x.ev(text("a1", agents.Final, "ok"), 1)

	// Agent work starts before its prompt echo; no typing action is sent.
	x.k.State(turn.StateWorking, at(10))
	if got := x.tick(10); got != nil {
		t.Errorf("held before the echo: %s", types(got))
	}
	as := x.k.Event(prompt("p2", "from the phone"), true, at(10.5))
	if types(as) != "MacBack" {
		t.Fatalf("echo: %s, want MacBack", types(as))
	}
	got := x.ticks(11, 13)
	if types(got) != "ShowProgress" || find[turn.ShowProgress](t, got).HTML != "⏳ Working…" {
		t.Errorf("Telegram turn not shown quietly: %s", types(got))
	}
	as = x.ev(text("a2", agents.Final, "done"), 14)
	if p := find[turn.Post](t, as); p.Kind != "answer" || p.Markdown != "done" {
		t.Errorf("answer = %+v, want it posted", p)
	}

	// A new Mac prompt starts a new hold with a new notice.
	if as := x.ev(prompt("p3", "back at the desk"), 30); types(as) != "MacNotice" {
		t.Errorf("new hold: %s", types(as))
	}
}

// The newest prompt decides where a turn is shown, also inside one turn.
func TestNewestPromptDecides(t *testing.T) {
	x := newH(t, turn.Config{}, macHold)
	x.k.Event(prompt("p1", "from the phone"), true, at(0))
	x.ticks(0, 3)
	if as := x.ev(prompt("p2", "steer from the mac"), 4); types(as) != "RemoveProgress,MacNotice" {
		t.Fatalf("Mac prompt mid-turn: %s", types(as))
	}
	if got := x.ticks(4, 9); len(got) != 0 {
		t.Errorf("a held turn shows %s", types(got))
	}
	if as := x.k.Event(prompt("p3", "and from the phone again"), true, at(10)); types(as) != "MacBack" {
		t.Errorf("Telegram prompt mid-turn: %s", types(as))
	}
	if got := x.ticks(10, 16); types(got) != "ShowProgress" {
		t.Errorf("the turn is back in Telegram: %s", types(got))
	}
	if p := find[turn.Post](t, x.ev(text("a1", agents.Final, "the answer"), 17)); p.Markdown != "the answer" {
		t.Errorf("answer = %+v", p)
	}
}

// /last counts as a message from Telegram: the turn that still runs is shown.
func TestLastBringsARunningTurnToTelegram(t *testing.T) {
	x := newH(t, turn.Config{}, macHold)
	if as := x.k.ToTelegram(); as != nil {
		t.Errorf("without a hold: %s", types(as))
	}
	x.ev(prompt("p1", "on the mac"), 0)
	if as := x.k.ToTelegram(); types(as) != "MacBack" {
		t.Errorf("/last: %s", types(as))
	}
	if p := find[turn.Post](t, x.ev(text("a1", agents.Final, "done"), 2)); p.Markdown != "done" {
		t.Errorf("answer = %+v", p)
	}
	if as := x.ev(prompt("p2", "next, on the mac"), 9); types(as) != "MacNotice" {
		t.Errorf("the next Mac prompt: %s", types(as))
	}
}

func TestAutomaticTurnDuringTheMacHoldIsHeld(t *testing.T) {
	x := newH(t, turn.Config{}, macHold)
	x.ev(prompt("p1", "on the mac"), 0)
	x.ev(text("a1", agents.Final, "ok"), 1)
	e := prompt("n1", "<task-notification>x</task-notification>")
	e.Auto = true
	got := append(x.ev(e, 10), x.ticks(10, 14)...)
	got = append(got, x.ev(text("a2", agents.Final, "the task ended"), 15)...)
	if s := types(got); s != "HeldAnswer" {
		t.Errorf("automatic turn on the Mac: %s, want only HeldAnswer", s)
	}
}

func TestMacHoldSurvivesARestart(t *testing.T) {
	cfg := turn.Config{}
	x := newH(t, cfg, macHold)
	x.ev(prompt("p1", "on the mac"), 0)
	b, err := json.Marshal(x.k.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	var snap turn.Snapshot
	if err := json.Unmarshal(b, &snap); err != nil {
		t.Fatal(err)
	}
	x.k = turn.Restore(cfg, macHold, snap)
	got := append(x.ticks(1, 5), x.ev(text("a1", agents.Final, "ok"), 6)...)
	if s := types(got); s != "HeldAnswer" {
		t.Errorf("after restore: %s, want no Working/Done notice edit", s)
	}
	if as := x.k.Event(prompt("p2", "phone"), true, at(10)); types(as) != "MacBack" {
		t.Errorf("echo after restore: %s", types(as))
	}
}

func TestMacHoldEndsWhenTheSettingIsOffAfterARestart(t *testing.T) {
	x := newH(t, turn.Config{}, macHold)
	x.ev(prompt("p1", "on the mac"), 0)
	off := turn.Settings{Mode: "progress", ShowMacPrompts: true}
	x.k = turn.Restore(turn.Config{}, off, x.k.Snapshot())
	as := x.ev(text("a1", agents.Final, "the answer"), 5)
	if p := find[turn.Post](t, as); p.Markdown != "the answer" {
		t.Errorf("with mac_notice off, the answer of a turn held before is %s, want posted", types(as))
	}
	if strings.Contains(types(as), "MacNotice") || strings.Contains(types(as), "HeldAnswer") {
		t.Errorf("hold actions with mac_notice off: %s", types(as))
	}
}

func TestMacNoticeOffShowsMacTurns(t *testing.T) {
	x := newH(t, turn.Config{}, turn.Settings{Mode: "progress", ShowMacPrompts: true})
	as := x.ev(prompt("p1", "typed on the mac"), 0)
	if p := find[turn.Post](t, as); p.Kind != "prompt" {
		t.Fatalf("prompt not posted: %s", types(as))
	}
	if as := x.ev(text("a1", agents.Final, "ok"), 1); types(as) != "Post" {
		t.Errorf("answer: %s", types(as))
	}
}

// A draft belongs to a running turn that Telegram sees, until its answer is
// out. It shows the latest commentary, redacted; block mode has none, and
// final mode no draft.
func TestStreaming(t *testing.T) {
	redact := func(s string) string { return strings.ReplaceAll(s, "SECRET", "‹redacted›") }
	x := newH(t, turn.Config{Redact: redact}, progress)
	if _, ok := x.k.Streaming(); ok {
		t.Fatal("a draft before any turn")
	}
	x.ev(call("c1", "t1", "Read", agents.ToolRead, "a.go"), 0)
	if s, ok := x.k.Streaming(); !ok || s != "" {
		t.Fatalf("running turn without commentary: %q %v", s, ok)
	}
	x.ev(text("m1", agents.Commentary, "Reading SECRET first"), 1)
	if s, ok := x.k.Streaming(); !ok || s != "Reading ‹redacted› first" {
		t.Fatalf("commentary: %q %v", s, ok)
	}
	x.ev(text("a1", agents.Final, "Done."), 2)
	if _, ok := x.k.Streaming(); ok {
		t.Fatal("a draft after the answer")
	}

	b := newH(t, turn.Config{}, turn.Settings{Mode: "block"})
	b.ev(text("m1", agents.Commentary, "a block"), 0)
	if s, ok := b.k.Streaming(); !ok || s != "" {
		t.Fatalf("block mode: %q %v", s, ok)
	}

	f := newH(t, turn.Config{}, turn.Settings{Mode: "final"})
	f.ev(text("m1", agents.Commentary, "not in final mode"), 0)
	if _, ok := f.k.Streaming(); ok {
		t.Fatal("a draft in final mode")
	}

	m := newH(t, turn.Config{}, macHold)
	m.ev(prompt("p1", "on the mac"), 0)
	m.ev(text("m1", agents.Commentary, "held"), 1)
	if _, ok := m.k.Streaming(); ok {
		t.Fatal("a draft for a turn held for the Mac")
	}
}

func TestProgressStaysStaticAcrossAgentAndStateChanges(t *testing.T) {
	x := newH(t, turn.Config{}, progress)
	x.ev(prompt("p", "go"), 0)
	if got := find[turn.ShowProgress](t, x.tick(2)).HTML; got != "⏳ Working…" {
		t.Fatalf("show = %q", got)
	}
	x.k.State(turn.StateBlocked, at(3))
	if got := x.tick(4); len(got) != 0 {
		t.Fatalf("blocked state changed progress: %s", types(got))
	}
	x.k.State(turn.StateWorking, at(5))
	x.ev(text("m", agents.Commentary, "private commentary"), 5.1)
	x.ev(call("c", "t", "Read", agents.ToolRead, "private/file.go"), 5.2)
	x.ev(result("r", "t", true, "private output"), 5.3)
	if got := x.tick(6); len(got) != 0 {
		t.Fatalf("agent activity changed progress: %s", types(got))
	}
}

// TestShortTurnLeavesNoSummary: with SummaryAfter, a turn that ends with its
// answer sooner deletes its progress message; a longer one, an error, and a
// stop keep the summary.
func TestShortTurnLeavesNoSummary(t *testing.T) {
	cfg := turn.Config{SummaryAfter: 2 * time.Minute}
	x := newH(t, cfg, progress)
	x.ev(prompt("p", "go"), 0)
	x.ev(call("c", "t", "Read", agents.ToolRead, "a"), 1)
	x.tick(2)
	if got := types(x.ev(text("a", agents.Final, "Done."), 30)); got != "Post,RemoveProgress" {
		t.Fatalf("short turn: %s", got)
	}
	if got := x.ev(text("a2", agents.Final, "Done, corrected."), 31); strings.Contains(types(got), "Progress") {
		t.Errorf("a late answer brought the summary back: %s", types(got))
	}

	x = newH(t, cfg, progress)
	x.ev(prompt("p", "go"), 0)
	x.tick(2)
	if got := types(x.ev(text("a", agents.Final, "Done."), 150)); got != "Post,FinishProgress" {
		t.Fatalf("long turn: %s", got)
	}

	x = newH(t, cfg, progress)
	x.ev(prompt("p", "go"), 0)
	x.tick(2)
	if got := types(x.ev(text("e", agents.Error, "boom"), 10)); !strings.HasSuffix(got, "FinishProgress") {
		t.Fatalf("error: %s", got)
	}
}

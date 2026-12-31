package daemon

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"rex-tg/internal/agents"
	"rex-tg/internal/rex"
	"rex-tg/internal/store"
)

const (
	noteRule = "────────────────────────────────────────"
	noteFoot = "\n" + noteRule + "\n❯ \n" + noteRule + "\n  -- INSERT --\n"
	noteHead = "⏺ Working on it.\n\n✻ Baking… (4s)\n                                      [-]\n\n"
)

func TestParseSideNote(t *testing.T) {
	first := []noteChoice{{"1", "Learn more"}, {"2", "Knew this already"}, {"0", "Dismiss"}}
	for _, tc := range []struct {
		name, screen string
		want         sideNote
		ok           bool
	}{
		{"a note", noteHead + "  Heads up · The cleanup deletes records\n  after 30 days.\n  1: Learn more   2: Knew this already   0: Dismiss\n" + noteFoot,
			sideNote{Head: "Heads up · The cleanup deletes records after 30 days."}, true},
		{"narrow", noteHead + "  Heads up · The cleanup\n  deletes records after 30 days.\n  1: Learn more\n  2: Knew this already   0: Dismiss\n\n                          ◐ medium · /effort" + noteFoot,
			sideNote{Head: "Heads up · The cleanup deletes records after 30 days.", Choices: first}, true},
		{"explained", noteHead + "  You should know · Files are deleted.\n\n  What it means\n  - The first point is\n    long.\n  - The second: 1: one\n\n  1: Understood   2: Chat in main session   0: Dismiss\n" + noteFoot,
			sideNote{Head: "You should know · Files are deleted.", Body: "What it means\n• The first point is long.\n• The second: 1: one",
				Choices: []noteChoice{{"1", "Understood"}, {"2", "Chat in main session"}, {"0", "Dismiss"}}}, true},
		{"cut", noteHead + "  Heads up · Files are deleted.\n\n  What it means\n↓ 14 more\n" + noteFoot,
			sideNote{Head: "Heads up · Files are deleted.", Body: "What it means", Cut: 14}, true},
		{"loading", noteHead + "  Heads up · Files are deleted.\n\n  One moment…\n" + noteFoot,
			sideNote{Head: "Heads up · Files are deleted.", Body: "One moment…", Choices: []noteChoice{}}, true},
		{"no note", noteHead + noteFoot, sideNote{}, false},
		{"in an answer", "⏺ It says:\n\n  Heads up · Files are deleted.\n  1: Learn more   0: Dismiss\n\n✻ Baked for 4s\n" + noteFoot, sideNote{}, false},
		{"no input", noteHead + "  Heads up · Files are deleted.\n  1: Learn more   0: Dismiss\n", sideNote{}, false},
	} {
		if tc.ok && tc.want.Choices == nil && tc.want.Cut == 0 {
			tc.want.Choices = first
		}
		if tc.want.Choices != nil && len(tc.want.Choices) == 0 {
			tc.want.Choices = nil
		}
		if got, ok := parseSideNote(tc.screen); ok != tc.ok || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %+v, %v\nwant %+v", tc.name, got, ok, tc.want)
		}
	}
}

// A note that does not fit has no choices on the screen, so it offers no key.
func TestCutNoteHasNoKeys(t *testing.T) {
	n, _ := parseSideNote(noteHead + "  Heads up · Files are deleted.\n\n  What it means\n↓ 14 more\n" + noteFoot)
	m := n.markup()
	if len(m.InlineKeyboard) != 1 || m.InlineKeyboard[0][0].CallbackData != "yk:c:0" {
		t.Errorf("buttons %+v", m)
	}
	if !strings.Contains(n.html(), "14 more lines") {
		t.Errorf("text %q", n.html())
	}
}

// In a low pane the head is cut too. It is still the same note.
func TestCutHeadIsTheSameNote(t *testing.T) {
	low, _ := parseSideNote(noteHead + "  Heads up · The cleanup deletes records\n↓ 2 more\n" + noteFoot)
	full, _ := parseSideNote(noteHead + "  Heads up · The cleanup deletes records\n  after 30 days.\n  1: Learn more\n" + noteFoot)
	other, _ := parseSideNote(noteHead + "  Heads up · The key is missing.\n  1: Learn more\n" + noteFoot)
	if low.Cut != 2 || !low.isSame(full) || !full.isSame(low) || low.isSame(other) || other.isSame(full) {
		t.Errorf("low %+v, full %+v", low, full)
	}
}

// The bold text and the inline code of the terminal show in the message, each
// point has its own line, and nothing else about the note changes.
func TestNoteStyles(t *testing.T) {
	const b, code, grey, off = "\x1b[1m", "\x1b[38;2;177;185;249m", "\x1b[38;5;246m", "\x1b[0m"
	vt := noteHead + "  " + grey + "Heads up · " + off + "Files <b> need " + code + "old.go" + off + ".\r\n\r\n" +
		"  " + b + "What it" + off + "\r\n  " + b + "means" + off + "\r\n" +
		"  - " + b + "One" + off + " is " + b + "long and" + off + "\r\n    " + b + "bold." + off + "\r\n" +
		"  - Run " + code + "a & b" + off + " " + code + "c" + off + "\r\n\r\n  1: Understood   0: Dismiss\r\n" + noteFoot
	n, ok := readNote(vt)
	plain, _ := parseSideNote(vtSequence.ReplaceAllString(vt, ""))
	if !ok || !n.sameText(plain) || n.text() != plain.text() {
		t.Fatalf("styles changed the note: %+v, want %+v", n, plain)
	}
	want := "💡 <b>Heads up</b> · Files &lt;b&gt; need <code>old.go</code>.\n\n<b>What it means</b>\n" +
		"• <b>One</b> is <b>long and bold.</b>\n• Run <code>a &amp; b</code> <code>c</code>"
	if got := n.html(); got != want {
		t.Errorf("html %q\nwant %q", got, want)
	}
	n.Marks = nil
	if got := n.html(); !strings.Contains(got, "\n• One is long and bold.\n• Run a &amp; b c") {
		t.Errorf("without styles %q", got)
	}
}

func TestNoteHTMLLimits(t *testing.T) {
	marks := []noteMark{{At: 2, End: 12}}
	if got := noteHTML("a bold words\nmore", 0, 8, marks); got != "a <b>bold</b>…" {
		t.Errorf("cut inside bold: %q", got)
	}
	if got := noteHTML("one\ntwo\nthree", 0, 9, nil); got != "one\ntwo…" {
		t.Errorf("cut text: %q", got)
	}
	// A style inside a secret must not hide it from the redaction.
	secret := "ghp_" + strings.Repeat("a1B2", 9)
	got := noteHTML("the token "+secret+" is old", 0, 0, []noteMark{{At: 12, End: 20}})
	if strings.Contains(got, "a1B2") || strings.Contains(got, "<b>") {
		t.Errorf("secret: %q", got)
	}
}

func TestColors(t *testing.T) {
	for params, want := range map[string]bool{
		"38;2;177;185;249": true, "38;5;153": true, "38:2::87:105:247": true, "94": true, "1;36": true,
		"38;2;153;153;153": false, "38;5;231": false, "38;5;246": false, "37": false, "48;2;200;0;0": false, "36;39": false, "36;0": false, "38;5": false, ">4;2": false,
	} {
		var s sgrStyle
		if s.read(params); s.color != want {
			t.Errorf("%q: color %v", params, s.color)
		}
	}
}

// Joined messages are typed under the first one's number, so that one keeps
// the note that any of them replies to.
func TestJoinedReplyToANote(t *testing.T) {
	d := newRenameFixture(t, false, false).d
	d.setNoteReply(12, 500)
	d.joinNoteReplies([]int64{11, 12, 13})
	if got := d.noteReplyOf(-11); got != 500 {
		t.Errorf("the joined message replies to %d, want 500", got)
	}
}

func TestParseNoteRating(t *testing.T) {
	want := []noteChoice{{"1", "That was helpful"}, {"2", "Didn’t understand"}, {"0", "Dismiss"}}
	for name, tc := range map[string]struct {
		screen string
		ok     bool
	}{
		"one line":     {noteHead + "  Dismissed.   1: That was helpful   2: Didn’t understand   0: Dismiss\n" + noteFoot, true},
		"wrapped":      {noteHead + "  Dismissed.   1: That was helpful   2: Didn’t understand\n  0: Dismiss\n" + noteFoot, true},
		"a note":       {noteHead + "  Heads up · Files are deleted.\n  1: Learn more   0: Dismiss\n" + noteFoot, false},
		"no dismiss":   {noteHead + "  Two ways.   1: That one   2: This one\n" + noteFoot, false},
		"in an answer": {"⏺ It says:\n\n  Dismissed.   1: That was helpful   0: Dismiss\n\n✻ Baked for 4s\n" + noteFoot, false},
		"no input":     {"  Dismissed.   1: That was helpful   0: Dismiss\n", false},
		"empty":        {"", false},
	} {
		n, ok := parseNoteRating(tc.screen)
		if ok != tc.ok || ok && !reflect.DeepEqual(n.Choices, want) {
			t.Errorf("%s: %+v, %v", name, n, ok)
		}
		if _, ok := parseSideNote(tc.screen); ok && tc.ok {
			t.Errorf("%s: also a note", name)
		}
	}
}

// ratingRex is a pane whose question goes away with a digit.
type ratingRex struct {
	*renameRex
	keys []string
}

func (r *ratingRex) Process(context.Context, string, string) (rex.Process, error) {
	return rex.Process{Foreground: rex.ProcInfo{PID: 1, Name: "node"}}, nil
}
func (r *ratingRex) Capture(context.Context, string, string) (string, error) { return r.screen, nil }
func (r *ratingRex) SendKeys(_ context.Context, _, _ string, keys ...string) error {
	r.keys, r.screen = append(r.keys, keys...), noteHead+noteFoot
	return nil
}

// The Terminal page answers the question after a note. The choice must be the
// one on the screen, and the input must be empty.
func TestTerminalAnswersTheRatingOfANote(t *testing.T) {
	for _, tc := range []struct{ name, key, label, input, want, keys string }{
		{"taken", "1", "That was helpful", "", "", "1"},
		{"other words", "1", "Didn’t understand", "", noteExpired, ""},
		{"a draft", "0", "Dismiss", "my text", "Not sent: the input on the Mac has text in it. Send or clear it first.", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRenameFixture(t, false, false)
			conv, err := f.d.st.UpsertConversation(f.d.ctx, store.Conversation{Runtime: agents.Claude, NativeID: "c", Transcript: "/x/c", FirstSeenAt: time.Now()})
			if err != nil {
				t.Fatal(err)
			}
			if err := f.d.st.TakeOver(f.d.ctx, f.th.ID, conv.ID); err != nil {
				t.Fatal(err)
			}
			if err := f.d.st.SetPaneOccupant(f.d.ctx, f.pane.ID, conv.ID, 1, "node", "hook"); err != nil {
				t.Fatal(err)
			}
			pane, _ := f.d.st.Pane(f.d.ctx, f.pane.ID)
			th, _ := f.d.st.Thread(f.d.ctx, f.th.ID)
			f.rx.screen = noteHead + "  Dismissed.   1: That was helpful   0: Dismiss\n\n" + noteRule + "\n❯ " + tc.input + "\n" + noteRule + "\n  -- INSERT --\n"
			rx := &ratingRex{renameRex: f.rx}
			f.d.rx = rx
			term := newPaneTerminal(f.d, th, pane, &memoryPane{front: "node"})
			if got := term.AnswerNote(tc.key, tc.label); got != tc.want || strings.Join(rx.keys, " ") != tc.keys {
				t.Errorf("answer %q, keys %q; want %q, %q", got, rx.keys, tc.want, tc.keys)
			}
		})
	}
}

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"rex-tg/internal/agents"
	"rex-tg/internal/format"
	"rex-tg/internal/inbound"
	"rex-tg/internal/sender"
	"rex-tg/internal/store"
	"rex-tg/internal/telegram"
)

// Claude Code's "You should know" plugin shows a short note above the input,
// mostly while Claude works (seen live with 2.1.358):
//
//	                                                      [-]
//	  Heads up · The nightly cleanup deletes payment records
//	  after 30 days.
//	  1: Learn more   2: Knew this already   0: Dismiss
//
//	────────────────────────────────────────  the input's rule
//	❯
//
// A digit in the empty input is the answer. It is not in the transcript, and
// the agent does not wait for it, so rex-tg reads the screen. When a note is
// too tall for the pane, "↓ 14 more" stands in the place of the choices, and a
// digit is then plain text in the input: no choices on the screen, no keys. So
// rex-tg makes the pane taller for a moment, to read the note and to answer it.

// sideNote is a note as it stands on the screen.
type sideNote struct {
	Head    string       `json:"head"` // "Heads up · …", in one line; tells one note from another
	Body    string       `json:"body,omitempty"`
	Choices []noteChoice `json:"choices,omitempty"`
	Cut     int          `json:"cut,omitempty"` // lines that do not fit in the pane
	Marks   []noteMark   `json:"marks,omitempty"`
}

type noteChoice struct {
	Key   string `json:"key"`
	Label string `json:"label"`
}

var (
	noteHeadRe   = regexp.MustCompile(`^ {2}(?:Heads up|You should know) · \S`)
	noteChoiceRe = regexp.MustCompile(`^(\d): (\S.*)$`)
	noteGapRe    = regexp.MustCompile(`\s{2,}`)
	noteRowRe    = regexp.MustCompile(`^ {2}\d: \S`)
	// "  Dismissed.   1: That was helpful   2: Didn't understand"
	noteRatingRe = regexp.MustCompile(`^ {2}([A-Z][^:]{0,40}\.)\s{2,}(\d: \S.*)$`)
	noteCutRe    = regexp.MustCompile(`^\s*↓ (\d+) more\s*$`)
)

// noteLines is how tall a note can be.
const noteLines = 100

// noteRows is the height of a pane that shows a whole note.
const noteRows = 130

// noteInput finds the input line of Claude Code, right below its rule, or -1.
func noteInput(lines []string) int {
	for i := len(lines) - 1; i > 0 && len(lines)-i <= composerLines; i-- {
		if strings.HasPrefix(lines[i], "❯") && strings.Count(lines[i-1], "─") >= 20 {
			return i
		}
	}
	return -1
}

// parseSideNote reads the note above the input. It is strict: the note is the
// last thing above the input's rule, so the same words in an answer of the
// agent do not count.
func parseSideNote(screen string) (sideNote, bool) {
	n, _, ok := parseNoteAt(screen)
	return n, ok
}

// aboveInput returns the lines of the screen and the number of those above the
// input's rule, without blank lines and a hint; -1 when there is no input.
func aboveInput(screen string) (lines []string, end int) {
	lines = strings.Split(strings.TrimRight(strings.ReplaceAll(screen, "\r", ""), " \t\n"), "\n")
	in := noteInput(lines)
	if in < 0 {
		return nil, -1
	}
	end = in - 1 // the rule
	skipBlank := func() {
		for end > 0 && strings.TrimSpace(lines[end-1]) == "" {
			end--
		}
	}
	skipBlank()
	// A hint on the right side, such as "◐ medium · /effort".
	if end > 0 && indent(lines[end-1]) >= 20 {
		end--
		skipBlank()
	}
	return lines, end
}

// parseNoteRating reads the question that stands for a while in the place of an
// answered note (seen live with 2.1.358), with or without a wrapped line:
//
//	Dismissed.   1: That was helpful   2: Didn't understand
//	0: Dismiss
func parseNoteRating(screen string) (sideNote, bool) {
	lines, end := aboveInput(screen)
	first := end - 1
	for first > 0 && noteRowRe.MatchString(lines[first]) {
		first--
	}
	if first < 0 {
		return sideNote{}, false
	}
	m := noteRatingRe.FindStringSubmatch(lines[first])
	if m == nil {
		return sideNote{}, false
	}
	n := sideNote{Head: m[1], Choices: noteChoices(append([]string{m[2]}, lines[first+1:end]...))}
	return n, n.choice("0") == noteDismissLabel
}

// noteChoices reads "1: Learn more   0: Dismiss". A key counts once.
func noteChoices(lines []string) (out []noteChoice) {
	seen := map[string]bool{}
	for _, l := range lines {
		for _, part := range noteGapRe.Split(strings.TrimSpace(l), -1) {
			if m := noteChoiceRe.FindStringSubmatch(part); m != nil && !seen[m[1]] {
				seen[m[1]] = true
				out = append(out, noteChoice{m[1], m[2]})
			}
		}
	}
	return out
}

// parseNoteAt also returns the number of the note's first line.
func parseNoteAt(screen string) (n sideNote, head int, ok bool) {
	lines, end := aboveInput(screen)
	if end < 0 {
		return sideNote{}, 0, false
	}
	head = -1
	for i := end - 1; i >= 0 && end-i <= noteLines; i-- {
		l := lines[i]
		if noteHeadRe.MatchString(l) {
			head = i
			break
		}
		// A note's lines are indented by two, except "↓ 14 more".
		if strings.TrimSpace(l) != "" && !strings.HasPrefix(l, "  ") && !noteCutRe.MatchString(l) {
			return sideNote{}, 0, false
		}
	}
	if head < 0 {
		return sideNote{}, 0, false
	}
	rest := lines[head:end]
	if m := noteCutRe.FindStringSubmatch(rest[len(rest)-1]); m != nil {
		n.Cut, _ = strconv.Atoi(m[1])
		rest = rest[:len(rest)-1]
	} else {
		at := len(rest)
		for at > 1 && noteRowRe.MatchString(rest[at-1]) {
			at--
		}
		n.Choices = noteChoices(rest[at:])
		rest = rest[:at]
	}
	// The head goes up to a blank line.
	i := 0
	var words []string
	for ; i < len(rest) && strings.TrimSpace(rest[i]) != ""; i++ {
		words = append(words, strings.TrimSpace(rest[i]))
	}
	n.Head = strings.Join(words, " ")
	n.Body = joinWrapped(rest[i:])
	return n, head, true
}

// joinWrapped puts the wrapped lines of paragraphs and list points together.
func joinWrapped(lines []string) string {
	var out []string
	wrap := false
	for _, l := range lines {
		t := strings.TrimSpace(l)
		switch {
		case t == "":
			wrap = false
			if len(out) > 0 && out[len(out)-1] != "" {
				out = append(out, "")
			}
			continue
		case strings.HasPrefix(t, "- "):
			out = append(out, "• "+t[2:])
		case wrap && (indent(l) > 2 || !strings.HasPrefix(out[len(out)-1], "• ")):
			out[len(out)-1] += " " + t
		default:
			out = append(out, t)
		}
		wrap = true
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// isSame tells whether both are the same note. In a low pane even the first
// lines can be cut.
func (n sideNote) isSame(o sideNote) bool {
	return n.Head == o.Head || n.Cut > 0 && strings.HasPrefix(o.Head, n.Head) || o.Cut > 0 && strings.HasPrefix(n.Head, o.Head)
}

// covers tells whether o is n as a lower pane shows it: the same text, cut.
func (n sideNote) covers(o sideNote) bool {
	flat := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	return n.Cut == 0 && len(n.Choices) > 0 && o.Cut > 0 && n.isSame(o) && strings.HasPrefix(flat(n.Body), flat(o.Body))
}

// sameText tells whether both say the same; a new color alone is no change.
func (n sideNote) sameText(o sideNote) bool {
	return n.Head == o.Head && n.Body == o.Body && n.Cut == o.Cut && slices.Equal(n.Choices, o.Choices)
}

func (n sideNote) choice(key string) string {
	for _, c := range n.Choices {
		if c.Key == key {
			return c.Label
		}
	}
	return ""
}

// text is the note as plain text, for a quote.
func (n sideNote) text() string {
	if n.Body == "" {
		return n.Head
	}
	return n.Head + "\n\n" + n.Body
}

const (
	noteChatLabel    = "Chat in main session"
	noteDismissLabel = "Dismiss"
	noteMoreLabel    = "Learn more"
)

// noteExplainWait is how long the explanation after "Learn more" can take. The
// note can be off the screen meanwhile (seen live: about a minute).
const noteExplainWait = 2 * time.Minute

// noteBodyRunes is the longest text of a note in its message.
const noteBodyRunes = 3000

func (n sideNote) html() string {
	tag, head, _ := strings.Cut(n.Head, " · ")
	runes := utf8.RuneCountInString
	out := "💡 <b>" + format.Escape(format.Redact(tag)) + "</b> · " + noteHTML(head, runes(n.Head)-runes(head), 0, n.Marks)
	if n.Body != "" {
		out += "\n\n" + noteHTML(n.Body, runes(n.text())-runes(n.Body), noteBodyRunes, n.Marks)
	}
	if n.Cut > 0 {
		out += fmt.Sprintf("\n\n<i>%d more lines do not fit in the pane on the Mac, and rex-tg could not read them yet. You can reply to this message with a question.</i>", n.Cut)
	}
	return out
}

// markup has one button per choice. The button names the note, the key, and
// the words of the choice (as a hash), so an old button never presses a key
// for something else.
func (n sideNote) markup() *telegram.InlineKeyboardMarkup {
	var rows [][]telegram.InlineKeyboardButton
	for _, c := range n.Choices {
		rows = append(rows, []telegram.InlineKeyboardButton{{Text: c.Label, CallbackData: "yk:" + c.Key + ":" + choiceHash(n.Head+c.Label)}})
	}
	if n.Cut > 0 {
		rows = append(rows, []telegram.InlineKeyboardButton{{Text: noteChatLabel, CallbackData: "yk:c:0"}})
	}
	if rows == nil {
		return nil
	}
	return &telegram.InlineKeyboardMarkup{InlineKeyboard: rows}
}

// noteRecord is the note of a topic that rex-tg sent last. It is kept in the
// store, so a restart does not send the note again.
type noteRecord struct {
	Conv   int64    `json:"conv"`
	Msg    int64    `json:"msg"` // 0 when the outcome of the send is not known
	Note   sideNote `json:"note"`
	Closed bool     `json:"closed,omitempty"`
	Missed int      `json:"missed,omitempty"` // reads in a row without the note
	Answer string   `json:"answer,omitempty"` // the choice that was pressed last
	// AnswerAt is when it was pressed, in Unix seconds.
	AnswerAt int64 `json:"answer_at,omitempty"`
	// Replied: the agent got a reply to the note, so rex-tg closes the note on
	// the Mac. Tries counts the times that this did not work.
	Replied bool `json:"replied,omitempty"`
	Tries   int  `json:"tries,omitempty"`
}

func noteKey(thread int64) string { return fmt.Sprintf("note:%d", thread) }

func (d *daemon) noteRecord(thread int64) noteRecord {
	var r noteRecord
	if v, ok, err := d.st.Get(d.ctx, noteKey(thread)); err == nil && ok {
		_ = json.Unmarshal([]byte(v), &r)
	}
	return r
}

func (d *daemon) saveNote(thread int64, r noteRecord) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return d.st.Set(d.ctx, noteKey(thread), string(b))
}

// noteWatch is what the core knows about the notes of a topic.
type noteWatch struct {
	next, until time.Time // the next read; when to stop after the last work
	busy, open  bool
}

// tickNotes reads the screens of the Claude Code sessions that can show a note
// (core): those that work, those that just stopped, and those with an open
// note.
func (d *daemon) tickNotes(now time.Time) {
	for tid := range d.trackers {
		w := d.noteWatches[tid]
		if w == nil {
			// After a start, one read finds a note that an earlier run sent.
			r := d.noteRecord(tid)
			w = &noteWatch{until: now.Add(d.timing.NoteAfter), open: r.Note.Head != "" && !r.Closed}
			d.noteWatches[tid] = w
		}
		if w.busy || now.Before(w.next) {
			continue
		}
		w.next = now.Add(d.timing.NoteCheck)
		th, err := d.st.Thread(d.ctx, tid)
		if err != nil || th.Status == store.ThreadClosed {
			delete(d.noteWatches, tid)
			continue
		}
		conv, err := d.st.Conversation(d.ctx, th.CurrentConversationID)
		if err != nil || conv.Runtime != agents.Claude {
			continue
		}
		pane, ok, err := d.st.PaneByConversation(d.ctx, conv.ID)
		if err != nil {
			continue
		}
		live := ok && pane.GoneAt.IsZero() && th.Status == store.ThreadLive
		if live && pane.State == "working" {
			w.until = now.Add(d.timing.NoteAfter)
		}
		if !w.open && (!live || now.After(w.until)) {
			continue
		}
		if now.After(w.until) {
			w.next = now.Add(5 * d.timing.NoteCheck) // only the user changes it now
		}
		w.busy = true
		d.spawn(func() {
			open := d.checkNote(th, conv, pane, live)
			d.emit(evNoteDone{thread: tid, open: open})
		})
	}
}

func (d *daemon) noteDone(e evNoteDone) {
	w := d.noteWatches[e.thread]
	switch {
	case w == nil: // tickNotes makes it, and reads the record
	case e.replied:
		w.open, w.next = true, time.Time{}
	default:
		w.busy, w.open = false, e.open
	}
}

// checkNote compares the screen with the note that was sent last, and sends or
// edits (a worker, one per topic). It reports whether a note is open.
func (d *daemon) checkNote(th store.Thread, conv store.Conversation, pane store.Pane, live bool) bool {
	mu := d.noteLock(th.ID)
	mu.Lock()
	defer mu.Unlock()
	r := d.noteRecord(th.ID)
	open := r.Note.Head != "" && !r.Closed
	if open && (!live || r.Conv != conv.ID) {
		d.closeNote(th, r)
		return false
	}
	if !live {
		return false
	}
	screen, err := d.rx.CaptureVT(d.ctx, pane.Session, pane.Block)
	if err != nil {
		return open
	}
	n, ok := readNote(screen)
	same := r.Conv == conv.ID && n.isSame(r.Note)
	if ok && same && open && r.Replied && r.Tries < noteTries && d.ownerTopic(d.ctx, th) {
		if d.dismissNote(th, &r) {
			return false
		}
	}
	explained := r.Answer == noteMoreLabel && (len(n.Choices) > 0 || n.Cut > 0)
	if ok && n.Cut > 0 && (!same || !r.Closed || r.Answer == "" || explained) {
		if same && r.Note.covers(n) {
			n = r.Note
		} else if !d.ownerTopic(d.ctx, th) {
			// A topic of an earlier owner: do not touch the pane for it.
		} else if whole, ok := d.wholeNote(th.ID, pane, n); ok {
			n = whole
		}
	}
	switch {
	case !ok && open:
		// The screen is redrawn often: one read without the note is not its end.
		r.Missed++
		waits := r.Answer == noteMoreLabel && d.now().Sub(time.Unix(r.AnswerAt, 0)) < noteExplainWait
		if waits && r.Missed == 3 {
			d.log.Info("note: off the screen after Learn more", "thread", th.ID, "screen", noteScreenShape(screen))
		}
		if r.Missed >= 3 && !waits {
			d.closeNote(th, r)
			return false
		}
		_ = d.saveNote(th.ID, r)
		return true
	case !ok:
		return false
	case same && r.Closed:
		// It was closed here, but it still stands on the screen.
		waits := r.Replied && n.Cut > 0 && r.Tries < noteTries // for the Terminal page to close
		if r.Answer != "" && !explained || len(n.Choices) == 0 && !waits && !explained {
			return false
		}
		r.Closed = false
		r.Note = sideNote{Head: n.Head} // draw it again
		fallthrough
	case same:
		if r.Missed != 0 {
			r.Missed = 0
			_ = d.saveNote(th.ID, r)
		}
		d.updateNote(th, r, n)
		return true
	case len(n.Choices) == 0 && n.Cut == 0:
		return open // not complete yet
	}
	if open {
		d.closeNote(th, r)
	}
	// Kept before the send: a send without an answer is never repeated.
	r = noteRecord{Conv: conv.ID, Note: n}
	if err := d.saveNote(th.ID, r); err != nil {
		d.log.Warn("note: save", "err", err)
		return false
	}
	m, err := d.sendPrompt(th.ChatID, th.MessageThreadID, n.html(), n.markup())
	if err != nil {
		if d.ctx.Err() == nil {
			d.log.Warn("note: send", "err", err)
		}
		return true
	}
	r.Msg = m.MessageID
	_ = d.saveNote(th.ID, r)
	d.keepNoteText(th.ID, r)
	return true
}

// noteTry counts the reads of one cut note in a taller pane.
type noteTry struct {
	text  string
	n     int
	after time.Time
}

const (
	noteTries    = 3
	noteTryAfter = 20 * time.Second
)

// noteScreenShape describes the lines above the input without their text, for
// the log: the indent and the length of each, or "rule", "cut", and "head".
func noteScreenShape(vt string) string {
	text, _ := styledText(vt)
	lines := strings.Split(strings.TrimRight(string(text), " \t\n"), "\n")
	in := noteInput(lines)
	if in < 0 {
		return fmt.Sprintf("no input line in %d lines", len(lines))
	}
	var out []string
	for i := in - 2; i >= 0 && len(out) < 12; i-- {
		l := lines[i]
		switch {
		case strings.TrimSpace(l) == "":
			out = append(out, "blank")
		case noteHeadRe.MatchString(l):
			out = append(out, "head")
		case noteCutRe.MatchString(l):
			out = append(out, "cut")
		case strings.Count(l, "─") >= 20:
			out = append(out, "rule")
		default:
			out = append(out, fmt.Sprintf("%d+%d", indent(l), utf8.RuneCountInString(strings.TrimSpace(l))))
		}
	}
	return "from the input up: " + strings.Join(out, " ")
}

// wholeNote reads a cut note in a taller pane. A note that stays cut is tried a
// few times only, because the user can see the pane change on the Mac.
func (d *daemon) wholeNote(thread int64, pane store.Pane, cut sideNote) (sideNote, bool) {
	v, _ := d.noteWhole.LoadOrStore(thread, &noteTry{})
	try := v.(*noteTry) // only used under the note's lock
	if try.text != cut.text() {
		*try = noteTry{text: cut.text()}
	}
	if try.n >= noteTries || d.now().Before(try.after) {
		return sideNote{}, false
	}
	unlock, err := d.beginPaneInput(d.ctx, pane.Session, pane.Block) // nothing is typed meanwhile
	if err != nil {
		return sideNote{}, false
	}
	defer unlock()
	back, err := d.makeTall(d.ctx, pane, noteRows)
	if errors.Is(err, errPaneInUse) {
		return sideNote{}, false
	}
	try.n, try.after = try.n+1, d.now().Add(noteTryAfter)
	if err != nil {
		d.log.Warn("note: make the pane taller", "err", err)
		return sideNote{}, false
	}
	defer back()
	return d.waitWholeNote(pane, cut)
}

// waitWholeNote reads the screen of a pane that just got taller, until Claude
// Code has drawn the note again with its choices.
func (d *daemon) waitWholeNote(pane store.Pane, cut sideNote) (sideNote, bool) {
	for deadline := time.Now().Add(d.timing.NoteKeyWait); time.Now().Before(deadline); {
		if !sleepCtx(d.ctx, d.timing.VimPoll) {
			break
		}
		screen, err := d.rx.CaptureVT(d.ctx, pane.Session, pane.Block)
		if err != nil {
			continue
		}
		if n, ok := readNote(screen); ok && n.covers(cut) {
			return n, true
		}
	}
	return sideNote{}, false
}

// updateNote edits the message when the screen shows something new.
func (d *daemon) updateNote(th store.Thread, r noteRecord, n sideNote) {
	if len(n.Choices) == 0 && n.Cut == 0 {
		n.Body, n.Marks = r.Note.Body, r.Note.Marks // "One moment…": keep the text, without buttons
	}
	if n.sameText(r.Note) || r.Msg == 0 {
		return
	}
	r.Note, r.Closed = n, false
	if len(n.Choices) > 0 || n.Cut > 0 {
		r.Answer = ""
	}
	if err := d.editNote(th, r.Msg, n.html(), n.markup()); err != nil {
		return // the next read tries again
	}
	_ = d.saveNote(th.ID, r)
	d.keepNoteText(th.ID, r)
}

// closeNote takes the buttons away and says how the note ended.
func (d *daemon) closeNote(th store.Thread, r noteRecord) {
	r.Closed = true
	_ = d.saveNote(th.ID, r)
	if r.Msg == 0 {
		return
	}
	end := "✖ Closed"
	if r.Answer != "" {
		end = "✅ " + format.Escape(r.Answer)
	} else if r.Replied {
		// Something else can only hide the note. Without an answer in the
		// record, it opens again when it is back.
		end = "✅ " + noteChatLabel
	}
	n := r.Note
	n.Cut = 0
	_ = d.editNote(th, r.Msg, n.html()+"\n\n"+end, nil)
}

func (d *daemon) editNote(th store.Thread, msg int64, html string, markup *telegram.InlineKeyboardMarkup) error {
	err := d.snd.Call(sender.PriorityAlert, func(ctx context.Context, tg *telegram.Client) error {
		_, err := tg.EditMessageText(telegram.WithSource(ctx, "note"), telegram.EditMessageTextParams{
			ChatID: th.ChatID, MessageID: msg, Text: html, ParseMode: "HTML", ReplyMarkup: markup})
		if telegram.Classify(err) == telegram.ClassNotModified {
			return nil
		}
		return err
	})
	if err != nil && d.ctx.Err() == nil {
		d.log.Debug("note: edit", "err", err)
	}
	return err
}

// noteLock keeps the reads of a topic's note and the answers to it apart.
func (d *daemon) noteLock(thread int64) *sync.Mutex {
	mu, _ := d.noteLocks.LoadOrStore(thread, &sync.Mutex{})
	return mu.(*sync.Mutex)
}

// noteButton answers a note from Telegram (core).
func (d *daemon) noteButton(cb *telegram.CallbackQuery, parts []string) {
	th, ok := d.threadOfMessage(cb.Message)
	if !ok || len(parts) != 2 {
		d.answerCallback(cb.ID, "This topic is closed.", false)
		return
	}
	key, hash, msg := parts[0], parts[1], cb.Message.MessageID
	d.spawn(func() {
		text, isErr := d.answerNote(th, msg, key, hash)
		d.answerCallback(cb.ID, text, isErr)
	})
}

const (
	noteChatHelp = "Reply to this message with your question. It goes to the main session together with the note."
	noteExpired  = "This note has expired."
)

// answerNote presses the digit of a choice, when that very note with that very
// choice is on the screen and the input is empty (a worker).
func (d *daemon) answerNote(th store.Thread, msg int64, key, hash string) (text string, isErr bool) {
	if key == "c" {
		return noteChatHelp, true
	}
	mu := d.noteLock(th.ID)
	mu.Lock()
	defer mu.Unlock()
	r := d.noteRecord(th.ID)
	label := r.Note.choice(key)
	if r.Msg != msg || r.Closed || label == "" || choiceHash(r.Note.Head+label) != hash {
		return noteExpired, true
	}
	if label == noteChatLabel {
		// On the Mac this puts the note in the input. A reply does the same
		// here, and leaves the input alone.
		return noteChatHelp, true
	}
	_, text, out := d.chooseNote(th, r, func(n sideNote) (string, string) {
		if n.choice(key) != label {
			return "", ""
		}
		return key, label
	})
	if out != noteTaken {
		return text, true
	}
	r.Answer, r.AnswerAt, r.Replied, r.Missed = label, d.now().Unix(), false, 0
	r.Note.Choices = nil      // its buttons are used
	d.noteWhole.Delete(th.ID) // what comes next can look the same in a low pane
	_ = d.saveNote(th.ID, r)
	_ = d.editNote(th, r.Msg, r.Note.html()+"\n\n✅ "+format.Escape(label), nil)
	return "Sent: " + label, false
}

// noteOutcome is what came of a try to answer a note.
type noteOutcome int

const (
	noteTaken  noteOutcome = iota
	noteWaits              // no key was pressed; it can work later
	noteFailed             // the note did not take the key, or never fits in the pane
	noteUnsure             // a key was pressed, and nobody knows what it did
)

// chooseNote presses the digit of a choice, when the note of r is on the screen
// and the input is empty (a worker, under the note's lock). pick returns the key
// and the label of the choice, or "" when the note does not have it; the key
// comes right after it. n is the note as it was then; text says why no key was
// taken.
func (d *daemon) chooseNote(th store.Thread, r noteRecord, pick func(sideNote) (key, label string)) (n sideNote, text string, out noteOutcome) {
	f, pane, err := d.facts(d.ctx, th)
	if err != nil {
		return n, "Not sent: Rex is not reachable.", noteWaits
	}
	if ok, reason := inbound.Check(inbound.ActText, f); !ok {
		return n, "Not sent: " + reason + ".", noteWaits
	}
	if r.Conv != pane.ConversationID {
		return n, noteExpired, noteWaits
	}
	unlock, err := d.beginPaneInput(d.ctx, pane.Session, pane.Block)
	if err != nil {
		return n, "Not sent: " + err.Error() + ".", noteWaits
	}
	defer unlock()
	const unread = "Could not read the screen."
	const draft = "Not sent: the input on the Mac has text in it. Send or clear it first."
	const noFit = "Not sent: the note does not fit in the pane on the Mac."
	vt, err := d.rx.CaptureVT(d.ctx, pane.Session, pane.Block)
	if err != nil {
		return n, unread, noteWaits
	}
	if cut, ok := readNote(vt); ok && cut.Cut > 0 && cut.isSame(r.Note) {
		if composerDraft(agents.Claude, vt) {
			return n, draft, noteWaits
		}
		// The choices are not on the screen: show them, for the answer.
		back, err := d.makeTall(d.ctx, pane, noteRows)
		if errors.Is(err, errPaneInUse) {
			return n, "Not sent: " + err.Error() + ".", noteWaits
		}
		if err != nil {
			d.log.Warn("note: make the pane taller", "err", err)
			return n, noFit, noteFailed
		}
		defer back()
		if _, ok := d.waitWholeNote(pane, cut); !ok {
			return n, noFit, noteFailed
		}
		if vt, err = d.rx.CaptureVT(d.ctx, pane.Session, pane.Block); err != nil {
			return n, unread, noteWaits
		}
	}
	n, ok := readNote(vt)
	if !ok || !n.isSame(r.Note) {
		return n, noteExpired, noteWaits
	}
	if composerDraft(agents.Claude, vt) {
		return n, draft, noteWaits
	}
	key, label := pick(n)
	if key == "" {
		if n.Cut == 0 && len(n.Choices) > 0 {
			return n, noteExpired, noteFailed // the note is whole: waiting does not help
		}
		return n, noteExpired, noteWaits
	}
	vim, err := d.pressNoteVim(th, pane, key, label, parseSideNote)
	switch {
	case err == nil:
		return n, "", noteTaken
	case errors.Is(err, errNoteUnread):
		return n, "Not confirmed: " + err.Error() + ".", noteUnsure
	case errors.Is(err, errNoteKey), errors.Is(err, errNoteStopped):
		return n, "Not sent: " + err.Error() + ".", noteUnsure
	case vim, errors.Is(err, errNoteSwallowed), errors.Is(err, errNoteNotTaken):
		return n, "Not sent: " + err.Error() + ".", noteFailed
	}
	return n, "Not sent: " + err.Error() + ".", noteWaits
}

// answerRating presses a choice of the question after an answered note, when it
// is on the screen and the input is empty (a worker). It returns "" when it
// worked. The question belongs to no message in Telegram: only the Terminal
// page offers it.
func (d *daemon) answerRating(th store.Thread, pane store.Pane, key, label string) string {
	mu := d.noteLock(th.ID)
	mu.Lock()
	defer mu.Unlock()
	f, now, err := d.facts(d.ctx, th)
	if err != nil {
		return "Not sent: Rex is not reachable."
	}
	if ok, reason := inbound.Check(inbound.ActText, f); !ok {
		return "Not sent: " + reason + "."
	}
	if now.ID != pane.ID || now.ConversationID != pane.ConversationID {
		return "Not sent: the agent session changed."
	}
	unlock, err := d.beginPaneInput(d.ctx, pane.Session, pane.Block)
	if err != nil {
		return "Not sent: " + err.Error() + "."
	}
	defer unlock()
	vt, err := d.rx.CaptureVT(d.ctx, pane.Session, pane.Block)
	if err != nil {
		return "Could not read the screen."
	}
	text, _ := styledText(vt)
	if n, ok := parseNoteRating(string(text)); !ok || n.choice(key) != label {
		return noteExpired
	}
	if composerDraft(agents.Claude, vt) {
		return "Not sent: the input on the Mac has text in it. Send or clear it first."
	}
	switch _, err := d.pressNoteVim(th, pane, key, label, parseNoteRating); {
	case err == nil:
		return ""
	case errors.Is(err, errNoteUnread):
		return "Not confirmed: " + err.Error() + "."
	default:
		return "Not sent: " + err.Error() + "."
	}
}

// dismissNote closes a note on the Mac after the agent got a reply to it, as
// "Chat in main session" does there (a worker, under the note's lock). It
// reports whether the note is closed. A draft in the input, or an open Terminal
// page over a cut note, only delays it: the next read tries again.
func (d *daemon) dismissNote(th store.Thread, r *noteRecord) bool {
	tries := r.Tries
	n, text, out := d.chooseNote(th, *r, func(n sideNote) (string, string) {
		for _, c := range n.Choices {
			if c.Label == noteDismissLabel {
				// Kept before the key: when rex-tg stops now, nobody knows
				// what the key did, and it is not pressed again.
				r.Tries = noteTries
				if err := d.saveNote(th.ID, *r); err != nil {
					return "", ""
				}
				return c.Key, c.Label
			}
		}
		return "", ""
	})
	switch out {
	case noteTaken:
		r.Note, r.Answer = n, noteChatLabel // whole, also when it did not fit before
		d.closeNote(th, *r)
		d.keepNoteText(th.ID, *r)
		return true
	case noteWaits:
		if r.Tries != tries {
			r.Tries = tries
			_ = d.saveNote(th.ID, *r)
		}
		return false
	case noteUnsure:
		r.Tries = noteTries
	default:
		r.Tries = tries + 1
	}
	if d.ctx.Err() == nil {
		d.log.Info("note: not closed after a reply", "thread", th.ID, "tries", r.Tries, "why", text)
		_ = d.saveNote(th.ID, *r)
	}
	return false
}

// A reply to a note keeps the number of the note's message until the agent got
// the reply: note_reply:<update>. So a restart in between does not lose it.

const noteReplyPrefix = "note_reply:"

func noteReplyKey(update int64) string {
	return noteReplyPrefix + strconv.FormatInt(max(update, -update), 10)
}

type noteReply struct {
	At  int64 `json:"at"`
	Msg int64 `json:"msg"`
}

// keepNoteReply remembers that an update replies to a note (core).
func (d *daemon) keepNoteReply(update int64, m *telegram.Message, th store.Thread) {
	if d.noteQuote(m, th) != "" {
		d.setNoteReply(update, m.ReplyToMessage.MessageID)
	}
}

func (d *daemon) setNoteReply(update, msg int64) {
	b, err := json.Marshal(noteReply{At: d.now().Unix(), Msg: msg})
	if err == nil {
		err = d.st.Set(d.ctx, noteReplyKey(update), string(b))
	}
	if err != nil {
		d.log.Warn("note: keep a reply", "err", err)
	}
}

func (d *daemon) noteReplyOf(update int64) (msg int64) {
	var p noteReply
	if v, ok, err := d.st.Get(d.ctx, noteReplyKey(update)); err == nil && ok {
		_ = json.Unmarshal([]byte(v), &p)
	}
	return p.Msg
}

// joinNoteReplies gives a joined message the newest note that its parts reply
// to (core).
func (d *daemon) joinNoteReplies(updates []int64) {
	newest := int64(0)
	for _, u := range updates {
		newest = max(newest, d.noteReplyOf(u))
	}
	if newest > d.noteReplyOf(updates[0]) {
		d.setNoteReply(updates[0], newest)
	}
}

// resumeNoteReplies finds the replies that the agent got right before rex-tg
// stopped, when their notes did not know it yet (at the start).
func (d *daemon) resumeNoteReplies() {
	keys, err := d.st.KeysWithPrefix(d.ctx, noteReplyPrefix)
	if err != nil {
		d.log.Warn("note: list the replies", "err", err)
		return
	}
	for _, k := range keys {
		update, err := strconv.ParseInt(strings.TrimPrefix(k, noteReplyPrefix), 10, 64)
		if err != nil {
			continue
		}
		for _, row := range []int64{update, -update} { // a row that rex-tg made has a negative number
			if in, ok, err := d.st.InboundByID(d.ctx, row); err == nil && ok && in.State == store.InboundDelivered {
				d.noteReplied(in.ThreadID, in)
			}
		}
	}
}

// noteReplied runs after the agent got a message (core). When it was a reply to
// the note of the topic, the note closes on the Mac too.
func (d *daemon) noteReplied(thread int64, in store.Inbound) {
	if !inbound.HasReply(in.Body) {
		return
	}
	msg := d.noteReplyOf(in.UpdateID)
	if msg == 0 {
		return
	}
	d.spawn(func() {
		mu := d.noteLock(thread)
		mu.Lock()
		r := d.noteRecord(thread)
		var err error
		current := r.Msg == msg && !(r.Closed && r.Answer != "")
		if current {
			r.Replied, r.Tries = true, 0
			err = d.saveNote(thread, r)
		}
		mu.Unlock()
		if err != nil {
			d.log.Warn("note: save", "err", err)
			return
		}
		_ = d.st.Delete(d.ctx, noteReplyKey(in.UpdateID))
		if current {
			d.emit(evNoteDone{thread: thread, replied: true})
		}
	})
}

var (
	errNoteSwallowed = errors.New("the agent did not take the key")
	errNoteUnread    = errors.New("the key was pressed, but the screen could not be read. Look at the pane")
	errNoteNotTaken  = errors.New("the note did not take the answer")
	errNoteKey       = errors.New("could not press the key")
	errNoteStopped   = errors.New("rex-tg is stopping")
)

func (d *daemon) noteKeyPress(th store.Thread, pane store.Pane, key string) error {
	if err := d.deliveryCheck(d.ctx, th.ID, 0, pane); err != nil {
		return err
	}
	if err := d.rx.SendKeys(d.ctx, pane.Session, pane.Block, key); err != nil {
		d.log.Warn("note: send key", "err", err)
		return errNoteKey
	}
	return nil
}

// pressNoteVim is pressNote, also when vim's NORMAL mode took the digit.
func (d *daemon) pressNoteVim(th store.Thread, pane store.Pane, key, label string, read noteReader) (vim bool, err error) {
	err = d.pressNote(th, pane, key, label, read)
	if !errors.Is(err, errNoteSwallowed) {
		return false, err
	}
	// The digit left no trace. "h" uses up a count, and "i" starts INSERT; both
	// change nothing in an empty input.
	for _, k := range []string{"h", "i"} {
		if err = d.noteKeyPress(th, pane, k); err != nil {
			return true, err
		}
	}
	if !sleepCtx(d.ctx, 5*d.timing.VimPoll) {
		return true, errNoteStopped
	}
	return true, d.pressNote(th, pane, key, label, read)
}

// noteReader finds a note's choices in the text of the screen.
type noteReader func(screen string) (sideNote, bool)

// pressNote presses a digit and waits until the choice has left the screen.
// The plugin takes the digit a moment after Claude Code shows it in the input.
// A digit that stays there is removed, or it would start the user's next
// message.
func (d *daemon) pressNote(th store.Thread, pane store.Pane, key, label string, read noteReader) error {
	if err := d.noteKeyPress(th, pane, key); err != nil {
		return err
	}
	input, seen := "", false
	for deadline := time.Now().Add(d.timing.NoteKeyWait); time.Now().Before(deadline); {
		if !sleepCtx(d.ctx, d.timing.VimPoll) {
			return errNoteStopped
		}
		screen, err := d.rx.Capture(d.ctx, pane.Session, pane.Block)
		if err != nil {
			continue
		}
		if n, ok := read(screen); !ok || n.choice(key) != label {
			return nil
		}
		lines := strings.Split(strings.TrimRight(screen, " \t\n"), "\n")
		input = strings.TrimSpace(strings.TrimPrefix(lines[noteInput(lines)], "❯"))
		seen = true
	}
	if !seen { // the digit may have worked: press nothing more
		return errNoteUnread
	}
	switch input {
	case "":
		return errNoteSwallowed
	case key:
		_ = d.noteKeyPress(th, pane, "backspace")
	}
	return errNoteNotTaken
}

// The text of a note, for replies to its message: also to an old one.

func noteTextKey(thread, msg int64) string { return fmt.Sprintf("note_text:%d:%d", thread, msg) }

type noteText struct {
	At   int64  `json:"at"`
	Text string `json:"text"`
}

const noteTextAge = 30 * 24 * time.Hour

func (d *daemon) keepNoteText(thread int64, r noteRecord) {
	if r.Msg == 0 {
		return
	}
	b, err := json.Marshal(noteText{At: d.now().Unix(), Text: r.Note.text()})
	if err == nil {
		err = d.st.Set(d.ctx, noteTextKey(thread, r.Msg), string(b))
	}
	if err != nil {
		d.log.Warn("note: keep its text", "err", err)
	}
}

// noteQuote is the whole note that a message replies to, or "".
func (d *daemon) noteQuote(m *telegram.Message, th store.Thread) string {
	if m.ReplyToMessage == nil {
		return ""
	}
	v, ok, err := d.st.Get(d.ctx, noteTextKey(th.ID, m.ReplyToMessage.MessageID))
	var t noteText
	if err != nil || !ok || json.Unmarshal([]byte(v), &t) != nil {
		return ""
	}
	return t.Text
}

func (d *daemon) pruneNotes(now time.Time) {
	keys, err := d.st.KeysWithPrefix(d.ctx, "note_text:")
	if err != nil {
		return
	}
	replies, err := d.st.KeysWithPrefix(d.ctx, noteReplyPrefix)
	if err != nil {
		return
	}
	for _, k := range append(keys, replies...) {
		var t noteText
		if v, ok, err := d.st.Get(d.ctx, k); err == nil && ok && json.Unmarshal([]byte(v), &t) == nil && now.Sub(time.Unix(t.At, 0)) > noteTextAge {
			_ = d.st.Delete(d.ctx, k)
		}
	}
}

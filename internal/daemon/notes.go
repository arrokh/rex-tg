package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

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
	lines := strings.Split(strings.TrimRight(strings.ReplaceAll(screen, "\r", ""), " \t\n"), "\n")
	in := noteInput(lines)
	if in < 0 {
		return sideNote{}, false
	}
	end := in - 1 // the rule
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
	head := -1
	for i := end - 1; i >= 0 && end-i <= noteLines; i-- {
		l := lines[i]
		if noteHeadRe.MatchString(l) {
			head = i
			break
		}
		// A note's lines are indented by two, except "↓ 14 more".
		if strings.TrimSpace(l) != "" && !strings.HasPrefix(l, "  ") && !noteCutRe.MatchString(l) {
			return sideNote{}, false
		}
	}
	if head < 0 {
		return sideNote{}, false
	}
	var n sideNote
	rest := lines[head:end]
	if m := noteCutRe.FindStringSubmatch(rest[len(rest)-1]); m != nil {
		n.Cut, _ = strconv.Atoi(m[1])
		rest = rest[:len(rest)-1]
	} else {
		at := len(rest)
		for at > 1 && noteRowRe.MatchString(rest[at-1]) {
			at--
		}
		seen := map[string]bool{}
		for _, l := range rest[at:] {
			for _, part := range noteGapRe.Split(strings.TrimSpace(l), -1) {
				if m := noteChoiceRe.FindStringSubmatch(part); m != nil && !seen[m[1]] {
					seen[m[1]] = true
					n.Choices = append(n.Choices, noteChoice{m[1], m[2]})
				}
			}
		}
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
	return n, true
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

const noteChatLabel = "Chat in main session"

func (n sideNote) html() string {
	tag, head, _ := strings.Cut(n.Head, " · ")
	out := "💡 <b>" + format.Escape(format.Redact(tag)) + "</b> · " + format.Escape(format.Redact(head))
	if n.Body != "" {
		out += "\n\n" + format.Escape(format.Truncate(format.Redact(n.Body), 3000))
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
	if w := d.noteWatches[e.thread]; w != nil {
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
	screen, err := d.rx.Capture(d.ctx, pane.Session, pane.Block)
	if err != nil {
		return open
	}
	n, ok := parseSideNote(screen)
	same := r.Conv == conv.ID && n.isSame(r.Note)
	if ok && n.Cut > 0 && (!same || !r.Closed || r.Answer == "") {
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
		if r.Missed++; r.Missed >= 3 {
			d.closeNote(th, r)
			return false
		}
		_ = d.saveNote(th.ID, r)
		return true
	case !ok:
		return false
	case same && r.Closed:
		// It was closed here, but it still stands on the screen.
		if r.Answer != "" || len(n.Choices) == 0 {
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
		screen, err := d.rx.Capture(d.ctx, pane.Session, pane.Block)
		if err != nil {
			continue
		}
		if n, ok := parseSideNote(screen); ok && n.covers(cut) {
			return n, true
		}
	}
	return sideNote{}, false
}

// updateNote edits the message when the screen shows something new.
func (d *daemon) updateNote(th store.Thread, r noteRecord, n sideNote) {
	if len(n.Choices) == 0 && n.Cut == 0 {
		n.Body = r.Note.Body // "One moment…": keep the text, without buttons
	}
	was, _ := json.Marshal(r.Note)
	if is, _ := json.Marshal(n); string(was) == string(is) || r.Msg == 0 {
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
	f, pane, err := d.facts(d.ctx, th)
	if err != nil {
		return "Not sent: Rex is not reachable.", true
	}
	if ok, reason := inbound.Check(inbound.ActText, f); !ok {
		return "Not sent: " + reason + ".", true
	}
	unlock, err := d.beginPaneInput(d.ctx, pane.Session, pane.Block)
	if err != nil {
		return "Not sent: " + err.Error() + ".", true
	}
	defer unlock()
	vt, err := d.rx.CaptureVT(d.ctx, pane.Session, pane.Block)
	if err != nil {
		return "Could not read the screen.", true
	}
	if n, ok := parseSideNote(vtSequence.ReplaceAllString(vt, "")); ok && r.Note.covers(n) {
		// The choices are not on the screen: show them, for the answer.
		back, err := d.makeTall(d.ctx, pane, noteRows)
		if errors.Is(err, errPaneInUse) {
			return "Not sent: " + err.Error() + ".", true
		}
		if err != nil {
			d.log.Warn("note: make the pane taller", "err", err)
			return "Not sent: the note does not fit in the pane on the Mac.", true
		}
		defer back()
		if _, ok := d.waitWholeNote(pane, n); !ok {
			return "Not sent: the note does not fit in the pane on the Mac.", true
		}
		if vt, err = d.rx.CaptureVT(d.ctx, pane.Session, pane.Block); err != nil {
			return "Could not read the screen.", true
		}
	}
	n, ok := parseSideNote(vtSequence.ReplaceAllString(vt, ""))
	if !ok || r.Conv != pane.ConversationID || n.Head != r.Note.Head || n.choice(key) != label {
		return noteExpired, true
	}
	if composerDraft(agents.Claude, vt) {
		return "Not sent: the input on the Mac has text in it. Send or clear it first.", true
	}
	err = d.pressNote(th, pane, key, label)
	if errors.Is(err, errNoteSwallowed) {
		// The digit left no trace: vim's NORMAL mode took it. "h" uses up a
		// count, and "i" starts INSERT; both change nothing in an empty input.
		for _, k := range []string{"h", "i"} {
			if err = d.noteKeyPress(th, pane, k); err != nil {
				return "Not sent: " + err.Error() + ".", true
			}
		}
		if !sleepCtx(d.ctx, 5*d.timing.VimPoll) {
			return "Not sent: rex-tg is stopping.", true
		}
		err = d.pressNote(th, pane, key, label)
	}
	if errors.Is(err, errNoteUnread) {
		return "Not confirmed: " + err.Error() + ".", true
	}
	if err != nil {
		return "Not sent: " + err.Error() + ".", true
	}
	r.Answer = label
	r.Note.Choices = nil      // its buttons are used
	d.noteWhole.Delete(th.ID) // what comes next can look the same in a low pane
	_ = d.saveNote(th.ID, r)
	_ = d.editNote(th, r.Msg, r.Note.html()+"\n\n✅ "+format.Escape(label), nil)
	return "Sent: " + label, false
}

var (
	errNoteSwallowed = errors.New("the agent did not take the key")
	errNoteUnread    = errors.New("the key was pressed, but the screen could not be read. Look at the pane")
	errNoteNotTaken  = errors.New("the note did not take the answer")
)

func (d *daemon) noteKeyPress(th store.Thread, pane store.Pane, key string) error {
	if err := d.deliveryCheck(d.ctx, th.ID, 0, pane); err != nil {
		return err
	}
	if err := d.rx.SendKeys(d.ctx, pane.Session, pane.Block, key); err != nil {
		d.log.Warn("note: send key", "err", err)
		return errors.New("could not press the key")
	}
	return nil
}

// pressNote presses a digit and waits until the choice has left the screen.
// The plugin takes the digit a moment after Claude Code shows it in the input.
// A digit that stays there is removed, or it would start the user's next
// message.
func (d *daemon) pressNote(th store.Thread, pane store.Pane, key, label string) error {
	if err := d.noteKeyPress(th, pane, key); err != nil {
		return err
	}
	input, read := "", false
	for deadline := time.Now().Add(d.timing.NoteKeyWait); time.Now().Before(deadline); {
		if !sleepCtx(d.ctx, d.timing.VimPoll) {
			return errors.New("rex-tg is stopping")
		}
		screen, err := d.rx.Capture(d.ctx, pane.Session, pane.Block)
		if err != nil {
			continue
		}
		if n, ok := parseSideNote(screen); !ok || n.choice(key) != label {
			return nil
		}
		lines := strings.Split(strings.TrimRight(screen, " \t\n"), "\n")
		input = strings.TrimSpace(strings.TrimPrefix(lines[noteInput(lines)], "❯"))
		read = true
	}
	if !read { // the digit may have worked: press nothing more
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
	for _, k := range keys {
		var t noteText
		if v, ok, err := d.st.Get(d.ctx, k); err == nil && ok && json.Unmarshal([]byte(v), &t) == nil && now.Sub(time.Unix(t.At, 0)) > noteTextAge {
			_ = d.st.Delete(d.ctx, k)
		}
	}
}

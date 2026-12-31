package miniapp

import (
	"encoding/json"
	"errors"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// The Annotate page shows the agent's answers in a topic, newest first, ten
// at a time. The owner adds notes to parts of them; the page joins the notes
// into one message. Current pages submit through a one-time, page-bound action.
// A keyboard page needs its current key and the owner's verified Tailscale
// login; a signed page needs fresh Telegram init data. A draft alone sends
// nothing. Legacy web_app_data drafts remain supported for old open pages.

// annotatePage is how many answers one request returns.
const annotatePage = 10

// maxDraftBytes is the longest draft.
const maxDraftBytes = 16000

// AnnotateList is one request's answers.
type AnnotateList struct {
	Title string         `json:"title"`
	Items []AnnotateItem `json:"items"`
	More  bool           `json:"more"` // older answers exist
}

// AnnotateItem is one answer, rendered.
type AnnotateItem struct {
	ID           int64  `json:"id"`
	At           string `json:"at"` // "Jan 2 15:04"
	HTML         string `json:"html"`
	Bookmarkable bool   `json:"bookmarkable"`
	Bookmarked   bool   `json:"bookmarked"`
}

// AnswerBookmarkResult is the result of saving an Annotate answer.
type AnswerBookmarkResult struct {
	Saved   bool `json:"bookmarked"`
	Created bool `json:"created"`
}

// launchPage answers a keyboard button: the page to open (launch.go).
func (s *Server) launchPage(w http.ResponseWriter, r *http.Request) {
	if !s.allowed(w, r) {
		return
	}
	if s.launch == nil {
		http.Error(w, `{"error":"The buttons' pages are off."}`, http.StatusNotFound)
		return
	}
	q := r.URL.Query()
	view := q.Get("go")
	switch view {
	case ViewPanel, ViewScreen, ViewFiles, ViewChanges, ViewProject, ViewConfig, ViewAnnotate, ViewTemplates, ViewBookmarks:
	default:
		http.Error(w, `{"error":"This button is not known."}`, http.StatusBadRequest)
		return
	}
	if q.Has("conv") {
		if view != ViewAnnotate {
			http.Error(w, `{"error":"This button is not known."}`, http.StatusBadRequest)
			return
		}
		thread, threadOK := positiveLaunchID(q, "t")
		conv, convOK := positiveLaunchID(q, "conv")
		if !threadOK || !convOK {
			http.Error(w, `{"error":"This button is not known."}`, http.StatusBadRequest)
			return
		}
		exact, ok := s.launch.(ExactAnnotateLauncher)
		if !ok {
			http.Error(w, `{"error":"Could not verify this session. Try again."}`, http.StatusServiceUnavailable)
			return
		}
		result, err := exact.LaunchAnnotateExact(r.Context(), thread, conv)
		switch {
		case errors.Is(err, ErrStaleAnnotateBinding):
			http.Error(w, `{"error":"This session changed. Refresh the Board."}`, http.StatusConflict)
		case err != nil:
			http.Error(w, `{"error":"Could not verify this session. Try again."}`, http.StatusServiceUnavailable)
		default:
			_ = json.NewEncoder(w).Encode(result)
		}
		return
	}
	var thread int64
	if t := q.Get("t"); t != "" {
		n, err := strconv.ParseInt(t, 10, 64)
		if err != nil || n <= 0 {
			http.Error(w, `{"error":"This button is not known."}`, http.StatusBadRequest)
			return
		}
		thread = n
	}
	_ = json.NewEncoder(w).Encode(s.launch.Launch(r.Context(), view, thread))
}

func positiveLaunchID(q url.Values, name string) (int64, bool) {
	values, ok := q[name]
	if !ok || len(values) != 1 || values[0] == "" {
		return 0, false
	}
	for _, digit := range values[0] {
		if digit < '0' || digit > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseInt(values[0], 10, 64)
	return n, err == nil && n > 0
}

// annotateList answers the answers of an Annotate page.
func (s *Server) annotateList(w http.ResponseWriter, r *http.Request) {
	if !s.allowed(w, r) {
		return
	}
	p, ok := s.loadKind(w, r, KindAnnotate)
	if !ok {
		return
	}
	if s.annot == nil {
		http.Error(w, `{"error":"Annotate is off."}`, http.StatusNotFound)
		return
	}
	var before int64
	if b := r.URL.Query().Get("before"); b != "" {
		n, err := strconv.ParseInt(b, 10, 64)
		if err != nil || n <= 0 {
			http.Error(w, `{"error":"This list is not valid."}`, http.StatusBadRequest)
			return
		}
		before = n
	}
	out, err := s.renderAnnotateList(r, p, before)
	if err != nil {
		http.Error(w, `{"error":"Could not read the answers. Try again."}`, http.StatusServiceUnavailable)
		return
	}
	_ = json.NewEncoder(w).Encode(out)
}

func (s *Server) renderAnnotateList(r *http.Request, p Page, before int64) (AnnotateList, error) {
	items, more, err := s.annot.Answers(r.Context(), p.Thread, p.Conv, before, annotatePage)
	if err != nil {
		return AnnotateList{}, err
	}
	out := AnnotateList{Title: p.Title, Items: make([]AnnotateItem, 0, len(items)), More: more}
	for _, it := range items {
		body := ""
		if it.Plain {
			body = RenderPlain(separateListPoints(it.Markdown))
		} else {
			body = RenderAnswer(separateListPoints(it.Markdown))
		}
		out.Items = append(out.Items, AnnotateItem{
			ID: it.ID, At: it.At.Local().Format("Jan 2 15:04"), HTML: body,
			Bookmarkable: it.Bookmarkable, Bookmarked: it.Bookmarked,
		})
	}
	return out, nil
}

// annotateDraft keeps a draft for an older Annotate page. It sends nothing:
// that page then gives the draft's id to Telegram through sendData.
func (s *Server) annotateDraft(w http.ResponseWriter, r *http.Request) {
	if !s.allowed(w, r) {
		return
	}
	p, ok := s.loadKind(w, r, KindAnnotate)
	if !ok {
		return
	}
	if s.annot == nil {
		http.Error(w, `{"error":"Annotate is off."}`, http.StatusNotFound)
		return
	}
	if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		http.Error(w, `{"error":"Send JSON."}`, http.StatusUnsupportedMediaType)
		return
	}
	var body struct {
		Text string `json:"text"`
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, 4*maxDraftBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		http.Error(w, `{"error":"These notes are not valid."}`, http.StatusBadRequest)
		return
	}
	switch {
	case strings.TrimSpace(body.Text) == "":
		http.Error(w, `{"error":"Write a note first."}`, http.StatusBadRequest)
		return
	case len(body.Text) > maxDraftBytes || !utf8.ValidString(body.Text) || strings.ContainsRune(body.Text, 0):
		http.Error(w, `{"error":"These notes are too long. Send fewer, or shorter ones."}`, http.StatusBadRequest)
		return
	}
	id, err := s.annot.SaveDraft(r.Context(), p.Thread, p.Conv, body.Text)
	if err != nil {
		http.Error(w, `{"error":"Could not keep the notes. Try again."}`, http.StatusServiceUnavailable)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]string{"draft": id})
}

// annotateBookmark saves one answer's complete snapshot to global Bookmarks.
// A signed page needs fresh Telegram init data; a keyboard page needs the
// owner's verified Tailscale login.
func (s *Server) annotateBookmark(w http.ResponseWriter, r *http.Request) {
	if !s.allowed(w, r) {
		return
	}
	if !s.canSendBoundMessage(r) {
		http.Error(w, `{"error":"Saving bookmarks requires fresh Telegram data, or a verified owner Tailscale login for keyboard launches."}`, http.StatusForbidden)
		return
	}
	p, ok := s.loadKind(w, r, KindAnnotate)
	if !ok {
		return
	}
	if p.Thread <= 0 || p.Conv <= 0 || s.annot == nil {
		http.Error(w, `{"error":"This Annotate page cannot save answers."}`, http.StatusBadRequest)
		return
	}
	if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		http.Error(w, `{"error":"Send JSON."}`, http.StatusUnsupportedMediaType)
		return
	}
	var body struct {
		Answer int64 `json:"answer"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		http.Error(w, `{"error":"This answer bookmark is not valid."}`, http.StatusBadRequest)
		return
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF || body.Answer <= 0 {
		http.Error(w, `{"error":"This answer bookmark is not valid."}`, http.StatusBadRequest)
		return
	}
	result, err := s.annot.BookmarkAnswer(r.Context(), p.Thread, p.Conv, body.Answer)
	if err != nil {
		http.Error(w, `{"error":"Could not save this answer. Try again."}`, http.StatusServiceUnavailable)
		return
	}
	if !result.Saved {
		http.Error(w, `{"error":"This answer is no longer available to save."}`, http.StatusNotFound)
		return
	}
	_ = json.NewEncoder(w).Encode(result)
}

// SessionNow is the agent session that a topic has now, and the topic's name.
type SessionNow func(thread int64) (conv int64, topic string, ok bool)

// WithSessionNow lets the notes on files and changes follow their topic.
func (s *Server) WithSessionNow(now SessionNow) *Server {
	s.sessionNow = now
	return s
}

// notesTo is where the notes of a page go: a session of its topic, or 0 for a
// page that takes no notes. Answers belong to the session that wrote them.
// Files and changes belong to the topic: their notes go to the session that it
// has now, also from a page that was made for an earlier one, or before pages
// knew their session.
func (s *Server) notesTo(p Page) (conv int64, topic string) {
	if p.Thread <= 0 {
		return 0, ""
	}
	switch p.Kind {
	case KindAnnotate, KindAnswer:
		return p.Conv, ""
	case KindFiles, KindChanges, KindProject:
		if s.sessionNow == nil {
			return p.Conv, ""
		}
		if conv, topic, ok := s.sessionNow(p.Thread); ok {
			return conv, topic
		}
	}
	return 0, ""
}

// annotateSend sends the notes of a page (notesTo) to its topic's
// agent, with an action id so retries do not send twice. A signed page needs
// fresh Telegram init data. A keyboard page needs the current key and the
// owner's verified Tailscale login (keyCanSendBoundMessage).
func (s *Server) annotateSend(w http.ResponseWriter, r *http.Request) {
	if !s.allowed(w, r) {
		return
	}
	keyed := s.keyed(r)
	local := s.localSessionOK(r)
	if keyed && !s.keyCanSendBoundMessage(r) {
		http.Error(w, `{"error":"Sending notes requires your verified Tailscale login."}`, http.StatusForbidden)
		return
	}
	p, ok := s.loadKind(w, r, "")
	if !ok {
		return
	}
	conv, _ := s.notesTo(p)
	if conv <= 0 {
		http.Error(w, `{"error":"This page has no topic with an agent session, so it cannot send notes. Use Copy."}`, http.StatusBadRequest)
		return
	}
	if s.control == nil {
		http.Error(w, `{"error":"Sending notes is off."}`, http.StatusNotFound)
		return
	}
	if !keyed && !local {
		if _, err := CheckInitData(r.Header.Get("X-Telegram-Init-Data"), s.secret, s.now(), ActMaxAge); err != nil {
			http.Error(w, `{"error":"This page was opened more than an hour ago. Close it and open it again."}`, http.StatusForbidden)
			return
		}
	}
	if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		http.Error(w, `{"error":"Send JSON."}`, http.StatusUnsupportedMediaType)
		return
	}
	var body struct {
		Act  string `json:"act"`
		Text string `json:"text"`
		Conv int64  `json:"conv"` // the session that the open page shows; 0 from an older page
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, 4*maxDraftBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		http.Error(w, `{"error":"These notes are not valid."}`, http.StatusBadRequest)
		return
	}
	shown := body.Conv
	if shown == 0 {
		shown = p.Conv
	}
	if shown != conv { // the user did not see where the notes would go
		http.Error(w, `{"error":"The topic has another session now, so the notes were not sent. They are still here: close this page, open it again, and send them."}`, http.StatusConflict)
		return
	}
	a := ControlAction{Op: OpNotes, Act: body.Act, Thread: p.Thread, Conv: conv, Text: body.Text}
	if err := a.Check(); err != nil {
		b, _ := json.Marshal(map[string]string{"error": capital(err.Error()) + "."})
		http.Error(w, string(b), http.StatusBadRequest)
		return
	}
	_ = json.NewEncoder(w).Encode(s.control.Do(r.Context(), a))
}

// RenderPlain renders plain text as HTML paragraphs: a blank line starts a
// paragraph, and a line break stays one.
func RenderPlain(text string) string {
	return renderPlain(text, false)
}

// renderPlainLinks keeps plain text literal but makes absolute HTTP(S) URLs
// clickable, as Goldmark does for answer pages. It is used for bookmark
// snapshots, where the saved text is not Markdown.
func renderPlainLinks(text string) string {
	return renderPlain(text, true)
}

func renderPlain(text string, linkify bool) string {
	var b strings.Builder
	for _, para := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n\n") {
		para = strings.Trim(para, "\n")
		if strings.TrimSpace(para) == "" {
			continue
		}
		b.WriteString("<p>")
		for i, line := range strings.Split(para, "\n") {
			if i != 0 {
				b.WriteString("<br>")
			}
			if linkify {
				b.WriteString(renderPlainLineLinks(line))
			} else {
				b.WriteString(html.EscapeString(line))
			}
		}
		b.WriteString("</p>\n")
	}
	return b.String()
}

var plainWebURL = regexp.MustCompile(`(?i)https?://[^\s<>"']+`)

func renderPlainLineLinks(line string) string {
	matches := plainWebURL.FindAllStringIndex(line, -1)
	if len(matches) == 0 {
		return html.EscapeString(line)
	}
	var b strings.Builder
	at := 0
	for _, match := range matches {
		raw := line[match[0]:match[1]]
		link := trimPlainURLPunctuation(raw)
		if link == "" || !safePlainWebURL(link) {
			continue
		}
		end := match[0] + len(link)
		b.WriteString(html.EscapeString(line[at:match[0]]))
		b.WriteString(`<a href="` + html.EscapeString(link) + `">` + html.EscapeString(link) + `</a>`)
		at = end
	}
	b.WriteString(html.EscapeString(line[at:]))
	return b.String()
}

func trimPlainURLPunctuation(raw string) string {
	for len(raw) > 0 {
		last := raw[len(raw)-1]
		switch last {
		case '.', ',', ';', ':', '!', '?':
			raw = raw[:len(raw)-1]
		case ')':
			if strings.Count(raw, ")") > strings.Count(raw, "(") {
				raw = raw[:len(raw)-1]
			} else {
				return raw
			}
		case ']':
			if strings.Count(raw, "]") > strings.Count(raw, "[") {
				raw = raw[:len(raw)-1]
			} else {
				return raw
			}
		default:
			return raw
		}
	}
	return raw
}

func safePlainWebURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (strings.EqualFold(u.Scheme, "http") || strings.EqualFold(u.Scheme, "https")) && u.Hostname() != "" && u.User == nil
}

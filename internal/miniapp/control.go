package miniapp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"rex-tg/internal/automation"
)

// The control panel (/rt) lists the agents in Rex panes and acts on
// them: it opens a session's topic, renames an agent (its topic, its pane,
// and its tab), opens the live screen, files, or changes of its topic,
// starts an agent in a folder that the folder explorer picks, and unlinks a
// topic. It shows whether typing is paused, but /pause and /unpause stay
// chat commands: init data that leaked cannot undo a /pause. The daemon does the work (Control); this file checks who
// asks and what they ask, and lists folders.

// KindControl is the control panel. There is one, for the whole bot.
const KindControl = "control"

// ControlState is what the control panel shows.
type ControlState struct {
	Paused      bool            `json:"paused"`      // /pause: nothing is typed into panes (the panel only shows it)
	Agents      []ControlAgent  `json:"agents"`      // the agents in Rex panes, in Rex's order
	Starters    []Starter       `json:"starters"`    // the agents that "New agent" can start
	Sessions    []RexSession    `json:"sessions"`    // the Rex sessions that a new agent can go to, in Rex's order
	Folders     []Folder        `json:"folders"`     // folders for a new agent: the pinned ones, then recent ones
	Home        Folder          `json:"home"`        // where the folder explorer starts
	Topics      []TopicRow      `json:"topics"`      // every topic that is not closed, live or offline
	Automations []AutomationRow `json:"automations"` // owner-reviewed definitions and latest results
	Files       bool            `json:"files"`       // OpPage PageFiles is on ([miniapp] files)
	Changes     bool            `json:"changes"`     // OpPage PageChanges is on ([miniapp] changes)
	At          string          `json:"at"`          // when it was read, "15:04:05"
}

// ControlAgent is an agent in a Rex pane.
type ControlAgent struct {
	Pane     int64         `json:"pane"`
	Conv     int64         `json:"conv,omitempty"`     // the current conversation id in rex-tg
	Name     string        `json:"name"`               // the name that you gave it, or its session's title
	Label    string        `json:"label"`              // the safe Rex window, terminal, or pane label shown in the agent identity
	Agent    string        `json:"agent"`              // "Claude Code", "cux", "pi", "Codex"
	Emoji    string        `json:"emoji"`              // the state's emoji
	State    string        `json:"state"`              // "working", "idle", "waiting for you", …
	RexState string        `json:"rexState"`           // raw Rex state: idle, working, done, blocked, error, or unknown
	DoneAt   string        `json:"doneAt,omitempty"`   // Rex state timestamp that identifies this Done state
	DoneSeen bool          `json:"doneSeen,omitempty"` // this exact topic/session was opened in Annotate
	Since    string        `json:"since,omitempty"`    // how long it has been in that state: "3m"
	Folder   string        `json:"folder,omitempty"`   // its working folder, with ~ for the home folder
	Title    string        `json:"title,omitempty"`    // the session's title, redacted
	Session  string        `json:"session,omitempty"`  // the Rex session the pane is in
	Tab      string        `json:"tab,omitempty"`      // the name of the Rex tab the pane is in
	RexID    string        `json:"rexId"`              // the ID of that Rex session
	TabID    string        `json:"tabId,omitempty"`    // the ID of that tab
	TabPos   int           `json:"tabPos,omitempty"`   // the tab's place in the session, from 1; 0 is unknown
	TabName  string        `json:"tabName,omitempty"`  // the tab's own name, or "" when it has none
	Block    string        `json:"block"`              // the pane's id in Rex (OpNew's result names it)
	Ready    bool          `json:"ready"`              // the session is known, so a topic can open
	Mac      bool          `json:"mac,omitempty"`      // you work in the pane on the Mac
	Topic    *ControlTopic `json:"topic,omitempty"`    // its topic, when it has one that is not closed
}

// ControlTopic is the topic of an agent.
type ControlTopic struct {
	Thread int64  `json:"thread"` // the topic's id in rex-tg
	Conv   int64  `json:"conv"`   // its current conversation ID
	Name   string `json:"name"`
	Status string `json:"status"` // "live" or "offline"
	Link   string `json:"link"`   // https://t.me/<bot>/<topic>
	Custom bool   `json:"custom"` // a name you gave it: "auto" names it after the session again
}

// TopicRow is a topic of the Topics tab, with the Rex session, tab, and pane
// of its agent: the panel keeps the three in step.
type TopicRow struct {
	Thread    int64  `json:"thread"`
	Conv      int64  `json:"conv"`
	Runtime   string `json:"runtime"`
	Name      string `json:"name"`
	Status    string `json:"status"`               // "live" or "offline" (the agent stopped)
	Link      string `json:"link"`                 // https://t.me/<bot>/<topic>
	Custom    bool   `json:"custom"`               // a name you gave it (/rename)
	Agent     string `json:"agent"`                // "Claude Code", "pi", "Codex"
	Folder    string `json:"folder,omitempty"`     // the session's folder, with ~
	Pane      int64  `json:"pane,omitempty"`       // the live pane's id in rex-tg (0: none now)
	Session   string `json:"session,omitempty"`    // the Rex session of that pane
	Tab       string `json:"tab,omitempty"`        // the Rex tab of that pane
	PaneLabel string `json:"pane_label,omitempty"` // the pane's own name in Rex
	PaneBlock string `json:"pane_block,omitempty"` // the pane id in Rex
	Since     string `json:"since,omitempty"`      // how long ago its session last showed activity: "3h"
}

// AutomationRow is one owner-scoped definition and its latest result.
type AutomationRow struct {
	Definition automation.Definition `json:"definition"`
	LastRun    *automation.Run       `json:"lastRun,omitempty"`
	UnknownRun *automation.Run       `json:"unknownRun,omitempty"`
}

// Starter is an agent that the control panel can start.
type Starter struct {
	Key  string `json:"key"`  // pi, claude, cux, codex
	Name string `json:"name"` // its name in the panel
}

// RexSession is a Rex session that a new agent can go to.
type RexSession struct {
	ID      string `json:"id"` // "" is the default session, which Rex does not have yet
	Name    string `json:"name"`
	Default bool   `json:"default,omitempty"` // [rex] new_session
}

// Folder is a folder: its absolute path, and how the panel shows it.
type Folder struct {
	Path  string `json:"path"`
	Shown string `json:"shown"`
	Git   bool   `json:"git,omitempty"` // in a folder list: it is the top folder of a git repository
	// Pinned: in ControlState.Folders, a folder of [rex] new_folders. The
	// others are recent folders, which OpForgetFolder removes.
	Pinned bool `json:"pinned,omitempty"`
}

// FolderList is one folder of the folder explorer.
type FolderList struct {
	Folder
	Parent string   `json:"parent,omitempty"` // "" in the home folder: the explorer goes no higher
	Dirs   []Folder `json:"dirs"`             // its folders; Shown is the name
	Git    bool     `json:"git"`              // it is the top folder of a git repository
	More   bool     `json:"more"`             // more folders may not be shown (also when scanning was capped)
}

// Operations of ControlAction.
const (
	OpOpen   = "open"   // Pane: open the session's topic, or make a new one
	OpRename = "rename" // Pane, Name: like /rename: the topic, the pane, and its tab ("auto" too)
	OpPage   = "page"   // Pane, Kind: a Mini App page of the agent's topic (PageScreen, PageFiles, PageChanges)
	OpNew    = "new"    // Agent, Path: start an agent in a new Rex tab, like /new
	OpUnlink = "unlink" // Thread: like /unlink in the topic
	// OpBoardSeen marks the current exact topic/session as opened after Annotate.
	OpBoardSeen = "board_seen"
	// OpNotes: Thread, Text: send the notes of an Annotate or answer page.
	// Only /api/annotate/send makes it, with the page's own thread.
	OpNotes = "notes"
	// OpConfig queues a model/thinking-effort setting change for the page's exact session.
	OpConfig = "config"
	// OpTemplateMessage sends a saved template as a normal queued chat message.
	// Only /api/templates/send makes it, with the page's own thread and session.
	OpTemplateMessage = "template_message"
	// OpForgetFolder (Path) drops a recent folder from the panel's and /new's
	// folder lists. It comes back when an agent runs there again.
	OpForgetFolder = "forget_folder"
	// OpForgetFolders drops every recent folder (the pinned ones stay).
	OpForgetFolders = "forget_folders"
	// OpCleanTopics unlinks every topic whose agent stopped (offline), like
	// /unlink in each.
	OpCleanTopics       = "clean_topics"
	OpAutomationSave    = "automation_save"
	OpAutomationEnable  = "automation_enable"
	OpAutomationPause   = "automation_pause"
	OpAutomationDelete  = "automation_delete"
	OpAutomationResolve = "automation_resolve"
)

// Pages that OpPage opens: what /screen's live screen, /files, and /changes
// open for the agent's topic.
const (
	PageScreen  = "screen"
	PageFiles   = "files"
	PageChanges = "changes"
)

// ConfigChange is one model or effort selection submitted by Config.
type ConfigChange struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// ControlAction is one action of the control panel.
type ControlAction struct {
	Op           string                 `json:"op"`
	Act          string                 `json:"act"` // a random id that the page makes for each tap: an action runs at most once
	Pane         int64                  `json:"pane,omitempty"`
	Thread       int64                  `json:"thread,omitempty"`
	Name         string                 `json:"name,omitempty"`
	Agent        string                 `json:"agent,omitempty"`
	Path         string                 `json:"path,omitempty"`
	Session      string                 `json:"session,omitempty"` // OpNew: the ID of the Rex session for the new tab; "" is the default one
	Kind         string                 `json:"kind,omitempty"`    // OpPage: PageScreen, PageFiles, or PageChanges
	Text         string                 `json:"text,omitempty"`    // OpNotes/OpTemplateMessage: text to send as a chat message
	Conv         int64                  `json:"conv,omitempty"`    // page-bound action: the page's current agent session
	DoneAt       string                 `json:"done_at,omitempty"` // OpBoardSeen: Rex timestamp that identifies this Done state
	Value        string                 `json:"value,omitempty"`   // OpConfig legacy single setting value
	Changes      []ConfigChange         `json:"changes,omitempty"` // OpConfig: one Save may update model and effort
	Automation   *automation.Definition `json:"automation,omitempty"`
	AutomationID string                 `json:"automation_id,omitempty"`
	Revision     int64                  `json:"revision,omitempty"`
	RunID        string                 `json:"run_id,omitempty"`
}

// ControlResult is the outcome of an action, shown on the page.
type ControlResult struct {
	OK      bool   `json:"ok"`
	Message string `json:"message"`        // plain text
	Link    string `json:"link,omitempty"` // a topic to open, when there is one
	// Pending: the outcome is not known yet (rex-tg was busy, or the action
	// still runs). The page sends a retry with the same Act, so a retry
	// never runs the action a second time.
	Pending bool `json:"pending,omitempty"`
	// Page is the id of a Mini App page to go to (OpPage): the page opens
	// it as app?p=<Page>, in the same Mini App.
	Page string `json:"page,omitempty"`
	// Block is the Rex pane that OpNew started: the agent with this Block
	// is the new one, once it shows in the list.
	Block string `json:"block,omitempty"`
}

// ConversationMessage is one safe, user-visible turn from an agent transcript.
type ConversationMessage struct {
	Role string     `json:"role"`
	Text string     `json:"text"`
	At   *time.Time `json:"at,omitempty"`
}

// PeekRequest binds a read to either the current pane/session or a topic/session pair.
type PeekRequest struct {
	Pane   int64
	Thread int64
	Conv   int64
}

// PeekResult is a bounded, read-only conversation preview.
type PeekResult struct {
	Messages []ConversationMessage `json:"messages"`
}

// Control is the daemon's side of the control panel.
type Control interface {
	// State reads what the panel shows.
	State(ctx context.Context) (ControlState, error)
	// Peek returns history only after verifying the supplied current pane or topic binding.
	Peek(ctx context.Context, request PeekRequest) (PeekResult, error)
	// Do runs an action that Check accepted. An action whose Act was seen
	// before is not run again: Do returns its first result.
	Do(ctx context.Context, a ControlAction) ControlResult
}

// ActMaxAge is how old the signature of an action may be. A page shows
// for MaxAge (24 hours), but a change needs a signature from the last hour:
// init data that leaked acts for a shorter time. Reopen the panel after it.
const ActMaxAge = time.Hour

// Limits of an action.
const (
	maxActionBody = 12 << 10
	maxNameRunes  = 100
	maxPathBytes  = 1024
	maxFolders    = 1000
)

var actID = regexp.MustCompile(`^[0-9a-f]{16,64}$`)
var automationID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,79}$`)

// Check checks the shape of an action: a known operation with the fields it
// needs. The daemon checks the rest (that the pane or the topic exists, the
// name, the folder).
func (a ControlAction) Check() error {
	if !actID.MatchString(a.Act) {
		return errors.New("this action has no valid id; reload the page")
	}
	name := strings.TrimSpace(a.Name)
	switch a.Op {
	case OpOpen:
		if a.Pane <= 0 {
			return errors.New("no pane")
		}
	case OpRename:
		if a.Pane <= 0 {
			return errors.New("nothing to rename")
		}
		if name == "" || utf8.RuneCountInString(name) > maxNameRunes || !utf8.ValidString(name) || strings.ContainsAny(name, "\r\n\t") {
			return errors.New("a name has 1 to 100 characters, on one line")
		}
	case OpPage:
		if a.Pane <= 0 || a.Kind != PageScreen && a.Kind != PageFiles && a.Kind != PageChanges {
			return errors.New("no such page")
		}
	case OpNew:
		if a.Agent == "" || !filepath.IsAbs(a.Path) || len(a.Path) > maxPathBytes || strings.ContainsRune(a.Path, 0) {
			return errors.New("pick an agent and a folder")
		}
		if len(a.Session) > 200 || strings.HasPrefix(a.Session, "-") || strings.ContainsFunc(a.Session, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) {
			return errors.New("pick a Rex session")
		}
	case OpUnlink:
		if a.Thread <= 0 {
			return errors.New("no topic")
		}
	case OpBoardSeen:
		if a.Thread <= 0 || a.Conv <= 0 {
			return errors.New("no topic or session")
		}
		if _, err := time.Parse(time.RFC3339Nano, a.DoneAt); err != nil {
			return errors.New("no valid Done state")
		}
	case OpConfig:
		if a.Thread <= 0 || a.Conv <= 0 {
			return errors.New("choose a setting and value")
		}
		changes := a.Changes
		if len(changes) == 0 {
			changes = []ConfigChange{{Name: a.Name, Value: a.Value}}
		} else if a.Name != "" || a.Value != "" {
			return errors.New("choose a setting and value")
		}
		if len(changes) < 1 || len(changes) > 2 {
			return errors.New("choose one or two settings")
		}
		seen := map[string]bool{}
		for _, change := range changes {
			if (change.Name != "model" && change.Name != "effort") || strings.TrimSpace(change.Value) == "" || seen[change.Name] {
				return errors.New("choose a valid model or effort value")
			}
			seen[change.Name] = true
		}
	case OpNotes, OpTemplateMessage:
		switch {
		case a.Thread <= 0 || a.Conv <= 0:
			return errors.New("no topic")
		case strings.TrimSpace(a.Text) == "":
			if a.Op == OpNotes {
				return errors.New("write a note first")
			}
			return errors.New("write a template first")
		case len(a.Text) > maxDraftBytes || !utf8.ValidString(a.Text) || strings.ContainsRune(a.Text, 0):
			return errors.New("this message is too long; send fewer, or shorter text")
		}
	case OpAutomationSave:
		if a.Automation == nil {
			return errors.New("choose an automation draft")
		}
		if err := a.Automation.Validate(); err != nil {
			return err
		}
		if len(a.Automation.WatchPath) > maxPathBytes {
			return errors.New("the watched file path is too long")
		}
	case OpAutomationEnable, OpAutomationPause, OpAutomationDelete:
		if !automationID.MatchString(a.AutomationID) || a.Revision < 1 {
			return errors.New("this automation changed; refresh the panel")
		}
	case OpAutomationResolve:
		if !automationID.MatchString(a.AutomationID) || a.Revision < 1 || len(a.RunID) > 256 || a.RunID == "" {
			return errors.New("this run changed; refresh the panel")
		}
	case OpForgetFolder:
		if !filepath.IsAbs(a.Path) || len(a.Path) > maxPathBytes || strings.ContainsRune(a.Path, 0) {
			return errors.New("no folder")
		}
	case OpForgetFolders, OpCleanTopics:
	default:
		return errors.New("unknown action")
	}
	return nil
}

// ErrNoFolder is a folder that the explorer does not show: not there, not a
// folder, unreadable, or outside the home folder.
var ErrNoFolder = errors.New("miniapp: no such folder")

// ListFolders lists the folders in dir, which must be inside home (after
// links are followed). Only folders show, not files, and a link only when it
// leads to a folder inside home; names that start with "." show only with
// hidden. "" is home. The explorer only names folders:
// /files shows what is in them.
func ListFolders(home, dir string, hidden bool) (FolderList, error) {
	realHome, err := filepath.EvalSymlinks(home)
	if err != nil {
		return FolderList{}, ErrNoFolder
	}
	if dir == "" {
		dir = home
	}
	if !filepath.IsAbs(dir) || len(dir) > maxPathBytes {
		return FolderList{}, ErrNoFolder
	}
	dir = filepath.Clean(dir)
	real, err := filepath.EvalSymlinks(dir)
	if err != nil || !within(realHome, real) || !within(filepath.Clean(home), dir) && !within(realHome, dir) {
		return FolderList{}, ErrNoFolder
	}
	des, partial, err := readDirPrefix(real)
	if err != nil {
		return FolderList{}, ErrNoFolder
	}
	l := FolderList{Folder: Folder{Path: dir, Shown: tilde(home, dir)}, Dirs: []Folder{}, More: partial}
	if real != realHome {
		l.Parent = filepath.Dir(dir)
	}
	for _, de := range des {
		name := de.Name()
		if name == ".git" {
			l.Git = true
		}
		if !hidden && strings.HasPrefix(name, ".") {
			continue
		}
		if !de.IsDir() {
			// A link to a folder shows when the folder is inside home too.
			if de.Type()&os.ModeSymlink == 0 {
				continue
			}
			to, err := filepath.EvalSymlinks(filepath.Join(real, name))
			if err != nil || !within(realHome, to) {
				continue
			}
			if fi, err := os.Stat(to); err != nil || !fi.IsDir() {
				continue
			}
		}
		if len(l.Dirs) == maxFolders {
			l.More = true
			break
		}
		_, gerr := os.Lstat(filepath.Join(real, name, ".git"))
		l.Dirs = append(l.Dirs, Folder{Path: filepath.Join(dir, name), Shown: name, Git: gerr == nil})
	}
	if !l.Git {
		if _, err := os.Stat(filepath.Join(real, ".git")); err == nil {
			l.Git = true // a worktree's .git is a file
		}
	}
	sort.Slice(l.Dirs, func(i, j int) bool {
		a, b := strings.ToLower(l.Dirs[i].Shown), strings.ToLower(l.Dirs[j].Shown)
		if a != b {
			return a < b
		}
		return l.Dirs[i].Shown < l.Dirs[j].Shown
	})
	return l, nil
}

// tilde shows a path inside home with "~".
func tilde(home, p string) string {
	home = filepath.Clean(home)
	switch {
	case p == home:
		return "~"
	case strings.HasPrefix(p, home+string(filepath.Separator)):
		return "~" + p[len(home):]
	}
	return p
}

// WithControl turns on the control panel. home is where the folder
// explorer starts; it shows nothing outside it.
func (s *Server) WithControl(c Control, home string) *Server {
	s.control, s.home = c, home
	return s
}

// controlState answers the control panel's state.
func (s *Server) controlState(w http.ResponseWriter, r *http.Request) {
	if !s.controlAllowed(w, r) {
		return
	}
	st, err := s.control.State(r.Context())
	if err != nil {
		http.Error(w, `{"error":"Could not read the agents now. Try again."}`, http.StatusServiceUnavailable)
		return
	}
	st.At = s.now().Format("15:04:05")
	_ = json.NewEncoder(w).Encode(struct {
		ControlState
		CanSendPrompts bool `json:"can_send_prompts"`
	}{ControlState: st, CanSendPrompts: s.annot != nil && s.canSendBoundMessage(r)})
}

// controlPeek returns a read-only preview for an exact current pane or topic binding.
func (s *Server) controlPeek(w http.ResponseWriter, r *http.Request) {
	if !s.controlAllowed(w, r) {
		return
	}
	q := r.URL.Query()
	parseID := func(key string) (int64, bool) {
		raw := q.Get(key)
		if raw == "" {
			return 0, true
		}
		n, err := strconv.ParseInt(raw, 10, 64)
		return n, err == nil && n > 0
	}
	pane, paneOK := parseID("pane")
	thread, threadOK := parseID("thread")
	conv, convOK := parseID("conv")
	if !paneOK || !threadOK || !convOK || conv <= 0 || (pane > 0) == (thread > 0) {
		http.Error(w, `{"error":"This conversation preview is not available."}`, http.StatusBadRequest)
		return
	}
	result, err := s.control.Peek(r.Context(), PeekRequest{Pane: pane, Thread: thread, Conv: conv})
	if err != nil {
		http.Error(w, `{"error":"This session changed or its conversation history is unavailable."}`, http.StatusNotFound)
		return
	}
	_ = json.NewEncoder(w).Encode(result)
}

// folderKey is the key of a folder explorer read in Server.reads.
func folderKey(home, dir string, hidden bool) string {
	if dir != "" {
		dir = filepath.Clean(dir) // "/a/b/" is the read of "/a/b"
	}
	return "folders\x00" + home + "\x00" + dir + "\x00" + strconv.FormatBool(hidden)
}

// controlFolders answers a folder of the folder explorer. The read may wait
// for macOS (slowread.go).
func (s *Server) controlFolders(w http.ResponseWriter, r *http.Request) {
	if !s.controlAllowed(w, r) {
		return
	}
	q := r.URL.Query()
	dir, hidden := q.Get("path"), q.Get("hidden") == "1"
	got, err := s.reads.do(folderKey(s.home, dir, hidden), s.wait, func() (any, error) {
		return ListFolders(s.home, dir, hidden)
	})
	if errors.Is(err, errSlowRead) {
		http.Error(w, slowReadText("this folder"), http.StatusServiceUnavailable)
		return
	}
	if errors.Is(err, errReadLimit) {
		http.Error(w, readLimitText("folder"), http.StatusServiceUnavailable)
		return
	}
	l, _ := got.(FolderList)
	if err != nil {
		http.Error(w, `{"error":"This folder is not there, or it cannot be read."}`, http.StatusNotFound)
		return
	}
	_ = json.NewEncoder(w).Encode(l)
}

// controlDo runs an action. A valid owner's Telegram signature or keyboard
// key is required; signed actions must be fresh. It takes JSON only, so a
// form on another site cannot send one.
func (s *Server) controlDo(w http.ResponseWriter, r *http.Request) {
	if !s.controlAllowed(w, r) {
		return
	}
	if !s.keyed(r) && !s.localSessionOK(r) {
		if _, err := CheckInitData(r.Header.Get("X-Telegram-Init-Data"), s.secret, s.now(), ActMaxAge); err != nil {
			http.Error(w, `{"error":"This panel was opened more than an hour ago. Close it and open it again with /rt."}`, http.StatusForbidden)
			return
		}
	}
	if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		http.Error(w, `{"error":"Send JSON."}`, http.StatusUnsupportedMediaType)
		return
	}
	var a ControlAction
	dec := json.NewDecoder(io.LimitReader(r.Body, maxActionBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&a); err != nil {
		http.Error(w, `{"error":"This action is not valid."}`, http.StatusBadRequest)
		return
	}
	if a.Automation != nil {
		a.Automation.Owner = s.owner()
	}
	a.Name = strings.TrimSpace(a.Name)
	if a.Op == OpConfig || a.Op == OpNotes || a.Op == OpTemplateMessage { // page-bound endpoints only
		http.Error(w, `{"error":"This action is not valid."}`, http.StatusBadRequest)
		return
	}
	if err := a.Check(); err != nil {
		b, _ := json.Marshal(map[string]string{"error": capital(err.Error()) + "."})
		http.Error(w, string(b), http.StatusBadRequest)
		return
	}
	_ = json.NewEncoder(w).Encode(s.control.Do(r.Context(), a))
}

// controlAllowed checks the owner's signature and that the page is the
// control panel and it is on. It answers a refused request itself.
func (s *Server) controlAllowed(w http.ResponseWriter, r *http.Request) bool {
	if !s.allowed(w, r) {
		return false
	}
	if _, ok := s.loadKind(w, r, KindControl); !ok {
		return false
	}
	if s.control == nil {
		http.Error(w, `{"error":"The control panel is off."}`, http.StatusNotFound)
		return false
	}
	return true
}

func capital(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

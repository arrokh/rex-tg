// Package rex is a typed wrapper around the `rex` command line tool.
//
// Every call runs the CLI with --autostart=false, so rex-tg never starts a
// Rex server. Errors name the subcommand and carry the trimmed stderr.
package rex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// DefaultTimeout is the time limit of one non-streaming call.
const DefaultTimeout = 10 * time.Second

// Client runs the rex CLI.
type Client struct {
	bin     string
	server  string
	timeout time.Duration
	now     func() time.Time
	reads   *readPool // nil: only commands
}

// Option configures a Client.
type Option func(*Client)

// WithServer adds -S addr to every call.
func WithServer(addr string) Option { return func(c *Client) { c.server = addr } }

// WithTimeout sets the time limit of each non-streaming call. Zero or less keeps the default.
func WithTimeout(d time.Duration) Option {
	return func(c *Client) {
		if d > 0 {
			c.timeout = d
		}
	}
}

// WithClock sets the clock that stamps Event.Received.
func WithClock(now func() time.Time) Option {
	return func(c *Client) {
		if now != nil {
			c.now = now
		}
	}
}

// New returns a Client that runs the rex binary at bin.
func New(bin string, opts ...Option) *Client {
	c := &Client{bin: bin, timeout: DefaultTimeout, now: time.Now}
	for _, o := range opts {
		o(c)
	}
	return c
}

// Whoami describes the server that the CLI talks to.
type Whoami struct {
	Account      string    `json:"account"`
	Endpoint     string    `json:"endpoint"`
	PID          int       `json:"pid"`
	InstanceID   string    `json:"instance_id"`
	HostID       string    `json:"host_id"`
	StartedAt    time.Time `json:"started_at"`
	RexVersion   string    `json:"rex_version"`
	APIRevision  int       `json:"api_revision"`
	SessionCount int       `json:"session_count"`
	Principal    struct {
		Kind      string `json:"kind"`
		Transport string `json:"transport"`
		UID       *int   `json:"uid"`
	} `json:"principal"`
}

// Session is one Rex session.
type Session struct {
	ID    string `json:"session_id"`
	Label string `json:"label"`
}

// Block is one Rex block (a terminal pane).
type Block struct {
	ID          string `json:"block_id"`
	Label       string `json:"label"`
	CreatorName string `json:"creator_name"`
	Flavor      string `json:"flavor"`
	HostID      string `json:"host_id"`
	Placement   string `json:"placement"`
	WindowID    string `json:"window_id"`
	Owner       string `json:"owner"`
}

// BlockSessionStatus is the result of looking up a block's owning session.
type BlockSessionStatus string

const (
	BlockSessionResolved  BlockSessionStatus = "resolved"
	BlockSessionNotFound  BlockSessionStatus = "not_found"
	BlockSessionAmbiguous BlockSessionStatus = "ambiguous"
)

// BlockSessionResolution is the result of resolving one exact block ID.
type BlockSessionResolution struct {
	Status    BlockSessionStatus
	SessionID string
}

// ErrBlockSessionResolverUnsupported means the connected Rex server does not
// expose target.resolve. Callers may use an exact legacy enumeration instead.
var ErrBlockSessionResolverUnsupported = errors.New("rex target.resolve is not supported")

// ProcInfo describes one process.
type ProcInfo struct {
	PID         int    `json:"pid"`
	Name        string `json:"name"`
	Path        string `json:"path"`
	InvokedPath string `json:"invoked_path"`
	Argv0       string `json:"argv0"`
	CWD         string `json:"cwd"`
}

// Process is the answer of the block method `process`.
// Foreground is the zero value when the server reports none.
type Process struct {
	Foreground ProcInfo   `json:"foreground"`
	Ancestors  []ProcInfo `json:"ancestors"`
	Child      *ProcInfo  `json:"child"`
	LastExit   *Exit      `json:"last_exit"`
}

// Exit is how the program of a pane ended. Rex reports it while the pane
// stays open after its program, for example {"exit_code":127,"error":"exit
// status 127"}.
type Exit struct {
	Code  int    `json:"exit_code"`
	Error string `json:"error"`
}

// ProcOwner is the process that reported a status.
type ProcOwner struct {
	PID  int    `json:"pid"`
	Name string `json:"name"`
}

// StatusRecord is one program status report.
type StatusRecord struct {
	ID           string     `json:"id"`
	State        string     `json:"state"`
	Kind         string     `json:"kind"`
	App          string     `json:"app"`
	EffectiveApp string     `json:"effective_app"`
	Title        string     `json:"title"`
	Msg          string     `json:"msg"`
	UpdatedAt    time.Time  `json:"updated_at"`
	Owner        *ProcOwner `json:"owner"`

	stamp string // updated_at as ProgramStatus read it, for inputIfStatus
}

// WorkerPrompt tells whether a worker of the agent, such as a subagent, waits
// for the user's permission. Its prompt is on the agent's own screen, and typed
// text would answer it. A record with an ID is about a worker; its other states
// say nothing about the agent, which can still work when a worker ends.
func (r StatusRecord) WorkerPrompt() bool {
	return r.ID != "" && r.State == "blocked" && r.Kind == "permission"
}

// AgentStatus returns the newest record of the agent itself, or a worker's
// open permission prompt, which counts for the agent as long as it is there.
func AgentStatus(records []StatusRecord) (StatusRecord, bool) {
	var newest StatusRecord
	found := false
	for _, r := range records {
		if r.WorkerPrompt() {
			return r, true
		}
		if r.ID == "" && (!found || r.UpdatedAt.After(newest.UpdatedAt)) {
			newest, found = r, true
		}
	}
	return newest, found
}

// Error is returned when the rex CLI fails.
type Error struct {
	Command string // for example "block call process"
	Stderr  string // trimmed
	Err     error
}

// IsGone reports an error that says the session or block is no longer there
// ("... target ... not found"). Panes come and go, so a call can race with a
// close; that is not a fault.
func IsGone(err error) bool {
	var re *Error
	return errors.As(err, &re) && strings.Contains(re.Stderr, "target") && strings.Contains(re.Stderr, "not found")
}

func (e *Error) Error() string {
	msg := "rex " + e.Command
	if e.Err != nil {
		msg += ": " + e.Err.Error()
	}
	if e.Stderr != "" {
		msg += ": " + e.Stderr
	}
	return msg
}

// Unwrap returns the underlying error.
func (e *Error) Unwrap() error { return e.Err }

func (c *Client) globals() []string {
	g := []string{"--autostart=false"}
	if c.server != "" {
		g = append(g, "-S", c.server)
	}
	return g
}

// run executes one non-streaming command and returns its stdout.
func (c *Client) run(ctx context.Context, name string, stdin []byte, args ...string) ([]byte, error) {
	return c.runScrub(ctx, name, stdin, nil, args...)
}

// maxStderr caps the stderr kept in an Error.
const maxStderr = 500

// cleanStderr removes every secret, trims, and caps the text at maxStderr bytes.
func cleanStderr(s string, secrets []string) string {
	for _, x := range secrets {
		if x != "" {
			s = strings.ReplaceAll(s, x, "[text]")
		}
	}
	s = strings.TrimSpace(s)
	if len(s) > maxStderr {
		s = strings.ToValidUTF8(s[:maxStderr], "") + "..."
	}
	return s
}

// runScrub is run, but removes the secrets from the stderr kept in errors.
func (c *Client) runScrub(ctx context.Context, name string, stdin []byte, secrets []string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.bin, append(c.globals(), args...)...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			err = fmt.Errorf("%w (limit %s)", ctx.Err(), c.timeout)
		}
		return nil, &Error{Command: name, Stderr: cleanStderr(errb.String(), secrets), Err: err}
	}
	return out.Bytes(), nil
}

func (c *Client) runJSON(ctx context.Context, name string, v any, args ...string) error {
	out, err := c.run(ctx, name, nil, args...)
	if err != nil {
		return err
	}
	return parseOutput(name, out, v)
}

func parseOutput(name string, out []byte, v any) error {
	if err := json.Unmarshal(out, v); err != nil {
		return &Error{Command: name, Err: fmt.Errorf("parse output: %w", err)}
	}
	return nil
}

// Whoami runs `rex whoami --json`.
func (c *Client) Whoami(ctx context.Context) (Whoami, error) {
	var w Whoami
	err := c.runJSON(ctx, "whoami", &w, "whoami", "--json")
	return w, err
}

// Sessions runs `rex ls --json`.
func (c *Client) Sessions(ctx context.Context) ([]Session, error) {
	var r struct {
		Sessions []Session `json:"sessions"`
	}
	if err := c.runJSON(ctx, "ls", &r, "ls", "--json"); err != nil {
		return nil, err
	}
	return r.Sessions, nil
}

// Blocks runs `rex block ls -s session --json`.
func (c *Client) Blocks(ctx context.Context, session string) ([]Block, error) {
	var r struct {
		Blocks []Block `json:"blocks"`
	}
	if err := c.runJSON(ctx, "block ls", &r, "block", "ls", "-s", session, "--json"); err != nil {
		return nil, err
	}
	return r.Blocks, nil
}

// ResolveBlockSession runs the supported target.resolve API for one exact
// block ID. Older servers without that method return
// ErrBlockSessionResolverUnsupported; other API errors must not be treated as
// evidence that the block is absent.
func (c *Client) ResolveBlockSession(ctx context.Context, block string) (BlockSessionResolution, error) {
	if !fullBlockID(block) {
		return BlockSessionResolution{Status: BlockSessionNotFound}, nil
	}
	const method = "target.resolve"
	body, err := json.Marshal(struct {
		Kinds   []string `json:"kinds"`
		Queries []string `json:"queries"`
	}{Kinds: []string{"session"}, Queries: []string{block}})
	if err != nil {
		return BlockSessionResolution{}, fmt.Errorf("rex api call %s: %w", method, err)
	}
	out, err := c.run(ctx, "api call "+method, body, "api", "call", method, "-")
	if err != nil {
		if targetResolveUnsupported(err) {
			return BlockSessionResolution{}, fmt.Errorf("%w: %v", ErrBlockSessionResolverUnsupported, err)
		}
		return BlockSessionResolution{}, err
	}
	var response struct {
		Results []struct {
			Query  string `json:"query"`
			Status string `json:"status"`
			Target *struct {
				Kind      string `json:"kind"`
				SessionID string `json:"session_id"`
			} `json:"target"`
		} `json:"results"`
	}
	if err := json.Unmarshal(out, &response); err != nil {
		return BlockSessionResolution{}, &Error{Command: "api call " + method, Err: fmt.Errorf("parse output: %w", err)}
	}
	if len(response.Results) != 1 || response.Results[0].Query != block {
		return BlockSessionResolution{}, &Error{Command: "api call " + method, Err: errors.New("answer does not match the query")}
	}
	result := response.Results[0]
	switch BlockSessionStatus(result.Status) {
	case BlockSessionNotFound, BlockSessionAmbiguous:
		if result.Target != nil {
			return BlockSessionResolution{}, &Error{Command: "api call " + method, Err: errors.New("unresolved answer names a target")}
		}
		return BlockSessionResolution{Status: BlockSessionStatus(result.Status)}, nil
	case BlockSessionResolved:
		if result.Target == nil || result.Target.Kind != "session" || !validResolvedSessionID(result.Target.SessionID) {
			return BlockSessionResolution{}, &Error{Command: "api call " + method, Err: errors.New("answer does not name one session")}
		}
		return BlockSessionResolution{Status: BlockSessionResolved, SessionID: result.Target.SessionID}, nil
	default:
		return BlockSessionResolution{}, &Error{Command: "api call " + method, Err: fmt.Errorf("unknown resolution status %q", result.Status)}
	}
}

func fullBlockID(id string) bool {
	if !strings.HasPrefix(id, "block:") || len(id) == len("block:") || !utf8.ValidString(id) {
		return false
	}
	for _, r := range id {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return false
		}
	}
	return true
}

func validResolvedSessionID(id string) bool {
	if id == "" || !utf8.ValidString(id) {
		return false
	}
	for _, r := range id {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return false
		}
	}
	return true
}

func targetResolveUnsupported(err error) bool {
	var re *Error
	return errors.As(err, &re) && re.Command == "api call target.resolve" &&
		strings.Contains(re.Stderr, `no handler for method "target.resolve" (status=404 code=method_not_found)`)
}

// Window is one tab of a Rex session.
type Window struct {
	ID     string
	Label  string
	Blocks []string // its panes, in the order of the layout: left to right, top to bottom
}

// Windows runs `rex window ls -s session --json`: the tabs of a session in
// their order, with their names and panes.
func (c *Client) Windows(ctx context.Context, session string) ([]Window, error) {
	var r struct {
		Windows []struct {
			ID     string `json:"window_id"`
			Label  string `json:"label"`
			Layers []struct {
				Blocks []struct {
					ID string `json:"block_id"`
				} `json:"blocks"`
			} `json:"layers"`
		} `json:"windows"`
	}
	if err := c.runJSON(ctx, "window ls", &r, "window", "ls", "-s", session, "--json"); err != nil {
		return nil, err
	}
	windows := make([]Window, 0, len(r.Windows))
	for _, w := range r.Windows {
		window := Window{ID: w.ID, Label: w.Label}
		for _, layer := range w.Layers {
			for _, b := range layer.Blocks {
				window.Blocks = append(window.Blocks, b.ID)
			}
		}
		windows = append(windows, window)
	}
	return windows, nil
}

// DirectExecutable reports whether Rex's direct child is the foreground executable.
func (p Process) DirectExecutable(pid int, path string) bool {
	return pid > 0 && path != "" && p.LastExit == nil && p.Foreground.PID == pid && p.Foreground.Path == path &&
		p.Child != nil && p.Child.PID == pid && p.Child.Path == path
}

// Process calls the block method `process`.
func (c *Client) Process(ctx context.Context, session, block string) (Process, error) {
	var p Process
	err := c.blockCallJSON(ctx, session, block, "process", &p)
	return p, err
}

// Title calls the block method `title` and returns its terminal title.
func (c *Client) Title(ctx context.Context, session, block string) (string, error) {
	var r struct {
		Title string `json:"title"`
	}
	if err := c.blockCallJSON(ctx, session, block, "title", &r); err != nil {
		return "", err
	}
	return r.Title, nil
}

// ProgramStatus calls the block method `program_status`.
func (c *Client) ProgramStatus(ctx context.Context, session, block string) ([]StatusRecord, error) {
	out, err := c.blockCall(ctx, session, block, "program_status")
	if err != nil {
		return nil, err
	}
	var r struct {
		Records []StatusRecord `json:"records"`
	}
	var raw struct {
		Records []struct {
			UpdatedAt string `json:"updated_at"`
		} `json:"records"`
	}
	if err := errors.Join(json.Unmarshal(out, &r), json.Unmarshal(out, &raw)); err != nil {
		return nil, &Error{Command: "block call program_status", Err: fmt.Errorf("parse output: %w", err)}
	}
	for i := range r.Records {
		r.Records[i].stamp = raw.Records[i].UpdatedAt
	}
	return r.Records, nil
}

// Capture prints the screen and scrollback of a block, without trailing blank lines.
func (c *Client) Capture(ctx context.Context, session, block string) (string, error) {
	if text, ok := c.screen(ctx, session, block, "text"); ok {
		return text, nil
	}
	out, err := c.run(ctx, "capture", nil, "capture", "-s", session, "-b", block, "--trim")
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// PaneSize is the size of a terminal block.
type PaneSize struct {
	Cols, Rows int
	Owned      bool // a client, such as a window on the Mac, sets the size
}

// PaneSize returns the size of a terminal block.
func (c *Client) PaneSize(ctx context.Context, session, block string) (PaneSize, error) {
	var r blockSize
	if err := c.blockCallJSON(ctx, session, block, "size", &r); err != nil {
		return PaneSize{}, err
	}
	return r.paneSize()
}

// blockSize is Rex's answer to the method size.
type blockSize struct {
	Columns int     `json:"columns"`
	Rows    int     `json:"rows"`
	Owner   *string `json:"owner"`
}

func (r blockSize) paneSize() (PaneSize, error) {
	if r.Columns <= 0 || r.Rows <= 0 {
		return PaneSize{}, &Error{Command: "block call size", Err: errors.New("the answer has no size")}
	}
	return PaneSize{Cols: r.Columns, Rows: r.Rows, Owned: r.Owner != nil && *r.Owner != ""}, nil
}

// CaptureVT returns the text of a block like Capture, with the terminal's
// control sequences (colors and styles) kept.
func (c *Client) CaptureVT(ctx context.Context, session, block string) (string, error) {
	if text, ok := c.screen(ctx, session, block, "vt"); ok {
		return text, nil
	}
	out, err := c.run(ctx, "capture", nil, "capture", "-s", session, "-b", block, "--trim", "--format=vt")
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// Paste sends a paste event to a block. The JSON goes through stdin, never argv.
func (c *Client) Paste(ctx context.Context, session, block, text string) error {
	body, err := json.Marshal(map[string]any{
		"block_id": block,
		"event":    map[string]any{"type": "paste", "payload": map[string]any{"text": text}},
	})
	if err != nil {
		return fmt.Errorf("rex api call block.event: %w", err)
	}
	_, err = c.runScrub(ctx, "api call block.event", body, textSecrets(text, body), "api", "call", "-s", session, "block.event", "-")
	return err
}

// textSecrets lists the forms in which an error could repeat a pasted text.
func textSecrets(text string, body []byte) []string {
	if text == "" {
		return nil
	}
	secrets := []string{string(body)}
	if q, err := json.Marshal(text); err == nil {
		secrets = append(secrets, string(q[1:len(q)-1]))
	}
	return append(secrets, text)
}

// ErrNotSent means that PasteIfStatus or SendKeyIfStatus sent nothing: the
// program status is not the given one any more, or it could not be read.
// After any other error, the input may have reached the pane.
var ErrNotSent = errors.New("the program status changed; nothing was sent")

// inputIfStatus reads the status and sends the events over one connection.
// Two rex commands would leave the start of a process between the two.
// Its arguments come through stdin: they can hold the user's text.
const inputIfStatus = `local a = rex.args
local now = rex.call("block.method", {session_id = a.session, block_id = a.block, method = "program_status"})
if now == nil or #now.records ~= #a.status then return {sent = false} end
for _, r in ipairs(now.records) do
  local same = false
  for _, s in ipairs(a.status) do
    same = same or ((r.id or "") == s.id and r.state == s.state and r.updated_at == s.updated_at)
  end
  if not same then return {sent = false} end
end
for _, event in ipairs(a.events) do
  local ok, err = rex.call("block.event", {session_id = a.session, block_id = a.block, event = event})
  if ok == nil then error(err, 0) end
end
return {sent = true}`

type inputEvent struct {
	Type    string            `json:"type"`
	Payload map[string]string `json:"payload"`
}

// PasteIfStatus is Paste, but only while the program status of the block is
// still the one that ProgramStatus returned.
func (c *Client) PasteIfStatus(ctx context.Context, session, block, text string, status []StatusRecord) error {
	return c.sendIfStatus(ctx, session, block, text, status, inputEvent{"paste", map[string]string{"text": text}})
}

// SendKeyIfStatus presses one key without modifiers, such as "enter", under
// the same condition as PasteIfStatus.
func (c *Client) SendKeyIfStatus(ctx context.Context, session, block, key string, status []StatusRecord) error {
	return c.sendIfStatus(ctx, session, block, "", status,
		inputEvent{"key", map[string]string{"action": "press", "key": key}},
		inputEvent{"key", map[string]string{"action": "release", "key": key}})
}

func (c *Client) sendIfStatus(ctx context.Context, session, block, text string, status []StatusRecord, events ...inputEvent) error {
	if len(status) == 0 {
		return ErrNotSent
	}
	type seen struct {
		ID        string `json:"id"`
		State     string `json:"state"`
		UpdatedAt string `json:"updated_at"`
	}
	args := struct {
		Session string       `json:"session"`
		Block   string       `json:"block"`
		Status  []seen       `json:"status"`
		Events  []inputEvent `json:"events"`
	}{Session: session, Block: block, Events: events}
	for _, r := range status {
		args.Status = append(args.Status, seen{r.ID, r.State, r.stamp})
	}
	const name = "do input-if-status"
	body, err := json.Marshal(args)
	if err != nil {
		return fmt.Errorf("rex %s: %w", name, err)
	}
	out, err := c.runScrub(ctx, name, body, textSecrets(text, body), "do", "-s", session, "-e", inputIfStatus, "--args", "-")
	if err != nil {
		return err
	}
	var result struct {
		Sent *bool `json:"sent"`
	}
	if err := json.Unmarshal(out, &result); err != nil || result.Sent == nil {
		return &Error{Command: name, Err: errors.New("the answer does not say whether the input was sent")}
	}
	if !*result.Sent {
		return ErrNotSent
	}
	return nil
}

// Tab is what NewSession and NewWindow start: a tab with one pane that runs
// Command in the folder CWD.
type Tab struct {
	Label    string   // the tab's name
	CWD      string   // an absolute folder
	Command  []string // the program and its arguments, one word each
	KeepOpen bool     // retain the pane after its program exits
	Direct   bool     // start the absolute command without a shell
}

// Started names the pane that NewSession or NewWindow made, and its tab.
type Started struct {
	SessionID string
	WindowID  string
	BlockID   string
}

// NewSession makes a session whose first tab runs tab.Command. It runs
// `rex new --cwd=DIR --window=TAB --interactive --json LABEL -- COMMAND...`.
// Normally the command runs through the interactive login shell with its
// startup files (~/.zshrc). A Direct tab instead uses --shell=none and an
// absolute command. The new tab does not take the focus of
// a Rex app.
//
// Like every create call, it is never tried again: when it fails, the
// session may exist anyway (a time limit, for example).
func (c *Client) NewSession(ctx context.Context, label string, tab Tab) (Started, error) {
	if err := checkTab("new", tab); err != nil {
		return Started{}, err
	}
	if badName(label) {
		return Started{}, &Error{Command: "new", Err: fmt.Errorf("invalid session name %q", label)}
	}
	args := []string{"new", "--cwd=" + tab.CWD, "--window=" + tab.Label, tab.shellFlag(), "--json"}
	if tab.KeepOpen {
		args = append(args, "--keep-open")
	}
	args = append(args, label, "--")
	args = append(args, tab.Command...)
	var r struct {
		SessionID string `json:"session_id"`
		Windows   []struct {
			WindowID string   `json:"window_id"`
			BlockIDs []string `json:"block_ids"`
		} `json:"initial_windows"`
	}
	if err := c.runJSON(ctx, "new", &r, args...); err != nil {
		return Started{}, err
	}
	if r.SessionID == "" || len(r.Windows) == 0 || len(r.Windows[0].BlockIDs) == 0 {
		return Started{}, &Error{Command: "new", Err: errors.New("the answer names no session or pane")}
	}
	return Started{SessionID: r.SessionID, WindowID: r.Windows[0].WindowID, BlockID: r.Windows[0].BlockIDs[0]}, nil
}

// NewWindow adds a tab to a session, like NewSession. It runs
// `rex window new --session=S --cwd=DIR --interactive --focus=false --json
// TAB -- COMMAND...`. With --focus=false, the tab that a Rex app shows stays
// the same.
func (c *Client) NewWindow(ctx context.Context, session string, tab Tab) (Started, error) {
	if err := checkTab("window new", tab); err != nil {
		return Started{}, err
	}
	if session == "" {
		return Started{}, &Error{Command: "window new", Err: errors.New("no session")}
	}
	args := []string{"window", "new", "--session=" + session, "--cwd=" + tab.CWD, tab.shellFlag(), "--focus=false", "--json"}
	if tab.KeepOpen {
		args = append(args, "--keep-open")
	}
	args = append(args, tab.Label, "--")
	args = append(args, tab.Command...)
	var r struct {
		WindowID string   `json:"window_id"`
		BlockIDs []string `json:"block_ids"`
	}
	if err := c.runJSON(ctx, "window new", &r, args...); err != nil {
		return Started{}, err
	}
	if len(r.BlockIDs) == 0 {
		return Started{}, &Error{Command: "window new", Err: errors.New("the answer names no pane")}
	}
	return Started{SessionID: session, WindowID: r.WindowID, BlockID: r.BlockIDs[0]}, nil
}

// RenameWindow gives a tab a new name. It runs `rex window rename -s SESSION
// WINDOW LABEL`.
func (c *Client) RenameWindow(ctx context.Context, session, window, label string) error {
	switch {
	case session == "" || badName(window):
		return &Error{Command: "window rename", Err: fmt.Errorf("invalid tab %q", window)}
	case badName(label):
		return &Error{Command: "window rename", Err: fmt.Errorf("invalid tab name %q", label)}
	}
	_, err := c.run(ctx, "window rename", nil, "window", "rename", "-s", session, window, label)
	return err
}

// RenameBlock gives a pane a new name. It runs `rex block rename -s SESSION
// BLOCK LABEL`.
func (c *Client) RenameBlock(ctx context.Context, session, block, label string) error {
	switch {
	case session == "" || badName(block):
		return &Error{Command: "block rename", Err: fmt.Errorf("invalid pane %q", block)}
	case badName(label):
		return &Error{Command: "block rename", Err: fmt.Errorf("invalid pane name %q", label)}
	}
	_, err := c.run(ctx, "block rename", nil, "block", "rename", "-s", session, block, label)
	return err
}

// RenameSession gives a session a new name. It runs `rex session rename
// SESSION LABEL`.
func (c *Client) RenameSession(ctx context.Context, session, label string) error {
	switch {
	case badName(session):
		return &Error{Command: "session rename", Err: fmt.Errorf("invalid session %q", session)}
	case badName(label):
		return &Error{Command: "session rename", Err: fmt.Errorf("invalid session name %q", label)}
	}
	_, err := c.run(ctx, "session rename", nil, "session", "rename", session, label)
	return err
}

// badName reports a name that the rex command line would read wrongly: one
// that starts with "-" is read as an option.
func badName(s string) bool { return s == "" || strings.HasPrefix(s, "-") }

func (tab Tab) shellFlag() string {
	if tab.Direct {
		return "--shell=none"
	}
	return "--interactive"
}

// checkTab rejects a tab that rex would start wrongly. A relative folder
// would depend on where rex runs.
func checkTab(cmd string, tab Tab) error {
	switch {
	case badName(tab.Label):
		return &Error{Command: cmd, Err: fmt.Errorf("invalid tab name %q", tab.Label)}
	case !strings.HasPrefix(tab.CWD, "/"):
		return &Error{Command: cmd, Err: fmt.Errorf("folder %q is not absolute", tab.CWD)}
	case len(tab.Command) == 0 || tab.Command[0] == "":
		return &Error{Command: cmd, Err: errors.New("no command")}
	case tab.Direct && !strings.HasPrefix(tab.Command[0], "/"):
		return &Error{Command: cmd, Err: errors.New("direct command is not absolute")}
	}
	return nil
}

// SendKeys presses keys such as "enter" or "ctrl+c" in a block.
func (c *Client) SendKeys(ctx context.Context, session, block string, keys ...string) error {
	if len(keys) == 0 {
		return nil
	}
	args := append([]string{"send-key", "-s", session, "-b", block}, keys...)
	_, err := c.run(ctx, "send-key", nil, args...)
	return err
}

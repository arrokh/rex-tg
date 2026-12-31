package claude

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Claude Code can move a conversation to the background: Left in an empty input
// opens the list of agents, and the session goes on in a process of Claude
// Code's own service, under a new session ID (seen live with 2.1.358). That
// service got its environment from the terminal that started it first, so
// REX_BLOCK in the hooks of a background session names an unrelated pane.
//
// Claude Code keeps one file per process in <config>/sessions/<pid>.json. The
// background process has kind "bg" and a jobId. The process in the terminal
// that the session came from has the same value in parkedJobId.

// Background is a session that runs in Claude Code's background service.
type Background struct {
	Started time.Time // when its process began; its transcript starts with a copy of older lines
	CWD     string    // the folder that the session was started in
	Client  int       // PID of the claude process in the terminal it came from; 0 when there is none
}

type sessionFile struct {
	PID         int    `json:"pid"`
	SessionID   string `json:"sessionId"`
	CWD         string `json:"cwd"`
	StartedAt   int64  `json:"startedAt"` // Unix ms
	Kind        string `json:"kind"`
	JobID       string `json:"jobId"`
	ParkedJobID string `json:"parkedJobId"`
}

const maxSessionFile = 64 << 10

// FindBackground looks up a session by the path of its transcript,
// <config>/projects/<folder>/<id>.jsonl. It returns false when the session is
// not known to run in the background.
func FindBackground(transcript, sessionID string) (Background, bool) {
	if transcript == "" || sessionID == "" {
		return Background{}, false
	}
	projects := filepath.Dir(filepath.Dir(transcript))
	if filepath.Base(projects) != "projects" {
		return Background{}, false
	}
	dir := filepath.Join(filepath.Dir(projects), "sessions")
	ents, err := os.ReadDir(dir)
	if err != nil {
		return Background{}, false
	}
	var files []sessionFile
	var own sessionFile
	for _, e := range ents {
		if !e.Type().IsRegular() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		if fi, err := e.Info(); err != nil || fi.Size() > maxSessionFile {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		var f sessionFile
		if err != nil || json.Unmarshal(b, &f) != nil || f.PID <= 0 {
			continue // being written, or not a session file
		}
		if f.SessionID == sessionID && f.Kind == "bg" {
			own = f
		}
		files = append(files, f)
	}
	if own.PID == 0 {
		return Background{}, false
	}
	for _, f := range files {
		// Resumed in a terminal later: the background file is left over.
		if f.SessionID == sessionID && f.Kind != "bg" && f.StartedAt > own.StartedAt {
			return Background{}, false
		}
	}
	bg := Background{CWD: own.CWD}
	if own.StartedAt > 0 {
		bg.Started = time.UnixMilli(own.StartedAt)
	}
	for _, f := range files {
		if own.JobID == "" || f.ParkedJobID != own.JobID || f.Kind == "bg" {
			continue
		}
		if bg.Client != 0 { // two terminals: nobody knows which one
			bg.Client = 0
			break
		}
		bg.Client = f.PID
	}
	return bg, true
}

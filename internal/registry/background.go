package registry

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"rex-tg/internal/agents"
	"rex-tg/internal/agents/claude"
)

// maxAncestors is how far a claude process can be below the pane's process
// (cux, a shell script, …).
const maxAncestors = 8

// backgroundReport handles a report of a Claude Code session that runs in the
// background. The report's REX_BLOCK is not the session's pane, so it is never
// used: the pane is the one whose agent process is, or started, the claude
// process that the session came from. skip is true when there is no such pane;
// then the report changes nothing. moved says when the session went to
// the background, and its folder: a report has the folder of the agent's last
// command.
func (r *Registry) backgroundReport(ctx context.Context, rep *HookReport) (moved claude.Background, skip bool, err error) {
	if rep.Runtime != agents.Claude {
		return claude.Background{}, false, nil
	}
	var p hookPayload
	if len(rep.Payload) == 0 || json.Unmarshal(rep.Payload, &p) != nil {
		return claude.Background{}, rep.Background, nil // Hook reports a bad payload
	}
	transcript := p.TranscriptPath
	if transcript == "" { // PermissionRequest carries no path
		if c, ok, err := r.st.ConversationByNative(ctx, agents.Claude, p.SessionID); err != nil {
			return claude.Background{}, false, fmt.Errorf("registry: find conversation: %w", err)
		} else if ok {
			transcript = c.Transcript
		}
	}
	bg, ok := claude.FindBackground(transcript, p.SessionID)
	if !ok {
		return claude.Background{}, rep.Background, nil
	}
	if bg.Client == 0 {
		return claude.Background{}, true, nil
	}
	above := map[int]bool{bg.Client: true}
	for pid, i := bg.Client, 0; i < maxAncestors; i++ {
		pid, err = r.opt.ParentPID(pid)
		if err != nil || pid <= 1 {
			break
		}
		above[pid] = true
	}
	panes, err := r.st.Panes(ctx)
	if err != nil {
		return claude.Background{}, false, fmt.Errorf("registry: list panes: %w", err)
	}
	for _, pane := range panes {
		if pane.Host != r.opt.Host {
			continue
		}
		mem := r.memFor(ctx, pane)
		if !mem.hasProc || !above[mem.proc.pid] {
			continue
		}
		// The process can have changed since the last look, and PIDs are reused.
		proc, err := r.rx.Process(ctx, pane.Session, pane.Block)
		if err != nil || !above[proc.Foreground.PID] {
			continue
		}
		rep.RexBlock, rep.RexSession = pane.Block, pane.Session
		return bg, false, nil
	}
	return claude.Background{}, true, nil
}

// psParent runs `ps -o ppid= -p <pid>`.
func psParent(pid int) (int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ps", "-o", "ppid=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return 0, fmt.Errorf("registry: parent of pid %d: %w", pid, err)
	}
	return strconv.Atoi(strings.TrimSpace(string(out)))
}

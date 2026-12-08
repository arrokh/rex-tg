package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"time"

	"rex-tg/internal/agents"
	"rex-tg/internal/agents/claude"
	"rex-tg/internal/rex"
)

const managedClaudeProvenanceVersion = 2 // v1 was argv-only keep-open provenance

func (d *daemon) managedClaudeLaunch() (claude.ManagedLaunch, error) {
	return claude.ResolveManagedLaunch(d.home, d.cfg.Input(agents.Claude).Launch)
}

func (d *daemon) managedClaudeProcessLaunch(name string) (claude.ManagedLaunch, error) {
	if name == "cux" {
		argv := d.cfg.Agents.CuxLaunch
		if len(argv) == 0 || argv[0] != claude.ManagedCux {
			return claude.ManagedLaunch{}, errors.New("agents.cux_launch must use the managed-cux selector")
		}
		return claude.ResolveManagedLaunch(d.home, argv)
	}
	return d.managedClaudeLaunch()
}

func localClaudeRex(who rex.Whoami) bool {
	p := who.Principal
	return p.Kind == "peer" && p.Transport == "unix" && p.UID != nil && *p.UID == os.Getuid() && who.HostID != "" && who.InstanceID != ""
}

func (d *daemon) managedClaudeBlock(ctx context.Context, who rex.Whoami, session, window, block string) bool {
	if !localClaudeRex(who) || session == "" || window == "" || block == "" {
		return false
	}
	blocks, err := d.rx.Blocks(ctx, session)
	return err == nil && slices.ContainsFunc(blocks, func(b rex.Block) bool {
		return b.ID == block && b.WindowID == window && b.HostID == who.HostID
	})
}

func (d *daemon) rememberManagedClaude(ctx context.Context, st rex.Started, launch claude.ManagedLaunch, before rex.Whoami, cwd string, oldPID int) error {
	if !d.managedClaudeBlock(ctx, before, st.SessionID, st.WindowID, st.BlockID) {
		return errors.New("cannot verify the new managed Claude Rex block")
	}
	deadline := time.Now().Add(d.timing.NewAgentWait)
	for {
		proc, err := d.rx.Process(ctx, st.SessionID, st.BlockID)
		fg := proc.Foreground
		if err == nil && fg.PID != oldPID && fg.CWD == cwd && proc.DirectExecutable(fg.PID, launch.Executable) {
			who, err := d.rx.Whoami(ctx)
			if err != nil || !localClaudeRex(who) || who.InstanceID != before.InstanceID || who.HostID != before.HostID {
				return errors.New("rex identity changed during the managed Claude launch")
			}
			p := keepOpenProvenance{
				Version: managedClaudeProvenanceVersion, Instance: who.InstanceID, Host: who.HostID,
				Session: st.SessionID, Block: st.BlockID, Window: st.WindowID, Runtime: agents.Claude,
				Launcher: launch.Fingerprint(), PID: fg.PID,
			}
			data, err := json.Marshal(p)
			if err != nil {
				return err
			}
			added, err := d.st.InsertKey(ctx, keepOpenProvenanceKey(p.Host, p.Session, p.Block), string(data))
			if err == nil && !added {
				return errors.New("the managed Claude Rex block already has launch provenance")
			}
			return err
		}
		if rex.IsGone(err) || proc.LastExit != nil || !time.Now().Before(deadline) || !sleepCtx(ctx, d.timing.NewAgentPoll) {
			return errors.New("the managed Claude executable was not the direct Rex child")
		}
	}
}

func (d *daemon) managedClaudeProvenance(ctx context.Context, who rex.Whoami, session, block, fingerprint string) (keepOpenProvenance, bool) {
	if !localClaudeRex(who) {
		return keepOpenProvenance{}, false
	}
	text, ok, err := d.st.Get(ctx, keepOpenProvenanceKey(who.HostID, session, block))
	var p keepOpenProvenance
	if err != nil || !ok || json.Unmarshal([]byte(text), &p) != nil ||
		p.Version != managedClaudeProvenanceVersion || p.Instance != who.InstanceID || p.Host != who.HostID ||
		p.Runtime != agents.Claude || p.Session != session || p.Block != block || p.Launcher != fingerprint || p.PID <= 0 ||
		!d.managedClaudeBlock(ctx, who, session, p.Window, block) {
		return keepOpenProvenance{}, false
	}
	return p, true
}

func (d *daemon) managedClaudeResumePin(ctx context.Context, op recreateOperation) (claude.ManagedLaunch, keepOpenProvenance, bool) {
	launch, err := d.managedClaudeProcessLaunch(op.ProcessName)
	if err != nil || op.Version != managedClaudeProvenanceVersion || launch.Fingerprint() != op.LauncherFingerprint ||
		!launch.MatchesTranscript(op.CWD, op.NativeID, op.Transcript) {
		return claude.ManagedLaunch{}, keepOpenProvenance{}, false
	}
	who, err := d.rx.Whoami(ctx)
	if err != nil {
		return claude.ManagedLaunch{}, keepOpenProvenance{}, false
	}
	p, ok := d.managedClaudeProvenance(ctx, who, op.Session, op.NewBlock, op.LauncherFingerprint)
	return launch, p, ok && p.PID != op.PID && p.Window == op.NewWindow
}

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"rex-tg/internal/agents"
	"rex-tg/internal/agents/codex"
	"rex-tg/internal/rex"
)

const managedCodexProvenanceVersion = 3

func (d *daemon) managedCodexLaunch() (codex.ManagedLaunch, error) {
	return codex.ResolveManagedLaunch(d.home, d.cfg.Input(agents.Codex).Launch)
}

// rememberManagedCodex records proof only after Rex reports the pinned binary
// as the direct child and foreground process of the authenticated local block.
func (d *daemon) rememberManagedCodex(ctx context.Context, st rex.Started, launch codex.ManagedLaunch, before rex.Whoami, cwd string, oldPID int) error {
	if !d.managedClaudeBlock(ctx, before, st.SessionID, st.WindowID, st.BlockID) {
		return errors.New("cannot verify the new managed Codex Rex block")
	}
	deadline := time.Now().Add(d.timing.NewAgentWait)
	for {
		proc, err := d.rx.Process(ctx, st.SessionID, st.BlockID)
		fg := proc.Foreground
		if err == nil && fg.PID != oldPID && fg.CWD == cwd && proc.DirectExecutable(fg.PID, launch.Executable) {
			who, err := d.rx.Whoami(ctx)
			if err != nil || !localClaudeRex(who) || who.InstanceID != before.InstanceID || who.HostID != before.HostID ||
				!d.managedClaudeBlock(ctx, who, st.SessionID, st.WindowID, st.BlockID) {
				return errors.New("rex identity changed during the managed Codex launch")
			}
			p := keepOpenProvenance{
				Version: managedCodexProvenanceVersion, Instance: who.InstanceID, Host: who.HostID,
				Session: st.SessionID, Block: st.BlockID, Window: st.WindowID, Runtime: agents.Codex,
				Launcher: launch.Fingerprint(), PID: fg.PID,
			}
			data, err := json.Marshal(p)
			if err != nil {
				return err
			}
			added, err := d.st.InsertKey(ctx, keepOpenProvenanceKey(p.Host, p.Session, p.Block), string(data))
			if err == nil && !added {
				return errors.New("the managed Codex Rex block already has launch provenance")
			}
			return err
		}
		if rex.IsGone(err) || proc.LastExit != nil || !time.Now().Before(deadline) || !sleepCtx(ctx, d.timing.NewAgentPoll) {
			return errors.New("the managed Codex executable was not the direct Rex child")
		}
	}
}

func (d *daemon) managedCodexProvenance(ctx context.Context, who rex.Whoami, session, block, fingerprint string) (keepOpenProvenance, bool) {
	if !localClaudeRex(who) {
		return keepOpenProvenance{}, false
	}
	text, found, err := d.st.Get(ctx, keepOpenProvenanceKey(who.HostID, session, block))
	var p keepOpenProvenance
	if err != nil || !found || json.Unmarshal([]byte(text), &p) != nil ||
		p.Version != managedCodexProvenanceVersion || p.Instance != who.InstanceID || p.Host != who.HostID ||
		p.Session != session || p.Block != block || p.Runtime != agents.Codex || p.Launcher != fingerprint || p.PID <= 0 ||
		!d.managedClaudeBlock(ctx, who, session, p.Window, block) {
		return keepOpenProvenance{}, false
	}
	return p, true
}

func (d *daemon) managedCodexResumePin(ctx context.Context, op recreateOperation) (codex.ManagedLaunch, keepOpenProvenance, bool) {
	launch, err := d.managedCodexLaunch()
	if err != nil || op.Version != managedCodexProvenanceVersion || launch.Fingerprint() != op.LauncherFingerprint ||
		!launch.MatchesTranscript(op.NativeID, op.Transcript) {
		return codex.ManagedLaunch{}, keepOpenProvenance{}, false
	}
	// op.Host is the registry-local host key; Rex reports a distinct HostID.
	who, err := d.rx.Whoami(ctx)
	if err != nil || !localClaudeRex(who) || who.InstanceID == "" {
		return codex.ManagedLaunch{}, keepOpenProvenance{}, false
	}
	provenance, ok := d.managedCodexProvenance(ctx, who, op.Session, op.NewBlock, op.LauncherFingerprint)
	if !ok || provenance.PID == op.PID || provenance.Window != op.NewWindow {
		return codex.ManagedLaunch{}, keepOpenProvenance{}, false
	}
	proc, err := d.rx.Process(ctx, op.Session, op.NewBlock)
	if err != nil || proc.Foreground.CWD != op.CWD || !proc.DirectExecutable(provenance.PID, launch.Executable) {
		return codex.ManagedLaunch{}, keepOpenProvenance{}, false
	}
	return launch, provenance, true
}

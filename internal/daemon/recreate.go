package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"rex-tg/internal/agents"
	"rex-tg/internal/agents/pi"
	"rex-tg/internal/registry"
	"rex-tg/internal/rex"
	"rex-tg/internal/store"
)

const recreateOperationPrefix = "recreate_operation:"

const (
	recreateExitSent     = "exit_sent"
	recreateExitObserved = "exit_observed"
	recreateLaunchIssued = "launch_issued"
	recreateComplete     = "complete"
)

type recreateOperation struct {
	Version             int            `json:"version"`
	Phase               string         `json:"phase"`
	ThreadID            int64          `json:"thread_id"`
	ChatID              int64          `json:"chat_id"`
	MessageThreadID     int64          `json:"message_thread_id"`
	ConversationID      int64          `json:"conversation_id"`
	PaneID              int64          `json:"pane_id"`
	Host                string         `json:"host"`
	Session             string         `json:"session"`
	Block               string         `json:"block"`
	PID                 int            `json:"pid"`
	ProcessName         string         `json:"process_name"`
	Runtime             agents.Runtime `json:"runtime"`
	NativeID            string         `json:"native_id"`
	Transcript          string         `json:"transcript"`
	CWD                 string         `json:"cwd"`
	LauncherFingerprint string         `json:"launcher_fingerprint"`
	CreatedAt           time.Time      `json:"created_at"`
	ExpiresAt           time.Time      `json:"expires_at"`
	NewWindow           string         `json:"new_window,omitempty"`
	NewBlock            string         `json:"new_block,omitempty"`
}

func recreateOperationKey(threadID int64) string {
	return fmt.Sprintf("%s%d", recreateOperationPrefix, threadID)
}

func (d *daemon) recreateCommand(th store.Thread, updateID int64, args string) {
	reply := func(text string) {
		d.replyTopic(th, fmt.Sprintf("%d:recreate", updateID), text)
	}
	if strings.TrimSpace(args) != "" {
		reply("Usage: /recreate")
		return
	}
	if d.recreating[th.ID] || d.busy[th.ID] || d.delivering[th.ID] != nil {
		reply("⛔ /recreate needs an idle topic with no message being delivered.")
		return
	}
	if op, ok, err := d.loadRecreateOperation(th.ID); err != nil {
		d.log.Warn("recreate: read operation", "thread", th.ID, "err", err)
		reply("⛔ An earlier /recreate has an unresolved outcome. Inspect the Rex pane and /agents before trying again.")
		return
	} else if ok && op.Phase == recreateComplete {
		if err := d.completeRecreateOperation(op); err != nil {
			d.log.Warn("recreate: remove completed operation", "thread", th.ID, "err", err)
			reply("⛔ The previous /recreate record could not be cleared. Inspect the Rex pane and /agents before trying again.")
			return
		}
	} else if ok {
		reply("⛔ An earlier /recreate has an unresolved outcome. Inspect the Rex pane and /agents before trying again.")
		return
	}
	d.recreating[th.ID] = true
	d.busy[th.ID] = true // hold queued deliveries until this operation ends
	d.spawn(func() {
		defer d.emit(evRecreateDone{threadID: th.ID})
		d.runPiRecreate(th, updateID)
	})
}

func (d *daemon) runPiRecreate(th store.Thread, updateID int64) {
	reply := func(text string) {
		d.replyTopic(th, fmt.Sprintf("%d:recreate", updateID), text)
	}
	fail := func(text string) { reply("⛔ " + text) }
	ctx := d.ctx
	unlock := d.lockTopic(th.ID)
	defer unlock()

	if d.paused.Load() {
		fail("Typing is paused. Use /unpause before /recreate.")
		return
	}
	binding, ok := d.topicBinding(th.ID, th.CurrentConversationID)
	if !ok || binding.thread.Status != store.ThreadLive || binding.thread.ChatID != d.ownerChat ||
		binding.conv.Runtime != agents.Pi || binding.conv.NativeID == "" || binding.conv.Transcript == "" ||
		binding.conv.CWD == "" || !filepath.IsAbs(binding.conv.Transcript) || !filepath.IsAbs(binding.conv.CWD) ||
		!binding.hasPane || !binding.pane.GoneAt.IsZero() || binding.pane.PID <= 0 || binding.pane.Host == "" ||
		binding.pane.Session == "" || binding.pane.Block == "" || binding.pane.ProcessName == "" ||
		binding.pane.Source != store.SourceHook || binding.pane.State != "idle" {
		fail("This needs a live, hook-verified Pi session in an idle pane.")
		return
	}
	queued, err := d.st.QueuedInbound(ctx, th.ID)
	if err != nil || len(queued) != 0 {
		fail("This needs an empty message queue and no in-flight delivery.")
		return
	}
	alerts, err := d.st.OpenAlerts(ctx, th.ID)
	if err != nil || len(alerts) != 0 {
		fail("This needs an idle Pi with no open prompt.")
		return
	}
	ready, _, err := d.reg.Ready(ctx, binding.pane.ID, d.now())
	if err != nil || !ready {
		fail("This Pi has not reported a safely idle state.")
		return
	}
	if err := verifyPiTranscript(binding.conv); err != nil {
		fail("The saved Pi session and transcript could not be verified.")
		return
	}
	launch := append([]string(nil), d.cfg.Input(agents.Pi).Launch...)
	if len(launch) == 0 || launch[0] == "" {
		fail("The configured Pi launch command is empty.")
		return
	}
	if topic := d.checkTopic(binding.thread); topic != topicCheckPresent {
		if topic == topicCheckDeleted {
			d.detachDeletedTopic(binding)
			fail("The Telegram topic was deleted; Pi was not stopped or replaced.")
		} else {
			fail("The Telegram topic could not be verified; Pi was not stopped.")
		}
		return
	}

	op := recreateOperation{
		Version: 1, ThreadID: binding.thread.ID, ChatID: binding.thread.ChatID,
		MessageThreadID: binding.thread.MessageThreadID, ConversationID: binding.conv.ID, PaneID: binding.pane.ID,
		Host: binding.pane.Host, Session: binding.pane.Session, Block: binding.pane.Block, PID: binding.pane.PID,
		ProcessName: binding.pane.ProcessName, Runtime: binding.conv.Runtime, NativeID: binding.conv.NativeID,
		Transcript: binding.conv.Transcript, CWD: binding.conv.CWD,
		LauncherFingerprint: launcherFingerprint(launch), CreatedAt: d.now(),
	}
	if err := d.checkPiRecreateTarget(ctx, op, binding.pane); err != nil {
		fail("The exact idle Pi process is no longer in front; nothing was sent.")
		return
	}
	check := func() error {
		if err := d.deliveryCheck(ctx, th.ID, binding.pane); err != nil {
			return err
		}
		return d.checkPiRecreateTarget(ctx, op, binding.pane)
	}
	if _, err := d.settlePiVimChecked(ctx, binding.pane, vimNormal, check); err != nil {
		fail("The Pi input editor could not be safely settled; nothing was sent.")
		return
	}
	if err := check(); err != nil {
		fail("The exact idle Pi process changed; nothing was sent.")
		return
	}
	if err := d.verifyPiNeutralPrompt(ctx, binding.pane); err != nil {
		fail("Could not verify Pi's neutral empty idle prompt; nothing was sent.")
		return
	}
	if err := d.deliveryCheck(ctx, th.ID, binding.pane); err != nil {
		fail("The topic or Pi process changed; nothing was sent.")
		return
	}
	queued, err = d.st.QueuedInbound(ctx, th.ID)
	if err != nil || len(queued) != 0 {
		fail("A message is waiting; nothing was sent.")
		return
	}
	alerts, err = d.st.OpenAlerts(ctx, th.ID)
	if err != nil || len(alerts) != 0 {
		fail("A prompt is open; nothing was sent.")
		return
	}
	if err := d.verifyPiNeutralPrompt(ctx, binding.pane); err != nil {
		fail("Could not verify Pi's neutral empty idle prompt; nothing was sent.")
		return
	}

	// This durable intent is written before the one non-retryable key call.
	// A lost Rex reply is never permission to press Ctrl+D again.
	op.Phase = recreateExitSent
	op.ExpiresAt = d.now().Add(d.timing.RecreateExitWait + 2*d.timing.NewAgentPoll)
	if err := d.saveRecreateOperation(op); err != nil {
		d.log.Warn("recreate: save exit intent", "thread", th.ID, "err", err)
		fail("The restart intent could not be saved; nothing was sent.")
		return
	}
	if err := check(); err != nil {
		_ = d.completeRecreateOperation(op)
		fail("The exact Pi process changed before Ctrl+D; nothing was sent.")
		return
	}
	if topic := d.checkTopic(binding.thread); topic != topicCheckPresent {
		_ = d.completeRecreateOperation(op)
		if topic == topicCheckDeleted {
			d.detachDeletedTopic(binding)
			fail("The Telegram topic was deleted; Pi was not stopped or replaced.")
		} else {
			fail("The Telegram topic could not be verified; Pi was not stopped.")
		}
		return
	}
	if err := d.verifyPiNeutralPrompt(ctx, binding.pane); err != nil {
		_ = d.completeRecreateOperation(op)
		fail("Could not verify Pi's neutral empty idle prompt; nothing was sent.")
		return
	}
	if err := check(); err != nil {
		_ = d.completeRecreateOperation(op)
		fail("The exact Pi process changed before Ctrl+D; nothing was sent.")
		return
	}
	if err := d.rx.SendKeys(ctx, binding.pane.Session, binding.pane.Block, "ctrl+d"); err != nil {
		d.log.Warn("recreate: Ctrl+D outcome unknown", "thread", th.ID, "err", err)
		fail("Ctrl+D may have reached Pi, but its exit is unknown. Nothing was retried or relaunched; inspect the pane and /agents.")
		return
	}

	if !d.waitPiExit(ctx, op) {
		if d.oldPiStillForeground(ctx, op) {
			_ = d.completeRecreateOperation(op)
			fail("Pi did not exit before the bounded wait ended. Nothing was sent again or relaunched.")
		} else {
			fail("Ctrl+D was sent once, but Pi's exit could not be confirmed. Nothing was relaunched; inspect the pane and /agents.")
		}
		return
	}
	op.Phase = recreateExitObserved
	op.ExpiresAt = time.Time{}
	if err := d.saveRecreateOperation(op); err != nil {
		d.log.Warn("recreate: save observed exit", "thread", th.ID, "err", err)
		fail("Pi exited, but its restart state could not be saved. No resume was launched.")
		return
	}
	if !d.waitRecreateTopicOffline(ctx, op) {
		fail("Pi exited, but its topic did not reach the expected offline state. No resume was launched.")
		return
	}
	if !d.validateOfflineRecreate(op) {
		_ = d.completeRecreateOperation(op)
		fail("The topic or original Rex pane changed after Pi exited. No resume was launched.")
		return
	}
	offlineThread, err := d.st.Thread(ctx, op.ThreadID)
	if err != nil {
		fail("The original topic could not be rechecked. No resume was launched.")
		return
	}
	switch d.checkTopic(offlineThread) {
	case topicCheckPresent:
	case topicCheckDeleted:
		if b, ok := d.topicBinding(op.ThreadID, op.ConversationID); ok {
			d.detachDeletedTopic(b)
		}
		_ = d.completeRecreateOperation(op)
		fail("The Telegram topic was deleted after Pi exited; no replacement was made.")
		return
	default:
		_ = d.completeRecreateOperation(op)
		fail("The Telegram topic could not be verified after Pi exited. No resume was launched.")
		return
	}
	if !d.validateOfflineRecreate(op) {
		_ = d.completeRecreateOperation(op)
		fail("The original topic changed before launch. No resume was launched.")
		return
	}

	started, launchErr := d.launchPiResume(ctx, &op, launch)
	if launchErr != nil {
		d.log.Warn("recreate: launch exact Pi resume", "thread", th.ID, "err", launchErr)
		if op.Phase != recreateLaunchIssued {
			_ = d.completeRecreateOperation(op)
			fail("Pi exited, but the exact resume could not be started. The old topic remains open.")
		} else {
			fail("The resume launch outcome is unknown. It will not be repeated; inspect the new tab and /agents.")
		}
		return
	}
	op.NewWindow, op.NewBlock = started.WindowID, started.BlockID
	if err := d.saveRecreateOperation(op); err != nil {
		d.log.Warn("recreate: save started tab", "thread", th.ID, "err", err)
		fail("The resume tab may have started, but its outcome could not be saved. It will not be repeated; inspect /agents.")
		return
	}
	if !d.waitExactPiResume(ctx, op, started) {
		fail("Pi started in a new tab, but the exact native session and transcript were not confirmed. It was not attached to this topic or relaunched.")
		return
	}
	if err := d.completeRecreateOperation(op); err != nil {
		d.log.Warn("recreate: complete operation", "thread", th.ID, "err", err)
	}
	reply("♻️ Pi resumed the same session in a new tab. This topic and its history were kept.")
}

func verifyPiTranscript(conv store.Conversation) error {
	f, err := os.Open(conv.Transcript)
	if err != nil {
		return err
	}
	defer f.Close()
	h, err := pi.New().ReadHeader(f)
	if err != nil {
		return err
	}
	if h.SessionID != conv.NativeID || h.CWD != conv.CWD {
		return errors.New("pi transcript identity changed")
	}
	return nil
}

func launcherFingerprint(argv []string) string {
	b, _ := json.Marshal(argv)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func piResumeCommand(launch []string, transcript string) []string {
	cmd := append([]string(nil), launch...)
	return append(cmd, "--session", transcript)
}

func piNeutralEmptyPrompt(screen string) bool {
	if strings.TrimSpace(screen) == "" || screenHasPrompt(lastLines(screen, alertLines), nil) {
		return false
	}
	lines := strings.Split(strings.TrimRight(screen, "\n"), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		if line == ">" || (strings.HasPrefix(line, "│") && strings.HasSuffix(line, "│") && strings.TrimSpace(strings.Trim(line, "│ ")) == ">") {
			return true
		}
		break
	}
	return piNeutralEmptyPiEditor(lines)
}

func piNeutralEmptyPiEditor(lines []string) bool {
	if len(lines) < 5 {
		return false
	}
	// Pi 1.8 frames its empty editor between matching horizontal rules and
	// places the cwd and model/context indicators immediately beneath it.
	separator := strings.TrimSpace(lines[len(lines)-3])
	if len(separator) < 20 || strings.Trim(separator, "─") != "" ||
		strings.TrimSpace(lines[len(lines)-2]) == "" ||
		strings.TrimSpace(lines[len(lines)-1]) == "" {
		return false
	}
	if strings.TrimSpace(lines[len(lines)-5]) != separator || strings.TrimSpace(lines[len(lines)-4]) != "" {
		return false
	}
	cwd := strings.TrimSpace(lines[len(lines)-2])
	if !strings.HasPrefix(cwd, "/") || strings.ContainsAny(cwd, "\t\r") {
		return false
	}
	footer := strings.TrimSpace(lines[len(lines)-1])
	return strings.Contains(footer, "(auto)") || strings.Contains(footer, "(thinking)")
}

func (d *daemon) verifyPiNeutralPrompt(ctx context.Context, pane store.Pane) error {
	first, err := d.rx.Capture(ctx, pane.Session, pane.Block)
	if err != nil || !piNeutralEmptyPrompt(first) {
		return errors.New("not at a verified empty Pi prompt")
	}
	if !sleepCtx(ctx, d.timing.VimPoll) {
		return ctx.Err()
	}
	second, err := d.rx.Capture(ctx, pane.Session, pane.Block)
	if err != nil || first != second || !piNeutralEmptyPrompt(second) {
		return errors.New("pi prompt was not stable")
	}
	return nil
}

func (d *daemon) checkPiRecreateTarget(ctx context.Context, op recreateOperation, pane store.Pane) error {
	if d.paused.Load() {
		return errPausedBefore
	}
	if err := d.deliveryCheck(ctx, op.ThreadID, pane); err != nil {
		return err
	}
	current, conv, ok, err := d.st.CurrentTopicConversation(ctx, op.ThreadID, op.ConversationID)
	if err != nil || !ok || current.ChatID != op.ChatID || current.MessageThreadID != op.MessageThreadID ||
		conv.Runtime != agents.Pi || conv.NativeID != op.NativeID || conv.Transcript != op.Transcript || conv.CWD != op.CWD {
		return errors.New("recreate topic binding changed")
	}
	proc, err := d.rx.Process(ctx, op.Session, op.Block)
	if err != nil {
		return err
	}
	if proc.Foreground.PID != op.PID || proc.Foreground.Name != op.ProcessName || proc.Foreground.CWD != op.CWD ||
		!registry.AgentInFront(proc, op.PID, op.ProcessName) {
		return errors.New("pi is not the expected foreground process")
	}
	rt, ok := registry.Detect(d.rules, proc.Foreground)
	if !ok || rt != agents.Pi {
		return errors.New("foreground process is not Pi")
	}
	return nil
}

func (d *daemon) waitPiExit(ctx context.Context, op recreateOperation) bool {
	deadline := time.Now().Add(d.timing.RecreateExitWait)
	for {
		if ctx.Err() != nil {
			return false
		}
		proc, err := d.rx.Process(ctx, op.Session, op.Block)
		if err == nil && piExitConfirmed(proc, op.PID) {
			return true
		}
		if rex.IsGone(err) {
			return false
		}
		if !time.Now().Before(deadline) {
			return false
		}
		if !sleepCtx(ctx, d.timing.NewAgentPoll) {
			return false
		}
	}
}

func piExitConfirmed(proc rex.Process, expectedPID int) bool {
	if expectedPID <= 0 || proc.LastExit == nil || proc.Foreground.PID == expectedPID {
		return false
	}
	for _, p := range proc.Ancestors {
		if p.PID == expectedPID {
			return false
		}
	}
	return proc.Child == nil || proc.Child.PID != expectedPID
}

func (d *daemon) oldPiStillForeground(ctx context.Context, op recreateOperation) bool {
	proc, err := d.rx.Process(ctx, op.Session, op.Block)
	return err == nil && proc.Foreground.PID == op.PID && proc.Foreground.Name == op.ProcessName
}

func (d *daemon) waitRecreateTopicOffline(ctx context.Context, op recreateOperation) bool {
	deadline := time.Now().Add(max(d.timing.RecreateExitWait, d.timing.NewAgentWait))
	for {
		th, err := d.st.Thread(ctx, op.ThreadID)
		if err == nil && th.Status == store.ThreadOffline && th.CurrentConversationID == op.ConversationID {
			return true
		}
		if ctx.Err() != nil || !time.Now().Before(deadline) {
			return false
		}
		if !sleepCtx(ctx, d.timing.NewAgentPoll) {
			return false
		}
	}
}

func (d *daemon) validateOfflineRecreate(op recreateOperation) bool {
	th, conv, ok, err := d.st.CurrentTopicConversation(d.ctx, op.ThreadID, op.ConversationID)
	if err != nil || !ok || th.Status != store.ThreadOffline || th.ChatID != op.ChatID || th.MessageThreadID != op.MessageThreadID ||
		conv.Runtime != op.Runtime || conv.NativeID != op.NativeID || conv.Transcript != op.Transcript || conv.CWD != op.CWD {
		return false
	}
	pane, err := d.st.Pane(d.ctx, op.PaneID)
	if err != nil || pane.ID != op.PaneID || pane.Host != op.Host || pane.Session != op.Session || pane.Block != op.Block ||
		pane.ConversationID != 0 || pane.LastConversationID != op.ConversationID || !pane.GoneAt.IsZero() {
		return false
	}
	proc, err := d.rx.Process(d.ctx, op.Session, op.Block)
	if err != nil || !piExitConfirmed(proc, op.PID) {
		return false
	}
	if _, isAgent := registry.Detect(d.rules, proc.Foreground); isAgent {
		return false
	}
	return true
}

func (d *daemon) launchPiResume(ctx context.Context, op *recreateOperation, launch []string) (rex.Started, error) {
	if launcherFingerprint(launch) != op.LauncherFingerprint || len(launch) == 0 || launch[0] == "" {
		return rex.Started{}, errors.New("configured Pi launcher changed")
	}
	if !filepath.IsAbs(op.CWD) || !filepath.IsAbs(op.Transcript) || op.Runtime != agents.Pi {
		return rex.Started{}, errors.New("invalid exact Pi resume identity")
	}
	var started rex.Started
	called := false
	d.newMu.Lock()
	defer d.newMu.Unlock()
	err := WithNewSessionLock(ctx, d.cfg.State.Dir, func() error {
		sessions, err := d.rx.Sessions(ctx)
		if err != nil {
			return err
		}
		found := false
		for _, s := range sessions {
			if s.ID == op.Session {
				found = true
				break
			}
		}
		if !found {
			return errors.New("original Rex session is absent")
		}
		tab := rex.Tab{
			Label: "recreate · pi", CWD: op.CWD, Command: piResumeCommand(launch, op.Transcript),
		}
		op.Phase = recreateLaunchIssued
		if err := d.saveRecreateOperation(*op); err != nil {
			return err
		}
		d.reg.SuppressGuessFor(op.ConversationID, true)
		called = true
		started, err = d.rx.NewWindow(ctx, op.Session, tab)
		return err
	})
	if err != nil {
		if !called {
			return rex.Started{}, err
		}
		return rex.Started{}, fmt.Errorf("resume launch may have happened: %w", err)
	}
	return started, nil
}

func (d *daemon) waitExactPiResume(ctx context.Context, op recreateOperation, started rex.Started) bool {
	if started.SessionID != op.Session || started.BlockID == "" || started.BlockID == op.Block {
		return false
	}
	deadline := time.Now().Add(d.timing.NewAgentWait)
	for {
		if ctx.Err() != nil {
			return false
		}
		pane, found, err := d.st.PaneByBlock(ctx, op.Host, started.BlockID)
		if err == nil && found && pane.Session == op.Session && pane.Block == started.BlockID && pane.ID != op.PaneID &&
			pane.ConversationID != 0 && pane.PID > 0 && pane.PID != op.PID && pane.Source == store.SourceHook && pane.GoneAt.IsZero() {
			conv, err := d.st.Conversation(ctx, pane.ConversationID)
			if err == nil && conv.Runtime == agents.Pi && conv.NativeID == op.NativeID && conv.Transcript == op.Transcript && conv.CWD == op.CWD && conv.ThreadID == op.ThreadID {
				th, currentConv, ok, err := d.st.CurrentTopicConversation(ctx, op.ThreadID, op.ConversationID)
				if err == nil && ok && th.Status == store.ThreadLive && currentConv.ID == conv.ID {
					proc, err := d.rx.Process(ctx, pane.Session, pane.Block)
					if err == nil && proc.Foreground.PID == pane.PID && registry.AgentInFront(proc, pane.PID, pane.ProcessName) {
						rt, detected := registry.Detect(d.rules, proc.Foreground)
						if detected && rt == agents.Pi && proc.Foreground.CWD == op.CWD {
							return true
						}
					}
				}
			}
		}
		if !time.Now().Before(deadline) {
			return false
		}
		if !sleepCtx(ctx, d.timing.NewAgentPoll) {
			return false
		}
	}
}

func (d *daemon) loadRecreateOperation(threadID int64) (recreateOperation, bool, error) {
	d.recreateMu.Lock()
	defer d.recreateMu.Unlock()
	text, ok, err := d.st.Get(d.ctx, recreateOperationKey(threadID))
	if err != nil || !ok {
		return recreateOperation{}, ok, err
	}
	var op recreateOperation
	if err := json.Unmarshal([]byte(text), &op); err != nil || op.Version != 1 || op.ThreadID != threadID {
		if err == nil {
			err = errors.New("invalid operation record")
		}
		return recreateOperation{}, true, err
	}
	return op, true, nil
}

func (d *daemon) saveRecreateOperation(op recreateOperation) error {
	b, err := json.Marshal(op)
	if err != nil {
		return err
	}
	d.recreateMu.Lock()
	defer d.recreateMu.Unlock()
	return d.st.Set(d.ctx, recreateOperationKey(op.ThreadID), string(b))
}

func (d *daemon) completeRecreateOperation(op recreateOperation) error {
	op.Phase = recreateComplete
	if err := d.saveRecreateOperation(op); err != nil {
		return err
	}
	d.recreateMu.Lock()
	defer d.recreateMu.Unlock()
	return d.st.Delete(d.ctx, recreateOperationKey(op.ThreadID))
}

func (d *daemon) recreateOperationBinding(ctx context.Context, op recreateOperation) (store.Thread, store.Conversation, store.Pane, bool) {
	if op.Version != 1 || op.ThreadID <= 0 || op.ChatID == 0 || op.MessageThreadID <= 0 || op.ConversationID <= 0 ||
		op.PaneID <= 0 || op.Host == "" || op.Session == "" || op.Block == "" || op.PID <= 0 || op.ProcessName == "" ||
		op.Runtime != agents.Pi || op.NativeID == "" || op.Transcript == "" || op.CWD == "" || op.LauncherFingerprint == "" {
		return store.Thread{}, store.Conversation{}, store.Pane{}, false
	}
	th, conv, current, err := d.st.CurrentTopicConversation(ctx, op.ThreadID, op.ConversationID)
	if err != nil || !current || th.Status != store.ThreadLive && th.Status != store.ThreadOffline ||
		th.ChatID != op.ChatID || th.MessageThreadID != op.MessageThreadID || conv.Runtime != op.Runtime ||
		conv.NativeID != op.NativeID || conv.Transcript != op.Transcript || conv.CWD != op.CWD {
		return store.Thread{}, store.Conversation{}, store.Pane{}, false
	}
	pane, err := d.st.Pane(ctx, op.PaneID)
	if err != nil || pane.ID != op.PaneID || pane.Host != op.Host || pane.Session != op.Session || pane.Block != op.Block || !pane.GoneAt.IsZero() {
		return store.Thread{}, store.Conversation{}, store.Pane{}, false
	}
	if pane.ConversationID == op.ConversationID {
		if pane.PID != op.PID || pane.ProcessName != op.ProcessName || pane.Source != store.SourceHook {
			return store.Thread{}, store.Conversation{}, store.Pane{}, false
		}
	} else if pane.ConversationID != 0 || pane.LastConversationID != op.ConversationID {
		return store.Thread{}, store.Conversation{}, store.Pane{}, false
	}
	return th, conv, pane, true
}

func (d *daemon) preserveRestoredOfflineRecreateTopic(th store.Thread) bool {
	op, ok, err := d.loadRecreateOperation(th.ID)
	if err != nil || !ok || op.Phase != recreateExitObserved && op.Phase != recreateLaunchIssued {
		return false
	}
	current, _, pane, valid := d.recreateOperationBinding(d.ctx, op)
	return valid && current.ID == th.ID && current.Status == store.ThreadOffline && pane.ConversationID == 0
}

func (d *daemon) preserveExpectedRecreateExit(c registry.Change) bool {
	if c.Kind != registry.TopicOffline || c.Reason != registry.ReasonAgentExited || c.ThreadID <= 0 || c.ConversationID <= 0 || c.PaneID <= 0 {
		return false
	}
	op, ok, err := d.loadRecreateOperation(c.ThreadID)
	if err != nil || !ok || op.Phase != recreateExitSent && op.Phase != recreateExitObserved && op.Phase != recreateLaunchIssued ||
		op.ThreadID != c.ThreadID || op.ConversationID != c.ConversationID || op.PaneID != c.PaneID ||
		(op.Phase == recreateExitSent && !op.ExpiresAt.IsZero() && d.now().After(op.ExpiresAt)) {
		return false
	}
	th, _, pane, current := d.recreateOperationBinding(d.ctx, op)
	if !current || th.Status != store.ThreadOffline || pane.ConversationID != 0 || pane.LastConversationID != op.ConversationID {
		return false
	}
	changed := false
	if op.Phase == recreateExitSent {
		op.Phase = recreateExitObserved
		changed = true
	}
	if !op.ExpiresAt.IsZero() {
		op.ExpiresAt = time.Time{}
		changed = true
	}
	if changed {
		if err := d.saveRecreateOperation(op); err != nil {
			d.log.Warn("recreate: mark expected exit", "thread", c.ThreadID, "err", err)
			return false
		}
	}
	d.log.Info("preserving topic for its owner-initiated Pi restart", "thread", c.ThreadID)
	return true
}

func (d *daemon) recoverRecreateOperations(ctx context.Context) error {
	keys, err := d.st.KeysWithPrefix(ctx, recreateOperationPrefix)
	if err != nil {
		d.log.Warn("recreate: list operation records", "err", err)
		return nil
	}
	for _, key := range keys {
		text, ok, err := d.st.Get(ctx, key)
		if err != nil || !ok {
			continue
		}
		var op recreateOperation
		if err := json.Unmarshal([]byte(text), &op); err != nil || op.Version != 1 || key != recreateOperationKey(op.ThreadID) {
			if err != nil {
				d.log.Warn("recreate: invalid operation record", "key", key, "err", err)
			}
			_ = d.st.Delete(ctx, key)
			continue
		}
		switch op.Phase {
		case recreateComplete:
			_ = d.st.Delete(ctx, key)
		case recreateExitSent:
			if !op.ExpiresAt.IsZero() && d.now().After(op.ExpiresAt) {
				_ = d.st.Delete(ctx, key)
				continue
			}
			if _, _, _, current := d.recreateOperationBinding(ctx, op); !current {
				_ = d.st.Delete(ctx, key)
				d.reg.SuppressGuessFor(op.ConversationID, false)
				continue
			}
			proc, err := d.rx.Process(ctx, op.Session, op.Block)
			if err == nil && proc.Foreground.PID == op.PID && proc.Foreground.Name == op.ProcessName {
				// The old process is still here: a restart never resumes it automatically.
				_ = d.st.Delete(ctx, key)
				continue
			}
			if err == nil && piExitConfirmed(proc, op.PID) {
				op.Phase, op.ExpiresAt = recreateExitObserved, time.Time{}
				if err := d.saveRecreateOperation(op); err != nil {
					return fmt.Errorf("recreate: persist observed exit for thread %d: %w", op.ThreadID, err)
				}
				d.reg.SuppressGuessFor(op.ConversationID, true)
				continue
			}
			// An unknown or replaced target is not an expected exit.
			_ = d.st.Delete(ctx, key)
		case recreateExitObserved, recreateLaunchIssued:
			// Never exit or launch during recovery. Keep only the exact still-current
			// operation; a later exact hook can reclaim its topic normally.
			if _, _, _, current := d.recreateOperationBinding(ctx, op); !current {
				_ = d.st.Delete(ctx, key)
				d.reg.SuppressGuessFor(op.ConversationID, false)
				continue
			}
			d.reg.SuppressGuessFor(op.ConversationID, true)
		default:
			_ = d.st.Delete(ctx, key)
		}
	}
	return nil
}

func (d *daemon) clearCompletedRecreateOnResume(c registry.Change) {
	if c.Kind != registry.TopicLive {
		return
	}
	d.reg.SuppressGuessFor(c.ConversationID, false)
	if d.recreating[c.ThreadID] {
		return
	}
	op, ok, err := d.loadRecreateOperation(c.ThreadID)
	if err != nil || !ok || op.ConversationID != c.ConversationID ||
		op.Phase != recreateExitObserved && op.Phase != recreateLaunchIssued {
		return
	}
	if err := d.completeRecreateOperation(op); err != nil {
		d.log.Warn("recreate: clear resumed operation", "thread", c.ThreadID, "err", err)
	}
}

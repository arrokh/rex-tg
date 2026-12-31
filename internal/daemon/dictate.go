package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"rex-tg/internal/miniapp"
)

// The Mini App records a note, and the Mac turns it into text with the same
// FFmpeg and Hex as a voice note. The audio is in a private temporary folder
// only while it is processed. Neither it nor its text is ever logged.

const (
	dictateTimeout  = 50 * time.Second // the Mini App's server gives up after a minute
	dictateFresh    = 30 * time.Second // how long a check of Hex counts
	dictateLookWait = 2 * time.Second
)

type dictation struct {
	mu    sync.Mutex
	at    time.Time
	ready bool
	busy  sync.Mutex // one recording at a time
}

// DictationReady tells whether a recording can become text now: it is on in the
// config, FFmpeg is there, and Hex runs with a ready model. Pages ask it while
// they open, so an old answer counts once more, and a new check starts.
func (d *daemon) DictationReady(ctx context.Context) bool {
	if v := d.cfg.Voice; !v.EnableSTT || v.DisableSTT {
		return false
	}
	d.dictation.mu.Lock()
	defer d.dictation.mu.Unlock()
	switch age := d.now().Sub(d.dictation.at); {
	case d.dictation.at.IsZero():
		d.dictation.ready = d.lookForHex(ctx)
		d.dictation.at = d.now()
	case age >= dictateFresh:
		d.dictation.at = d.now()
		d.spawn(func() {
			ready := d.lookForHex(d.ctx)
			d.dictation.mu.Lock()
			d.dictation.ready = ready
			d.dictation.mu.Unlock()
		})
	}
	return d.dictation.ready
}

func (d *daemon) lookForHex(ctx context.Context) bool {
	cli := d.hexCLI()
	if cli == "" || d.ffmpegCLI() == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, dictateLookWait)
	defer cancel()
	out, err := d.runVoiceCommand(ctx, cli, "status", "--json")
	if err != nil {
		return false
	}
	ready, err := hexModelReady(out)
	return err == nil && ready
}

// Dictate returns the text of a recording; ext names its format (".webm").
func (d *daemon) Dictate(ctx context.Context, audio []byte, ext string) (string, error) {
	if !d.dictation.busy.TryLock() {
		return "", miniapp.ErrDictationBusy
	}
	defer d.dictation.busy.Unlock()
	ctx, cancel := context.WithTimeout(ctx, dictateTimeout)
	defer cancel()
	dir, err := os.MkdirTemp("", "rex-tg-dictate-") // only for this user
	if err != nil {
		return "", errors.New("could not make a temporary folder")
	}
	defer os.RemoveAll(dir)
	src := filepath.Join(dir, "note"+ext)
	if err := os.WriteFile(src, audio, 0o600); err != nil {
		return "", errors.New("could not keep the recording")
	}
	started := d.now()
	text, err := d.speechToText(ctx, d.hexCLI(), src)
	if err != nil && strings.Contains(err.Error(), "no speech was heard") {
		text, err = "", nil
	}
	if err != nil {
		if isVoiceSetupError(err) {
			d.dictation.mu.Lock()
			d.dictation.at = time.Time{} // look again before the next page
			d.dictation.mu.Unlock()
		}
		step, _, _ := strings.Cut(err.Error(), ":") // the rest can hold the program's output
		d.log.Warn("dictation", "bytes", len(audio), "failed", step)
		return "", err
	}
	d.log.Info("dictation", "bytes", len(audio), "took", d.now().Sub(started).Round(time.Millisecond))
	return text, nil
}

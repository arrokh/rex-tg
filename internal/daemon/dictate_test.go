package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"rex-tg/internal/miniapp"
)

// The recording is turned into text by FFmpeg and Hex, and nothing of it stays
// on the disk.
func TestDictate(t *testing.T) {
	f := newRenameFixture(t, false, false)
	d := f.d
	d.cfg.Voice.EnableSTT = true
	program := filepath.Join(t.TempDir(), "program")
	if err := os.WriteFile(program, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	d.voiceLookPath = func(string) (string, error) { return program, nil }
	status, said, fail := `{"model":{"installed":true,"preparing":null},"permissions":{"transcription_model":true}}`, "  perbaiki\n ini ", error(nil)
	var files []string
	d.voiceCommand = func(_ context.Context, _ string, args ...string) ([]byte, error) {
		switch args[0] {
		case "status":
			return []byte(status), nil
		case "transcribe":
			files = append(files, args[1])
			return []byte(said), fail
		}
		files = append(files, args[slices.Index(args, "-i")+1])
		return nil, os.WriteFile(args[len(args)-1], []byte("fake wav"), 0o600)
	}
	if !d.DictationReady(t.Context()) {
		t.Fatal("not ready with Hex and FFmpeg")
	}
	text, err := d.Dictate(t.Context(), []byte("fake audio"), ".webm")
	if err != nil || text != "perbaiki ini" {
		t.Fatalf("text %q, %v", text, err)
	}
	said, fail = "hex: no speech was heard in the file; nothing to print", errors.New("exit status 1")
	if text, err := d.Dictate(t.Context(), []byte("fake audio"), ".webm"); text != "" || err != nil {
		t.Errorf("silence: %q, %v", text, err)
	}
	said = "hex: something else"
	if _, err := d.Dictate(t.Context(), []byte("fake audio"), ".webm"); err == nil {
		t.Error("a failure was not reported")
	}
	if len(files) != 6 {
		t.Fatalf("files %q", files)
	}
	for _, name := range files {
		if _, err := os.Stat(filepath.Dir(name)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s stays on the disk", name)
		}
	}
	d.dictation.busy.Lock()
	if _, err := d.Dictate(t.Context(), nil, ".webm"); !errors.Is(err, miniapp.ErrDictationBusy) {
		t.Errorf("a second recording: %v", err)
	}
	d.dictation.busy.Unlock()

	status = `{"model":{"installed":false}}`
	d.dictation.at = d.dictation.at.Add(-dictateFresh)
	d.DictationReady(t.Context()) // starts a new check
	d.wg.Wait()
	if d.DictationReady(t.Context()) {
		t.Error("ready without a model")
	}
	status = `{"model":{"installed":true},"permissions":{"transcription_model":true}}`
	d.dictation.at = d.dictation.at.Add(-dictateFresh)
	d.DictationReady(t.Context())
	d.wg.Wait()
	if !d.DictationReady(t.Context()) {
		t.Error("not ready again")
	}
	d.cfg.Voice.DisableSTT = true
	if d.DictationReady(t.Context()) {
		t.Error("ready although the config turned it off")
	}
}

package registry

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestOpenPeekTranscriptDoesNotBlockOnFIFOReplacement(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.WriteFile(path, []byte("regular transcript"), 0o600); err != nil {
		t.Fatal(err)
	}
	pathInfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() {
		f, _, err := openPeekTranscript(path, pathInfo)
		if f != nil {
			_ = f.Close()
		}
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, errPeekUnavailable) {
			t.Fatalf("FIFO replacement error = %v, want unavailable", err)
		}
	case <-time.After(time.Second):
		t.Fatal("opening a FIFO replacement blocked")
	}
}

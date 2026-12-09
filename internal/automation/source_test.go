package automation

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestFileObservationIsBoundedAndConfinedToHome(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "backup.json")
	if err := os.WriteFile(path, []byte(`{"generation":"backup-7","ready":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := ReadFileObservation(path, home)
	if err != nil || got != (Observation{Generation: "backup-7", Ready: true}) {
		t.Fatalf("observation = %+v, %v", got, err)
	}

	outside := filepath.Join(t.TempDir(), "outside.json")
	if err := os.WriteFile(outside, []byte(`{"generation":"outside","ready":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadFileObservation(outside, home); err == nil {
		t.Fatalf("outside file accepted: %+v", got)
	}
	link := filepath.Join(home, "linked.json")
	if err := os.Symlink(outside, link); err == nil {
		if got, err := ReadFileObservation(link, home); err == nil {
			t.Fatalf("outside symlink accepted: %+v", got)
		}
	}
}

func TestFileObservationRejectsLargeOrNonFileSources(t *testing.T) {
	home := t.TempDir()
	pipe := filepath.Join(home, "ready.pipe")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadFileObservation(pipe, home); err == nil {
		t.Fatal("named pipe accepted as a ready record")
	}

	large := filepath.Join(home, "large.json")
	if err := os.WriteFile(large, make([]byte, 4097), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadFileObservation(large, home); err == nil {
		t.Fatal("oversized source accepted")
	}
	if _, err := ReadFileObservation(home, home); err == nil {
		t.Fatal("directory accepted")
	}
}

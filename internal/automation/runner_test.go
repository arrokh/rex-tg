package automation

import (
	"os"
	"reflect"
	"testing"
)

func TestPiTextPresetHasNoToolsOrAmbientInstructions(t *testing.T) {
	want := []string{
		"--print", "--mode", "text", "--no-tools", "--no-extensions", "--no-mcp",
		"--no-skills", "--no-prompt-templates", "--no-context-files", "--no-approve",
		"--no-session",
	}
	if got := PiTextArgs(); !reflect.DeepEqual(got, want) {
		t.Fatalf("Pi arguments = %q, want %q", got, want)
	}
}

func TestPiWorkingDirectoryIsEmptyAndRemoved(t *testing.T) {
	dir, cleanup, err := newEmptyWorkingDir()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("new Pi working directory contains %d entries", len(entries))
	}
	cleanup()
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("working directory still exists after cleanup: %v", err)
	}
}

func TestBoundedOutputStopsAtLimit(t *testing.T) {
	b := &boundedOutput{limit: 4}
	if n, err := b.Write([]byte("safe")); n != 4 || err != nil {
		t.Fatalf("write = %d, %v", n, err)
	}
	if n, err := b.Write([]byte("!")); n != 0 || err == nil || !b.exceeded || b.String() != "safe" {
		t.Fatalf("overflow write = %d, %v, exceeded=%t text=%q", n, err, b.exceeded, b.String())
	}
}

package automation

import (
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

func TestBoundedOutputStopsAtLimit(t *testing.T) {
	b := &boundedOutput{limit: 4}
	if n, err := b.Write([]byte("safe")); n != 4 || err != nil {
		t.Fatalf("write = %d, %v", n, err)
	}
	if n, err := b.Write([]byte("!")); n != 0 || err == nil || !b.exceeded || b.String() != "safe" {
		t.Fatalf("overflow write = %d, %v, exceeded=%t text=%q", n, err, b.exceeded, b.String())
	}
}

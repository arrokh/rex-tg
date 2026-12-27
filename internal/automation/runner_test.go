package automation

import (
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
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

// TestMain lets this test binary stand in for Codex: a new executable for
// each test is slow on macOS.
func TestMain(m *testing.M) {
	list, ok := os.LookupEnv("FAKE_CODEX_LIST")
	if !ok || len(os.Args) < 2 {
		os.Exit(m.Run())
	}
	switch {
	case os.Args[1] == "exec":
		fmt.Println(strings.Join(os.Args[1:], " "))
	case list == "fail":
		os.Exit(1)
	default:
		fmt.Println(list)
	}
}

// Codex merges overrides with the user's configuration, so each MCP server
// must be turned off by its name.
func TestCodexRunTurnsOffEveryMCPServer(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for list, want := range map[string]string{
		`[]`: `-c mcp_servers={} -`,
		`[{"name":"one","enabled":true},{"name":"odd.name"}]`: `-c mcp_servers={"one"={enabled=false},"odd.name"={enabled=false}} -`,
	} {
		t.Setenv("FAKE_CODEX_LIST", list)
		if got, err := RunCodexText(t.Context(), self, "", "a prompt"); err != nil || !strings.HasSuffix(got, want) {
			t.Errorf("list %s: ran %q, %v, want the end %q", list, got, err, want)
		}
	}
	for _, list := range []string{"fail", "no json", `[{"enabled":true}]`} {
		t.Setenv("FAKE_CODEX_LIST", list)
		if got, err := RunCodexText(t.Context(), self, "", "a prompt"); !errors.Is(err, ErrCodexRunnerUnavailable) || got != "" {
			t.Errorf("list %q: ran %q, %v, want no run", list, got, err)
		}
	}
}

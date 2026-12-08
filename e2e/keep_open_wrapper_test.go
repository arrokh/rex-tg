//go:build e2e

package e2e

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// keepOpenRexWrapper is an opt-in test-only CLI shim. It delegates every call to
// the exact installed Rex binary, adding the flag only to pane-creation calls.
func keepOpenRexWrapper(t *testing.T, rexBin string) string {
	t.Helper()
	bin, err := filepath.Abs(rexBin)
	if err != nil {
		t.Fatalf("resolve installed Rex CLI: %v", err)
	}
	wrapper := filepath.Join(t.TempDir(), "rex-keep-open")
	script := fmt.Sprintf(`#!/usr/bin/env python3
import os
import sys

bin = %q
args = sys.argv[1:]
command = 0
if command < len(args) and args[command] == "--autostart=false":
    command += 1
if command + 1 < len(args) and args[command] == "-S":
    command += 2

is_create = command < len(args) and (
    args[command] == "new"
    or (command + 1 < len(args) and args[command:command + 2] == ["window", "new"])
)
if is_create:
    try:
        separator = args.index("--", command)
    except ValueError:
        pass
    else:
        if "--keep-open" not in args[command:separator]:
            args.insert(separator, "--keep-open")

os.execv(bin, [bin, *args])
`, bin)
	if err := os.WriteFile(wrapper, []byte(strings.TrimSpace(script)+"\n"), 0o700); err != nil {
		t.Fatalf("write isolated keep-open Rex wrapper: %v", err)
	}
	return wrapper
}

func TestKeepOpenRexWrapperArguments(t *testing.T) {
	fakeRex := filepath.Join(t.TempDir(), "rex")
	if err := os.WriteFile(fakeRex, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\"\n"), 0o700); err != nil {
		t.Fatalf("write fake Rex CLI: %v", err)
	}
	wrapper := keepOpenRexWrapper(t, fakeRex)

	tests := []struct {
		name string
		args []string
		want []string
	}{
		{
			name: "new with global socket prefix",
			args: []string{"--autostart=false", "-S", "unix:///tmp/rex.sock", "new", "--cwd=/tmp/project", "--window=pi", "--json", "my app", "--", "pi", "--flag", "arg with spaces"},
			want: []string{"--autostart=false", "-S", "unix:///tmp/rex.sock", "new", "--cwd=/tmp/project", "--window=pi", "--json", "my app", "--keep-open", "--", "pi", "--flag", "arg with spaces"},
		},
		{
			name: "window new with global socket prefix",
			args: []string{"--autostart=false", "-S", "unix:///tmp/rex.sock", "window", "new", "--session=session:1", "--json", "pi", "--", "pi", "--resume"},
			want: []string{"--autostart=false", "-S", "unix:///tmp/rex.sock", "window", "new", "--session=session:1", "--json", "pi", "--keep-open", "--", "pi", "--resume"},
		},
		{
			name: "non-create command",
			args: []string{"--autostart=false", "-S", "unix:///tmp/rex.sock", "sessions", "--json"},
			want: []string{"--autostart=false", "-S", "unix:///tmp/rex.sock", "sessions", "--json"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := exec.Command(wrapper, tt.args...).Output()
			if err != nil {
				t.Fatalf("run wrapper: %v", err)
			}
			got := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("forwarded args = %q, want %q", got, tt.want)
			}
		})
	}
}

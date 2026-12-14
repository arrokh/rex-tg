package install

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func reloadFixture(t *testing.T) (Paths, *fakeRunner) {
	t.Helper()
	home := filepath.Join(t.TempDir(), "space ' $HOME & test")
	p := DefaultPaths(home, "/bin/sh")
	p.Label = "local.rex-tg-test"
	p.UID = "12345"
	fr := &fakeRunner{out: map[string]string{"print": fmt.Sprintf("path = %s\nprogram = %s\npid = 123\n", p.LaunchAgent, p.Binary)}}
	p.Runner = fr.run
	write(t, p.LaunchAgent, string(p.plist()), 0600)
	return p, fr
}

func TestReloadRequiresOwnedJobAndPlist(t *testing.T) {
	for _, tc := range []string{"pid", "path", "program", "missing", "modified", "symlink", "not loaded"} {
		t.Run(tc, func(t *testing.T) {
			p, r := reloadFixture(t)
			switch tc {
			case "pid", "path", "program":
				r.out["print"] = strings.Replace(r.out["print"], tc+" = ", tc+" = other", 1)
			case "modified":
				write(t, p.LaunchAgent, strings.Replace(string(p.plist()), "daemon", "custom", 1), 0600)
			case "missing":
				if err := os.Remove(p.LaunchAgent); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				if err := os.Rename(p.LaunchAgent, p.LaunchAgent+".other"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(p.LaunchAgent+".other", p.LaunchAgent); err != nil {
					t.Fatal(err)
				}
			case "not loaded":
				r.fail = map[string]error{"print": os.ErrNotExist}
			}
			if _, err := p.reloadCommand(123); err == nil {
				t.Fatal("would reload an unmanaged job")
			}
		})
	}
}

// Run the actual handoff with a shell function in place of launchctl.
// No real jobs, files outside t.TempDir or production waits.
func TestReloadLaunchdHandoff(t *testing.T) {
	for _, tc := range []struct {
		mode  string
		calls string
		fail  bool
	}{
		{"clean", "out in", false},
		{"new-pid", "", false},
		{"replaced-path", "", false},
		{"replaced-program", "", false},
		{"print-transient", "out in", false},
		{"state-transient", "out in", false},
		{"print-unavailable", "", true},
		{"state-unavailable", "", true},
		{"unloaded", "", false},
		{"crash", "", false},
		{"modified", "", true},
		{"uninstall", "out", true},
		{"busy", "out in in", false},
		{"refused", "out in", true},
		{"timeout", "out" + strings.Repeat(" in", 10), true},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			p, fr := reloadFixture(t)
			cmd, err := p.reloadCommand(123)
			if err != nil {
				t.Fatal(err)
			}
			if len(fr.calls) != 1 || fr.calls[0].args != "print gui/12345/local.rex-tg-test" || !cmd.SysProcAttr.Setsid {
				t.Fatal("wrong ownership check or not independent of parent group")
			}
			if tc.mode == "modified" {
				write(t, p.LaunchAgent, "custom", 0600)
			}
			cmd.Dir = p.Home
			cmd.Env = append(cmd.Env, "MODE="+tc.mode)
			cmd.Args[2] = `
sleep() { :; }
launchctl() {
 case "$1" in
 print)
  [ "$MODE" != unloaded ] || return 113
  if [ "$MODE" = print-unavailable ]; then return 5; fi
  path=$plist program=$binary
  if [ -e polled ]; then
   case "$MODE" in
    replaced-path) path=elsewhere;;
    replaced-program) program=another;;
    print-transient) if [ ! -e waiting ]; then : > waiting; return 5; fi;;
   esac
  fi
  printf 'path = %s\nprogram = %s\n' "$path" "$program"
  if [ "$MODE" = new-pid ]; then echo "pid = 999"; return; fi
  if [ ! -e polled ]; then : > polled; echo "pid = 123"; return; fi
  if [ "$MODE" = state-unavailable ]; then return 0; fi
  if [ "$MODE" = state-transient ] && [ ! -e waiting ]; then : > waiting; return 0; fi
  if [ "$MODE" = crash ]; then echo "last exit code = 75"; else echo "last exit code = 0"; fi;;
 bootout)
  [ "$2" = gui/12345/local.rex-tg-test ] || return 1
  echo out
  if [ "$MODE" = uninstall ]; then rm "$plist"; fi;;
 bootstrap)
  [ "$2" = gui/12345 ] && [ "$3" = "$plist" ] && [ "$#" = 3 ] || return 1
  echo in
  case "$MODE" in
   busy) if [ ! -e tried ]; then : > tried; return 5; fi;;
   refused) return 1;;
   timeout) return 5;;
  esac;;
 *) return 99;;
 esac
}
` + cmd.Args[2]
			var diagnostic strings.Builder
			cmd.Stderr = &diagnostic
			got, err := cmd.Output()
			if tc.fail && !strings.Contains(diagnostic.String(), "rex-tg: launchd update:") {
				t.Errorf("missing diagnostic on failure: %s", diagnostic.String())
			}
			if (err != nil) != tc.fail || strings.Join(strings.Fields(string(got)), " ") != tc.calls {
				t.Fatalf("sequence %q err=%v", got, err)
			}
		})
	}
}

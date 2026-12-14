package install

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
)

// ReloadLaunchd hands an update to a short-lived child after the daemon has
// released its lock. A KeepAlive restart would reuse the old job's managed
// launch constraint, which may not match the new executable.
func ReloadLaunchd(p Paths) error {
	cmd, err := p.reloadCommand(os.Getpid())
	if err != nil {
		return err
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start launchd reload: %w", err)
	}
	// The child waits for us to exit. Never wait for it here.
	_ = cmd.Process.Release()
	return nil
}

func (p Paths) reloadCommand(pid int) (*exec.Cmd, error) {
	if err := p.validate(); err != nil {
		return nil, err
	}
	want := p.plist()
	fi, err := os.Lstat(p.LaunchAgent)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() != int64(len(want)) {
		return nil, errors.New("expected a managed LaunchAgent file")
	}
	data, err := os.ReadFile(p.LaunchAgent)
	if err != nil || !bytes.Equal(data, want) {
		return nil, errors.New("LaunchAgent differs from the installed template")
	}
	domain := p.domainTarget()
	job := domain + "/" + p.Label
	info, err := p.run("/bin/launchctl", "print", job)
	if err != nil {
		return nil, fmt.Errorf("inspect LaunchAgent: %w", err)
	}
	// XPC_SERVICE_NAME alone is not proof of ownership.
	fields := make(map[string]string)
	for line := range strings.SplitSeq(string(info), "\n") {
		if key, val, ok := strings.Cut(strings.TrimSpace(line), " = "); ok && (key == "path" || key == "pid" || key == "program") {
			fields[key] = val
		}
	}
	if fields["path"] != p.LaunchAgent || fields["program"] != p.Binary || fields["pid"] != strconv.Itoa(pid) {
		return nil, errors.New("LaunchAgent does not belong to this process")
	}
	// Only launchctl starts the replacement. No shell expansion of paths or
	// plist content; no daemon environment, credentials or open store handles.
	cmd := exec.Command("/bin/sh", "-c", reloadScript, "rex-tg-reload", domain, job, p.LaunchAgent, string(want), strconv.Itoa(pid), p.Binary)
	cmd.Env = []string{"PATH=/bin:/usr/bin"}
	// The old job's process group is torn down at exit.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return cmd, nil
}

// Wait for a clean exit, not just an absent PID. Do not unload another
// instance, undo an uninstall, or rewrite the plist. Retry only launchd's
// transient bootstrap EIO, as in Paths.bootstrap.
const reloadScript = `
set -eu
domain=$1 job=$2 plist=$3 expected=$4 parent=$5 binary=$6
fail() { echo "rex-tg: launchd update: $1" >&2; exit 1; }
unchanged() {
    [ -f "$plist" ] && [ ! -L "$plist" ] && [ -x "$binary" ] &&
        printf '%s' "$expected" | cmp -s - "$plist"
}
field() {
    printf '%s\n' "$info" | awk -v key="$1 = " '{
        sub(/^[[:space:]]+/, "")
        if (index($0,key)==1) { print substr($0,length(key)+1); exit }
    }'
}
i=0
while :; do
    if info=$(launchctl print "$job"); then
        path=$(field path)
        program=$(field program)
        pid=$(field pid)
        status=$(field 'last exit code')
        # The same label may now refer to a different job.
        [ -z "$path" ] || [ "$path" = "$plist" ] || exit 0
        [ -z "$program" ] || [ "$program" = "$binary" ] || exit 0
        [ -z "$pid" ] || [ "$pid" = "$parent" ] || exit 0
        if [ -z "$pid" ] && [ -n "$path" ] && [ -n "$program" ]; then
            case "$status" in
                0) break;;
                ''|*[!0-9]*) ;; # launchd has not published the exit yet
                *) exit 0;; # failure: KeepAlive owns recovery
            esac
        fi
    else
        [ "$?" -ne 113 ] || exit 0 # service removed
    fi
    i=$((i+1))
    [ "$i" -le 50 ] || fail "cannot confirm clean exit; check launchctl print $job before restarting"
    sleep 0.1
done
unchanged || fail "installation changed during restart"
launchctl bootout "$job" || fail "bootout failed"
i=0
while :; do
    unchanged || fail "installation changed during reload"
    if launchctl bootstrap "$domain" "$plist"; then exit 0; else rc=$?; fi
    i=$((i+1))
    [ "$rc" -eq 5 ] && [ "$i" -lt 10 ] || fail "bootstrap failed; run rex-tg install"
    sleep 0.5
done
`

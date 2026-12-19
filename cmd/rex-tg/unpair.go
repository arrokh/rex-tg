package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"rex-tg/internal/daemon"
	"rex-tg/internal/install"
	"rex-tg/internal/store"
)

// unpairCmd revokes the paired Telegram owner. It runs only on the Mac, so
// a compromised Telegram account cannot trigger it, and it is the recovery
// path when that account is lost or changed: /pause does not revoke the
// account, and /rekey only rotates the keyboard-button key.
//
// The revocation is stored in the database, but a running daemon keeps the
// old owner in memory until it restarts, so the command restarts the
// launchd job and only claims success once that restart is confirmed. If
// the restart cannot be confirmed it warns on stderr that the revocation
// is not yet in effect and exits non-zero: reporting success there would
// leave the old account in control while the user believes otherwise.
func unpairCmd(ctx context.Context, args []string, env Env) int {
	fs := newFlags("unpair", env)
	cfgPath := fs.String("config", "", "config file")
	yes := fs.Bool("yes", false, "do not ask for confirmation")
	if code, stop := parseFlags(fs, args); stop {
		return code
	}
	cfg, err := env.loadConfig(*cfgPath)
	if err != nil {
		fmt.Fprintf(env.Stderr, "rex-tg: config: %v\n", err)
		return 1
	}
	dbPath := cfg.DBPath()
	_, statErr := os.Stat(dbPath)
	missingDB := os.IsNotExist(statErr)
	if statErr != nil && !missingDB {
		fmt.Fprintf(env.Stderr, "rex-tg: database: %v\n", statErr)
		return 1
	}
	if !*yes {
		fmt.Fprintln(env.Stdout, "This revokes the paired Telegram account: it can no longer send input to your Mac,")
		fmt.Fprintln(env.Stdout, "the learned Mini App logins are forgotten, and the old keyboard buttons stop working.")
		fmt.Fprint(env.Stdout, "Type unpair to continue: ")
		line, _ := bufio.NewReader(env.Stdin).ReadString('\n')
		if strings.TrimSpace(line) != "unpair" {
			fmt.Fprintln(env.Stderr, "rex-tg: not unpaired.")
			return 1
		}
	}
	wasPaired := false
	if !missingDB {
		st, err := store.Open(dbPath)
		if err != nil {
			fmt.Fprintf(env.Stderr, "rex-tg: open database: %v\n", err)
			return 1
		}
		wasPaired, err = daemon.Unpair(ctx, st)
		_ = st.Close()
		if err != nil {
			fmt.Fprintf(env.Stderr, "rex-tg: %v\n", err)
			return 1
		}
	}
	// Even with no database, a daemon may be running against a deleted or
	// moved state directory and hold the old owner in memory, so the
	// restart is attempted on every path.
	label := install.DefaultPaths(env.Home, "").Label
	target := fmt.Sprintf("gui/%s/%s", env.UID, label)
	restarted, why := false, "no launchd job was found"
	// The launchd job runs the default config, so with --config it may be
	// a different daemon than the one using this database. Restarting it
	// would not confirm anything about this revocation, so don't claim it.
	customConfig := *cfgPath != "" && !sameConfigPath(*cfgPath, env.defaultConfigPath())
	if customConfig {
		why = "--config was given and the launchd job runs the default config, so this command cannot restart that config's daemon"
	} else if _, err := env.Runner(ctx, "launchctl", "print", target); err == nil {
		if _, err := env.Runner(ctx, "launchctl", "kickstart", "-k", target); err == nil {
			restarted = true
		} else {
			why = "launchctl kickstart failed"
		}
	}
	switch {
	case wasPaired && restarted:
		fmt.Fprintln(env.Stdout, "Unpaired. Restarted the daemon, so the revocation takes effect now:")
		fmt.Fprintln(env.Stdout, "the old Telegram account can no longer control this Mac.")
	case wasPaired:
		fmt.Fprintln(env.Stdout, "Unpaired in the database.")
	case missingDB && restarted:
		fmt.Fprintln(env.Stdout, "No owner is paired (no database yet). Restarted the daemon,")
		fmt.Fprintln(env.Stdout, "so no running daemon keeps an old owner in memory.")
	case missingDB:
		fmt.Fprintln(env.Stdout, "No database was found, so no owner is paired in it.")
	case restarted:
		fmt.Fprintln(env.Stdout, "No owner was paired; cleared any pairing and Mini App login state.")
		fmt.Fprintln(env.Stdout, "Restarted the daemon, so no running daemon keeps an old owner in memory.")
	default:
		fmt.Fprintln(env.Stdout, "No owner was paired; cleared any pairing and Mini App login state.")
	}
	if !restarted {
		fmt.Fprintf(env.Stderr, "rex-tg: WARNING: the revocation is NOT YET IN EFFECT (%s).\n", why)
		fmt.Fprintln(env.Stderr, "Restart the daemon now if it is running: until it restarts it keeps the old")
		fmt.Fprintln(env.Stderr, "owner in memory, and that account can still control this Mac. A foreground")
		fmt.Fprintln(env.Stderr, "daemon is not restarted by this command; stop and start it yourself.")
		fmt.Fprintln(env.Stderr, "Then run `rex-tg pair` to pair a new account.")
		return 1
	}
	fmt.Fprintln(env.Stdout, "Run `rex-tg pair` to pair a new account.")
	return 0
}

// sameConfigPath reports whether two config paths name the same location,
// comparing cleaned absolute forms so spelling out the default path (with
// redundant elements, or relative to the working directory) is not treated
// as a custom config. Symlinks are not resolved: a symlinked spelling of
// the default still counts as custom and warns, which is the safe direction.
func sameConfigPath(a, b string) bool {
	absA, errA := filepath.Abs(a)
	absB, errB := filepath.Abs(b)
	if errA != nil || errB != nil {
		return filepath.Clean(a) == filepath.Clean(b)
	}
	return absA == absB
}

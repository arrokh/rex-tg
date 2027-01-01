package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"gopkg.in/natefinch/lumberjack.v2"

	"rex-tg/internal/daemon"
	"rex-tg/internal/install"
	"rex-tg/internal/keychain"
	"rex-tg/internal/miniapp"
)

func daemonCmd(ctx context.Context, args []string, env Env) int {
	fs := newFlags("daemon", env)
	cfgPath := fs.String("config", "", "config file")
	logStderr := fs.Bool("log-stderr", false, "also log to stderr")
	if code, stop := parseFlags(fs, args); stop {
		return code
	}
	cfg, err := env.loadConfig(*cfgPath)
	if err != nil {
		fmt.Fprintf(env.Stderr, "rex-tg: config: %v\n", err)
		return 1
	}
	if err := os.MkdirAll(cfg.LogDir(), 0o700); err != nil {
		fmt.Fprintf(env.Stderr, "rex-tg: %v\n", err)
		return 1
	}
	trimLaunchdLogs(cfg.LogDir())
	rotator := &lumberjack.Logger{
		Filename:   filepath.Join(cfg.LogDir(), "rex-tg.log"),
		MaxSize:    10,
		MaxBackups: 3,
	}
	defer rotator.Close()
	var w io.Writer = rotator
	if *logStderr {
		w = io.MultiWriter(rotator, env.Stderr)
	}
	logger := slog.New(slog.NewJSONHandler(w, nil))

	token, err := env.keychain().Get(ctx, tokenService, tokenAccount)
	if errors.Is(err, keychain.ErrNotFound) {
		fmt.Fprintln(env.Stderr, "rex-tg: no bot token in the Keychain. Run `rex-tg login`.")
		logger.Error("no bot token in the Keychain")
		return 1
	}
	if err != nil {
		fmt.Fprintf(env.Stderr, "rex-tg: read the bot token: %v\n", err)
		logger.Error("read the bot token", "err", err)
		return 1
	}

	ctx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	// Restart after an update only under launchd, which starts the daemon
	// again; it names its jobs in XPC_SERVICE_NAME. A daemon started by hand
	// keeps running the old binary.
	var self string
	if env.Getenv("XPC_SERVICE_NAME") == install.DefaultPaths(env.Home, "").Label {
		self, _ = env.Executable() // the stable path that launchd starts
	}
	err = env.RunDaemon(ctx, daemon.Options{
		Version:  version,
		Config:   cfg,
		Token:    token,
		Home:     env.Home,
		Logger:   logger,
		Now:      env.Now,
		SelfPath: self,

		TelegramScript: miniapp.TelegramScriptURL,
	})
	switch {
	case err == nil || errors.Is(err, context.Canceled):
		logger.Info("daemon stopped")
		return 0
	case errors.Is(err, daemon.ErrUpdated):
		if self != "" && env.ReloadLaunchd != nil {
			p := install.DefaultPaths(env.Home, self)
			p.Runner, p.UID = env.Runner, env.UID
			if err := env.ReloadLaunchd(p); err == nil {
				logger.Info("daemon stopped for the update; refreshing the LaunchAgent")
				return 0 // avoid a competing KeepAlive restart
			} else {
				logger.Warn("could not schedule LaunchAgent refresh; using KeepAlive", "err", err)
			}
		}
		logger.Info("daemon stopped for the update; falling back to KeepAlive")
		return exitUpdated
	case errors.Is(err, daemon.ErrAlreadyRunning):
		fmt.Fprintln(env.Stderr, "rex-tg: another daemon is already running")
		logger.Error("daemon not started", "err", err)
		return 3
	default:
		fmt.Fprintf(env.Stderr, "rex-tg: daemon: %v\n", err)
		logger.Error("daemon failed", "err", err)
		return 1
	}
}

// exitUpdated is the fallback after an update (EX_TEMPFAIL). It is not 0,
// so launchd starts the daemon again, now from the new binary.
const exitUpdated = 75

// maxLaunchdLog is the size above which a launchd log is emptied. launchd
// writes the daemon's stdout and stderr there and never rotates them; the
// daemon's own log is rotated by lumberjack.
const maxLaunchdLog = 1 << 20

// trimLaunchdLogs empties a launchd log that grew too big. It runs at every
// start, also one that fails, so a daemon that restarts again and again
// cannot fill the disk.
func trimLaunchdLogs(dir string) {
	for _, name := range []string{"launchd.out.log", "launchd.err.log"} {
		path := filepath.Join(dir, name)
		if fi, err := os.Stat(path); err == nil && fi.Mode().IsRegular() && fi.Size() > maxLaunchdLog {
			_ = os.Truncate(path, 0)
		}
	}
}

// Command rex-tg connects coding agents in Rex panes to Telegram.
package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"rex-tg/internal/agents/claude"
	"rex-tg/internal/agents/codex"
	"rex-tg/internal/install"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	if len(os.Args) > 1 && os.Args[1] == claude.ManagedExec {
		fmt.Fprintln(os.Stderr, claude.ExecManaged(os.Args[2:], os.Getenv))
		os.Exit(1)
	}
	if len(os.Args) > 1 && os.Args[1] == codex.ManagedExec {
		fmt.Fprintln(os.Stderr, codex.ExecManaged(os.Args[2:], os.Getenv))
		os.Exit(1)
	}
	os.Exit(run(context.Background(), os.Args[1:], realEnv()))
}

func realEnv() Env {
	home, _ := os.UserHomeDir()
	return Env{
		Stdin:         os.Stdin,
		Stdout:        os.Stdout,
		Stderr:        os.Stderr,
		Getenv:        os.Getenv,
		Home:          home,
		Security:      "/usr/bin/security",
		ReloadLaunchd: install.ReloadLaunchd,
		Executable: func() (string, error) {
			exe, err := os.Executable()
			if err != nil {
				return "", err
			}
			if r, err := filepath.EvalSymlinks(exe); err == nil {
				exe = r
			}
			exe, err = filepath.Abs(exe)
			if err != nil {
				return "", err
			}
			return install.StablePath(exe, install.FileExists), nil
		},
		StdinIsTerminal: func() bool {
			st, err := os.Stdin.Stat()
			return err != nil || st.Mode()&os.ModeCharDevice != 0
		},
	}
}

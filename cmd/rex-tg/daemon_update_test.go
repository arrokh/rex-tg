package main

import (
	"context"
	"errors"
	"testing"

	"rex-tg/internal/daemon"
	"rex-tg/internal/install"
)

func TestUpdatedDaemonHandsOffOnlyItsLaunchAgent(t *testing.T) {
	for _, tc := range []struct {
		name, service string
		startErr      error
		want, calls   int
	}{
		{"registered", "local.rex-tg", nil, 0, 1},
		{"handoff failed", "local.rex-tg", errors.New("not managed"), 75, 1},
		{"foreground", "", nil, 75, 0},
		{"another job", "example.other", nil, 75, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			te := newTestEnv(t)
			if err := te.Env.keychain().Set(t.Context(), tokenService, tokenAccount, "123:"+"example"); err != nil {
				t.Fatal(err)
			}
			te.Getenv = func(k string) string {
				if k == "XPC_SERVICE_NAME" {
					return tc.service
				}
				return ""
			}
			stopped := false
			te.RunDaemon = func(context.Context, daemon.Options) error { stopped = true; return daemon.ErrUpdated }
			calls := 0
			te.ReloadLaunchd = func(p install.Paths) error {
				calls++
				if !stopped || p.Label != "local.rex-tg" || p.Home != te.home || p.Binary != te.exe {
					t.Fatal("wrong handoff target or daemon not stopped")
				}
				return tc.startErr
			}
			if got := te.run("daemon"); got != tc.want || calls != tc.calls {
				t.Fatalf("exit %d calls %d; want %d/%d", got, calls, tc.want, tc.calls)
			}
		})
	}
}

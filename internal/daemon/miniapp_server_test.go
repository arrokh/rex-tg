package daemon

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"rex-tg/internal/config"
	"rex-tg/internal/miniapp"
	"rex-tg/internal/store"
)

func TestLocalBoardLaunchWorksWithoutTelegramMiniAppURL(t *testing.T) {
	cfg := config.Default(t.TempDir())
	cfg.MiniApp.URL = ""
	cfg.MiniApp.Listen = "127.0.0.1:8770"
	st, err := store.Open(filepath.Join(t.TempDir(), "rex-tg.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	d := &daemon{cfg: cfg, st: st, ctx: ctx, now: time.Now}
	d.miniUp.Store(true)

	if d.miniAppReady() || !d.miniAppServerReady() {
		t.Fatalf("Telegram ready=%v, server ready=%v; want false, true", d.miniAppReady(), d.miniAppServerReady())
	}
	panel := d.Launch(ctx, miniapp.ViewPanel, 0)
	page, ok := loadPage(st, panel.Page)
	if panel.Page == "" || !ok || page.Kind != miniapp.KindControl {
		t.Fatalf("local Board launch = %+v, page=%+v, found=%v", panel, page, ok)
	}
	if _, err := d.LaunchAnnotateExact(ctx, 1, 1); !errors.Is(err, miniapp.ErrStaleAnnotateBinding) {
		t.Fatalf("local Annotate readiness check returned %v; want stale binding after passing readiness", err)
	}
}

func TestMiniAppServerOnWithoutURLRequiresFixedLoopbackPort(t *testing.T) {
	tests := []struct {
		listen string
		want   bool
	}{
		{listen: "127.0.0.1:8770", want: true},
		{listen: "localhost:8770", want: true},
		{listen: "[::1]:8770", want: true},
		{listen: "0.0.0.0:8770", want: false},
		{listen: "127.0.0.1:0", want: false},
		{listen: "localhost:no-port", want: false},
		{listen: "127.0.0.1", want: false},
	}

	for _, test := range tests {
		t.Run(test.listen, func(t *testing.T) {
			cfg := config.Default(t.TempDir())
			cfg.MiniApp.URL = ""
			cfg.MiniApp.Listen = test.listen
			d := &daemon{cfg: cfg}
			if got := d.miniAppServerOn(); got != test.want {
				t.Errorf("miniAppServerOn() = %v, want %v", got, test.want)
			}
		})
	}
}

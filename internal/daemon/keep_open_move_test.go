package daemon

import (
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"rex-tg/internal/registry"
	"rex-tg/internal/rex"
	"rex-tg/internal/rex/rextest"
	"rex-tg/internal/store"
)

// The launch record follows a pane whose tab moved to another Rex session.
func TestKeepOpenProvenanceFollowsMovedPane(t *testing.T) {
	for _, c := range []struct {
		name, blocks string
		moved        bool
	}{
		{"listed there", `{"blocks":[{"block_id":"B1","window_id":"W9","host_id":"physical-host"}]}`, true},
		{"not listed there", `{"blocks":[]}`, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			fake := rextest.New(t)
			fake.On([]string{"whoami"}, `{"instance_id":"I","host_id":"physical-host"}`, 0)
			fake.On([]string{"block", "ls", "-s", "S9"}, c.blocks, 0)
			if err := st.Set(ctx, keepOpenProvenanceKey("physical-host", "S1", "B1"),
				`{"version":2,"instance":"I","host":"physical-host","session":"S1","block":"B1","runtime":"claude","launcher":"x","window":"W1","pid":7}`); err != nil {
				t.Fatal(err)
			}
			d := &daemon{ctx: ctx, st: st, rx: rex.New(fake.Bin()), log: slog.New(slog.DiscardHandler)}
			d.moveKeepOpenProvenance(ctx, registry.Change{Block: "B1", FromSession: "S1", ToSession: "S9"})
			_, old, _ := st.Get(ctx, keepOpenProvenanceKey("physical-host", "S1", "B1"))
			text, now, _ := st.Get(ctx, keepOpenProvenanceKey("physical-host", "S9", "B1"))
			if old == c.moved || now != c.moved {
				t.Fatalf("old record %v, new record %v", old, now)
			}
			if now && !(strings.Contains(text, `"session":"S9"`) && strings.Contains(text, `"window":"W9"`) && strings.Contains(text, `"pid":7`)) {
				t.Errorf("record = %s", text)
			}
		})
	}
}

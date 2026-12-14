package daemon

import (
	"testing"

	"rex-tg/internal/store"
)

// A name sync also runs on startup. It must not send a same-name edit to
// Telegram to find out whether an otherwise idle topic still exists.
func TestSyncNamesSkipsUnchangedTopics(t *testing.T) {
	for _, status := range []string{store.ThreadLive, store.ThreadOffline} {
		t.Run(status, func(t *testing.T) {
			f := newRenameFixture(t, false, false)
			d := f.d
			if err := d.st.SetThreadStatus(d.ctx, f.th.ID, status); err != nil {
				t.Fatal(err)
			}
			f.th.Status = status
			f.th.Name = statusName(f.th, d.desiredName(f.th, f.conv))
			if err := d.st.SetThreadName(d.ctx, f.th.ID, f.th.Name); err != nil {
				t.Fatal(err)
			}
			d.syncNames()
			d.wg.Wait()
			if len(f.edit) != 0 {
				t.Fatalf("unchanged topic: got %d editForumTopic calls, want 0", len(f.edit))
			}
			if got := d.checkTopic(f.th); got != topicCheckPresent || len(f.edit) != 1 {
				t.Fatalf("on-demand check: result %v, edits %d", got, len(f.edit))
			}
		})
	}
}

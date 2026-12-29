package daemon

import (
	"slices"
	"testing"

	"rex-tg/internal/rex"
	"rex-tg/internal/store"
)

func TestBareTab(t *testing.T) {
	for label, want := range map[string]string{
		"app · pi · rex-tg": "app · pi", "Window 97b02559 · rex-tg": "Window 97b02559",
		"rex-tg · claude": "rex-tg · claude", "rex-tg": "rex-tg", " · rex-tg": " · rex-tg", "": "",
	} {
		if got, marked := bareTab(label); got != want || marked != (label != want) {
			t.Errorf("bareTab(%q) = %q, %v; want %q", label, got, marked, want)
		}
	}
}

// Every tab with an attached agent is marked, once, in any session. The mark
// goes when no agent in the tab is attached, and only when rex-tg put it there.
func TestSyncTabMarks(t *testing.T) {
	f := newRenameFixture(t, false, true) // B1 (no topic) and B2 (a topic), in the user's own session
	check := func(what string, want ...string) {
		t.Helper()
		f.rx.tabs = nil
		f.d.syncTabMarks()
		if !slices.Equal(f.rx.tabs, want) {
			t.Errorf("%s: tab renames %q, want %q", what, f.rx.tabs, want)
		}
	}
	tab := func(label string, blocks ...string) {
		f.rx.windows = []rex.Window{
			{ID: "W1", Label: label, Blocks: blocks},
			{ID: "W9", Label: "notes · rex-tg", Blocks: []string{"B9"}}, // typed by the user
		}
	}
	tab("old", "B1", "B2")
	check("an attached agent", "W1=old · rex-tg")
	tab("old · rex-tg", "B1", "B2")
	check("the mark is there")
	tab("mine", "B1", "B2")
	check("the user renamed the tab", "W1=mine · rex-tg")
	tab("mine · rex-tg")
	check("panes unknown")
	tab("mine · rex-tg", "B1")
	check("the attached agent left the tab", "W1=mine")
	tab("mine", "B1", "B2")
	check("it is back", "W1=mine · rex-tg")
	tab("mine · rex-tg", "B1", "B2")
	if err := f.d.st.SetThreadStatus(f.d.ctx, f.th.ID, store.ThreadClosed); err != nil {
		t.Fatal(err)
	}
	check("unlinked", "W1=mine")
	tab("mine", "B1", "B2")
	check("nothing is attached")
	if keys, err := f.d.st.KeysWithPrefix(f.d.ctx, tabMarkPrefix); err != nil || len(keys) != 0 {
		t.Errorf("records left: %q %v", keys, err)
	}
}

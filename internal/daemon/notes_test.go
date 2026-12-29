package daemon

import (
	"reflect"
	"strings"
	"testing"
)

const (
	noteRule = "────────────────────────────────────────"
	noteFoot = "\n" + noteRule + "\n❯ \n" + noteRule + "\n  -- INSERT --\n"
	noteHead = "⏺ Working on it.\n\n✻ Baking… (4s)\n                                      [-]\n\n"
)

func TestParseSideNote(t *testing.T) {
	first := []noteChoice{{"1", "Learn more"}, {"2", "Knew this already"}, {"0", "Dismiss"}}
	for _, tc := range []struct {
		name, screen string
		want         sideNote
		ok           bool
	}{
		{"a note", noteHead + "  Heads up · The cleanup deletes records\n  after 30 days.\n  1: Learn more   2: Knew this already   0: Dismiss\n" + noteFoot,
			sideNote{Head: "Heads up · The cleanup deletes records after 30 days."}, true},
		{"narrow", noteHead + "  Heads up · The cleanup\n  deletes records after 30 days.\n  1: Learn more\n  2: Knew this already   0: Dismiss\n\n                          ◐ medium · /effort" + noteFoot,
			sideNote{Head: "Heads up · The cleanup deletes records after 30 days.", Choices: first}, true},
		{"explained", noteHead + "  You should know · Files are deleted.\n\n  What it means\n  - The first point is\n    long.\n  - The second: 1: one\n\n  1: Understood   2: Chat in main session   0: Dismiss\n" + noteFoot,
			sideNote{Head: "You should know · Files are deleted.", Body: "What it means\n• The first point is long.\n• The second: 1: one",
				Choices: []noteChoice{{"1", "Understood"}, {"2", "Chat in main session"}, {"0", "Dismiss"}}}, true},
		{"cut", noteHead + "  Heads up · Files are deleted.\n\n  What it means\n↓ 14 more\n" + noteFoot,
			sideNote{Head: "Heads up · Files are deleted.", Body: "What it means", Cut: 14}, true},
		{"loading", noteHead + "  Heads up · Files are deleted.\n\n  One moment…\n" + noteFoot,
			sideNote{Head: "Heads up · Files are deleted.", Body: "One moment…", Choices: []noteChoice{}}, true},
		{"no note", noteHead + noteFoot, sideNote{}, false},
		{"in an answer", "⏺ It says:\n\n  Heads up · Files are deleted.\n  1: Learn more   0: Dismiss\n\n✻ Baked for 4s\n" + noteFoot, sideNote{}, false},
		{"no input", noteHead + "  Heads up · Files are deleted.\n  1: Learn more   0: Dismiss\n", sideNote{}, false},
	} {
		if tc.ok && tc.want.Choices == nil && tc.want.Cut == 0 {
			tc.want.Choices = first
		}
		if tc.want.Choices != nil && len(tc.want.Choices) == 0 {
			tc.want.Choices = nil
		}
		if got, ok := parseSideNote(tc.screen); ok != tc.ok || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %+v, %v\nwant %+v", tc.name, got, ok, tc.want)
		}
	}
}

// A note that does not fit has no choices on the screen, so it offers no key.
func TestCutNoteHasNoKeys(t *testing.T) {
	n, _ := parseSideNote(noteHead + "  Heads up · Files are deleted.\n\n  What it means\n↓ 14 more\n" + noteFoot)
	m := n.markup()
	if len(m.InlineKeyboard) != 1 || m.InlineKeyboard[0][0].CallbackData != "yk:c:0" {
		t.Errorf("buttons %+v", m)
	}
	if !strings.Contains(n.html(), "14 more lines") {
		t.Errorf("text %q", n.html())
	}
}

// In a low pane the head is cut too. It is still the same note.
func TestCutHeadIsTheSameNote(t *testing.T) {
	low, _ := parseSideNote(noteHead + "  Heads up · The cleanup deletes records\n↓ 2 more\n" + noteFoot)
	full, _ := parseSideNote(noteHead + "  Heads up · The cleanup deletes records\n  after 30 days.\n  1: Learn more\n" + noteFoot)
	other, _ := parseSideNote(noteHead + "  Heads up · The key is missing.\n  1: Learn more\n" + noteFoot)
	if low.Cut != 2 || !low.isSame(full) || !full.isSame(low) || low.isSame(other) || other.isSame(full) {
		t.Errorf("low %+v, full %+v", low, full)
	}
}

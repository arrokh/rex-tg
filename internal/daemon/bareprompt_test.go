package daemon

import (
	"strings"
	"testing"

	"rex-tg/internal/store"
)

const bareScreen = `  ⎿  $ make tidy

────────────────────────────────────────────────────────────
 Tool use
 Demo Notes — Delete this note Tool: (MCP)
╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌
 id: "note-12"
 title: "Shopping"
╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌
 About the Demo Notes — Delete this note Tool:
 │ Permanently delete a note.

 Do you want to proceed?
 ❯ No
   Yes

 tab to amend · esc to cancel`

func TestBarePromptView(t *testing.T) {
	v := parsePromptView(screenLines(bareScreen), true)
	if !v.ok || v.isQuestion() || v.question != "Do you want to proceed?" || v.title != "Tool use" {
		t.Fatalf("view %+v", v)
	}
	if got := labels(v.alertOptions()); got != "No="+pickPrefix+"No | Yes="+pickPrefix+"Yes | Esc=escape" {
		t.Errorf("buttons %q", got)
	}
	if inferAlertKind(v) != store.AlertPermission {
		t.Error("not a permission")
	}
	html := alertHTML(v, "Claude Code", store.AlertPermission, nil)
	if !strings.Contains(html, "note-12") || strings.Contains(html, "╌") {
		t.Errorf("alert %q", html)
	}
	al := store.Alert{Kind: store.AlertPermission, Options: v.alertOptions()}
	if i, ok := approveAnswer(al); !ok || al.Options[i].Label != "Yes" {
		t.Errorf("/approve picks %d %v", i, ok)
	}
	if i, ok := denyAnswer(al); !ok || al.Options[i].Keys[0] != "escape" {
		t.Errorf("/deny picks %d %v", i, ok)
	}
}

func TestBarePromptRows(t *testing.T) {
	no := " ❯ No\n   Yes"
	for name, tc := range map[string]struct {
		answers, rows string
		cursor        int
	}{
		"no first":      {no, "No Yes", 0},
		"cursor on yes": {"   No\n ❯ Yes", "No Yes", 1},
		"yes first":     {" ❯ Yes\n   No", "Yes No", 0},
	} {
		lines := screenLines(strings.Replace(bareScreen, no, tc.answers, 1))
		rows, cur := promptRows(lines)
		if got := strings.ReplaceAll(strings.Join(rows, " "), pickPrefix, ""); got != tc.rows || cur != tc.cursor {
			t.Errorf("%s: rows %q cursor %d", name, got, cur)
		}
	}
	moved := strings.Replace(bareScreen, no, "   No\n ❯ Yes", 1)
	if alertHash(screenLines(moved)) != alertHash(screenLines(bareScreen)) {
		t.Error("a moved cursor changes the prompt")
	}
	other := strings.Replace(bareScreen, "note-12", "note-13", 1)
	if alertHash(screenLines(other)) == alertHash(screenLines(bareScreen)) {
		t.Error("another prompt looks the same")
	}
}

// Anything that is not clearly this layout gets no buttons.
func TestBarePromptIsStrict(t *testing.T) {
	for name, r := range map[string][2]string{
		"no cursor":       {" ❯ No", "   No"},
		"two cursors":     {"   Yes", " ❯ Yes"},
		"same answer":     {"   Yes", "   No"},
		"one answer":      {"   Yes\n", ""},
		"other column":    {"   Yes", "     Yes"},
		"wrapped answer":  {"   Yes", "   Yes, and use the\n   other folder"},
		"no question":     {"Do you want to proceed?", "Results"},
		"no hints":        {" tab to amend · esc to cancel", ""},
		"text below":      {"esc to cancel", "esc to cancel\n\n More output"},
		"gap in question": {"proceed?\n", "proceed?\n\n"},
	} {
		s := strings.Replace(bareScreen, r[0], r[1], 1)
		if s == bareScreen {
			t.Fatalf("%s: nothing replaced", name)
		}
		if c := parseBareChoices(screenLines(s)); c.ok {
			t.Errorf("%s: read as a prompt: %+v", name, c)
		}
	}
}

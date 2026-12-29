package claude_test

import (
	"reflect"
	"testing"

	"rex-tg/internal/agents"
	"rex-tg/internal/agents/claude"
)

func ctl(t *testing.T) agents.Controller {
	t.Helper()
	c, ok := claude.New().(agents.Controller)
	if !ok {
		t.Fatal("the Claude adapter is not a Controller")
	}
	return c
}

func TestControls(t *testing.T) {
	m, ok := agents.FindControl(ctl(t).Controls(), "model")
	if !ok || m.Free || len(m.Choices) == 0 {
		t.Errorf("model = %+v", m)
	}
	e, ok := agents.FindControl(ctl(t).Controls(), "effort")
	if !ok || e.Free || !reflect.DeepEqual(e.Choices, []string{"low", "medium", "high", "xhigh", "max"}) {
		t.Errorf("effort = %+v", e)
	}
}

func TestCommand(t *testing.T) {
	for _, tc := range []struct{ control, value, want string }{
		{"model", "opus", "/model claude-opus-5-6"},
		{"model", "Sonnet 5.5", "/model claude-sonnet-5-5"},
		{"model", "claude-opus-3", ""},
		{"model", "claude-opus-5-5", "/model claude-opus-5-5"},
		{"effort", "HIGH", "/effort high"},
		{"effort", "ultra", ""},
		{"model", "a b", ""},
		{"fast", "on", ""},
	} {
		got, err := ctl(t).Command(tc.control, tc.value, nil)
		if (err != nil) != (tc.want == "") || got != tc.want {
			t.Errorf("Command(%q, %q) = %q, %v; want %q", tc.control, tc.value, got, err, tc.want)
		}
	}
}

func TestSeen(t *testing.T) {
	for _, tc := range []struct {
		name, line string
		want       map[string]string
	}{
		{"assistant", `{"type":"assistant","effort":"high","message":{"model":"claude-opus-5-5","role":"assistant"}}`,
			map[string]string{"model": "claude-opus-5-5", "effort": "high"}},
		{"model only", `{"type":"assistant","message":{"model":"claude-x"}}`, map[string]string{"model": "claude-x"}},
		{"synthetic", `{"type":"assistant","message":{"model":"<synthetic>"}}`, map[string]string{}},
		{"sidechain", `{"type":"assistant","isSidechain":true,"effort":"low","message":{"model":"m"}}`, nil},
		{"user line", `{"type":"user","message":{"model":"m"}}`, nil},
		{"effort is not text", `{"type":"assistant","effort":3,"message":{"model":"m"}}`, map[string]string{"model": "m"}},
		{"context mark and date", `{"type":"assistant","message":{"model":"claude-opus-4-6-20260101[1m]"}}`, map[string]string{"model": "claude-opus-4-6"}},
		{"model command", `{"type":"user","message":{"role":"user","content":"<local-command-stdout>Set model to ` + "`Haiku 5.5`" + ` for this session only</local-command-stdout>"}}`,
			map[string]string{"model": "claude-haiku-5-5"}},
		{"effort command", `{"type":"system","subtype":"local_command","content":"<local-command-stdout>Set effort level to high (this session only): words</local-command-stdout>"}`,
			map[string]string{"effort": "high"}},
		{"a prompt that quotes it", `{"type":"user","message":{"content":"see <local-command-stdout>Set effort level to high</local-command-stdout>"}}`, nil},
		{"no field", `{"type":"assistant","message":{"role":"assistant"}}`, nil},
		{"bad json", `{"model":`, nil},
	} {
		got := ctl(t).Seen([]byte(tc.line))
		if len(got) == 0 && len(tc.want) == 0 {
			continue
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: Seen = %v, want %v", tc.name, got, tc.want)
		}
	}
}

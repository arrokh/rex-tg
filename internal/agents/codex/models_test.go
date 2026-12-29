package codex_test

import (
	"reflect"
	"strings"
	"testing"

	"rex-tg/internal/agents"
	"rex-tg/internal/agents/codex"
)

func TestSwitchReadsCodexsAnswer(t *testing.T) {
	sw := codex.New().(agents.Switcher)
	for _, tc := range []struct {
		name, control, value, screen string
		want                         map[string]string
		fail                         string
	}{
		{"model", "model", "gpt-6-sol", "• Model changed to gpt-6-sol high standard for this session only\n\n› ",
			map[string]string{"model": "gpt-6-sol", "effort": "high"}, ""},
		{"effort", "effort", "ultra", "• Model changed to gpt-6-sol ultra for this session only", map[string]string{"model": "gpt-6-sol", "effort": "ultra"}, ""},
		{"older change", "model", "gpt-6-luna", "• Model changed to gpt-6-sol high for this session only", nil, ""},
		{"no answer", "model", "gpt-6-sol", "› /model gpt-6-sol", nil, ""},
		{"unavailable", "model", "gpt-6-sol", "■ Model 'gpt-6-sol' is unavailable. Use /model to see available models.", nil, "is unavailable"},
		{"older error", "model", "gpt-6-sol", "■ Model 'gpt-x' is unavailable. Use /model to see available models.", nil, ""},
		{"level", "effort", "ultra", "■ Reasoning level 'ultra' is unavailable for gpt-6-luna.", nil, "Reasoning level"},
	} {
		step := sw.NewSwitch(tc.control, tc.value).Step(tc.screen)
		if step.Done != (tc.want != nil) || !reflect.DeepEqual(step.Values, tc.want) || (step.Fail != "") != (tc.fail != "") || !strings.Contains(step.Fail, tc.fail) {
			t.Errorf("%s: %+v", tc.name, step)
		}
	}
}

// A refusal of an earlier try is not the answer to this one.
func TestSwitchIgnoresOldRefusals(t *testing.T) {
	old := "■ Model 'gpt-6-sol' is unavailable.\n› "
	sw := codex.New().(agents.Switcher).NewSwitch("model", "gpt-6-sol")
	sw.Before(old)
	if step := sw.Step(old); step.Fail != "" {
		t.Errorf("an old refusal: %+v", step)
	}
	if step := sw.Step("■ Model 'gpt-6-sol' is unavailable.\n" + old); step.Fail == "" {
		t.Error("the new refusal is missed")
	}
}

// A model without the current level gets its highest one.
func TestModelChangeKeepsAFittingLevel(t *testing.T) {
	got, err := codex.New().(agents.Controller).Command("model", "gpt-6-luna", map[string]string{"model": "gpt-6-sol", "effort": "ultra"})
	if err != nil || got != "/model gpt-6-luna --reasoning=max" {
		t.Errorf("Command = %q, %v", got, err)
	}
}

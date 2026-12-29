package pi_test

import (
	"testing"

	"rex-tg/internal/agents"
	"rex-tg/internal/agents/pi"
)

func TestSwitchClosesPisModelList(t *testing.T) {
	sw := pi.New().(agents.Switcher).NewSwitch("model", "a/b")
	list := "No matching models\nEnter to select · Ctrl+S to set as default · Escape to cancel\n"
	if step := sw.Step(list); step.Key != "escape" || step.Fail == "" {
		t.Errorf("with the list: %+v", step)
	}
	if step := sw.Step("> \n"); step.Key != "" || step.Done || step.Fail != "" {
		t.Errorf("without the list: %+v", step)
	}
}

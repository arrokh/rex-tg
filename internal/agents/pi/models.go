package pi

import (
	"strings"

	"rex-tg/internal/agents"
)

// Pi's models and thinking levels.
//
// Sources, checked on 2026-12-29 with Pi 1.12.0:
//   - https://pi.dev/docs/latest/models.md (thinking levels, custom models)
//   - https://pi.dev/models (the built-in catalog: hundreds of models)
//
// There is no model list here on purpose. The user's own providers and
// models.json decide what Pi can use, so rex-tg's Pi extension reports the
// models that the running session can take, and Config offers exactly those:
// the list of "pi --list-models", limited by enabledModels in Pi's settings.
// Pi lowers a level that a model does not have, and records the real one.
var thinkingLevels = []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"}

// SwitchText: Pi takes the command as it is, for this session only.
func (adapter) SwitchText(command string) string { return command }

// NewSwitch watches for Pi's model list: Pi opens it when it does not know the
// name, and it would take the user's next message. The change itself shows in
// the transcript.
func (adapter) NewSwitch(control, value string) agents.Switch { return selector{} }

type selector struct{}

func open(screen string) bool {
	return strings.Contains(screen, "Enter to select") && strings.Contains(screen, "Escape to cancel")
}

func (selector) Before(string) {}

func (selector) Cancel(screen string) string {
	if open(screen) {
		return "escape"
	}
	return ""
}

func (selector) Step(screen string) agents.SwitchStep {
	if open(screen) {
		return agents.SwitchStep{Key: "escape", Fail: "Pi does not have this model"}
	}
	return agents.SwitchStep{}
}

package codex

import (
	"regexp"
	"strings"

	"rex-tg/internal/agents"
)

// The models and reasoning levels of Codex.
//
// Sources, checked on 2026-12-31 with Codex 0.180.0:
//   - https://developers.openai.com/codex/models
//   - https://developers.openai.com/codex/cli/slash-commands (/model)
//   - ~/.codex/models_cache.json, the list that Codex gets for the account
//
// Config offers a model only when it is here and in the account's list.
var (
	allEfforts = []string{"low", "medium", "high", "xhigh", "max", "ultra", "persistent"}
	upToUltra  = allEfforts[:6]
	noUltra    = allEfforts[:5]

	models = []agents.Model{
		{ID: "gpt-6.3-astra", Name: "GPT-6.3-Astra", Efforts: allEfforts},
		{ID: "gpt-6.2-astra", Name: "GPT-6.2-Astra", Efforts: upToUltra},
		{ID: "gpt-6.2-sol", Name: "GPT-6.2-Sol", Efforts: upToUltra},
		{ID: "gpt-6.1-terra", Name: "GPT-6.1 Terra", Efforts: upToUltra},
		{ID: "gpt-6.1-sol", Name: "GPT-6.1-Sol", Efforts: upToUltra},
		{ID: "gpt-6-astra", Name: "GPT-6-Astra", Efforts: upToUltra},
		{ID: "gpt-6-sol", Name: "GPT-6-Sol", Efforts: upToUltra},
		{ID: "gpt-6-luna", Name: "GPT-6-Luna", Efforts: noUltra},
		{ID: "gpt-5.6-luna", Name: "GPT-5.6-Luna", Efforts: noUltra},
	}
)

// Models lists the models that rex-tg knows.
func (adapter) Models() []agents.Model { return append([]agents.Model(nil), models...) }

// SwitchText: Codex takes the command as it is, for this session only.
func (adapter) SwitchText(command string) string { return command }

// NewSwitch waits for Codex's own line about the change. The texts are in
// codex-rs/tui/src/app/model_defaults.rs and chatwidget/model_command.rs.
func (adapter) NewSwitch(control, value string) agents.Switch {
	return &changed{control: control, value: value}
}

type changed struct {
	control, value string
	old            map[string]int // refusals that were on the screen before
}

func (c *changed) Before(screen string) {
	c.old = map[string]int{}
	for _, l := range strings.Split(screen, "\n") {
		if l = strings.TrimSpace(l); c.refusal(l) {
			c.old[l]++
		}
	}
}

// refusal tells whether a line is Codex's refusal of this change.
func (c *changed) refusal(l string) bool {
	for _, bad := range []string{"■ Model '" + c.value + "'", "■ Reasoning level '" + c.value + "'", "■ Session is still starting", "■ Model arguments are unavailable"} {
		if strings.HasPrefix(l, bad) {
			return true
		}
	}
	return false
}

var modelChanged = regexp.MustCompile(`^• Model changed to (\S+)(?: (\S+))?`)

func (*changed) Cancel(string) string { return "" }

func (c *changed) Step(screen string) agents.SwitchStep {
	seen := map[string]int{}
	lines := strings.Split(screen, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		l := strings.TrimSpace(lines[i])
		if m := modelChanged.FindStringSubmatch(l); m != nil {
			v := map[string]string{"model": m[1]}
			for _, e := range allEfforts {
				if m[2] == e {
					v["effort"] = e
				}
			}
			if v[c.control] != c.value {
				return agents.SwitchStep{} // an older line, or one that is cut
			}
			return agents.SwitchStep{Done: true, Values: v}
		}
		if c.refusal(l) {
			if seen[l]++; seen[l] > c.old[l] {
				return agents.SwitchStep{Fail: "Codex says: " + strings.TrimPrefix(l, "■ ")}
			}
		}
	}
	return agents.SwitchStep{}
}

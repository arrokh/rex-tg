package claude

import (
	"regexp"
	"strings"

	"rex-tg/internal/agents"
)

// The models and effort levels of Claude Code.
//
// Sources, checked on 2026-12-29 with Claude Code 2.1.358:
//   - https://code.claude.com/docs/en/model-config (aliases, effort levels per model)
//   - the /model and /effort pickers of the program itself (names, order)
//
// Name must be the text of the picker's row: the change is made there. An
// account can lack some of these; the picker then has no such row.
var (
	allEfforts = []string{"low", "medium", "high", "xhigh", "max"}
	// The /effort slider shows xhigh for these too, and says that it is set, but
	// Claude Code then works with high. The slider also shows for Haiku 4.5,
	// which has no effort. (Seen in the header of 2.1.358 on 2026-12-31.)
	noXHigh = []string{"low", "medium", "high", "max"}

	models = []agents.Model{
		{ID: "claude-opus-5-6", Name: "Opus 5.6", Efforts: allEfforts},
		{ID: "claude-fable-5-2", Name: "Fable 5.2", Efforts: allEfforts},
		{ID: "claude-sonnet-5-6", Name: "Sonnet 5.6", Efforts: allEfforts},
		{ID: "claude-haiku-5-5", Name: "Haiku 5.5", Efforts: allEfforts},
		{ID: "claude-opus-5-5", Name: "Opus 5.5", Efforts: allEfforts},
		{ID: "claude-sonnet-5-5", Name: "Sonnet 5.5", Efforts: allEfforts},
		{ID: "claude-fable-5-1", Name: "Fable 5.1", Efforts: allEfforts},
		{ID: "claude-haiku-4-5", Name: "Haiku 4.5"},
		{ID: "claude-sonnet-5", Name: "Sonnet 5", Efforts: allEfforts},
		{ID: "claude-opus-5", Name: "Opus 5", Efforts: allEfforts},
		{ID: "claude-fable-5", Name: "Fable 5", Efforts: allEfforts},
		{ID: "claude-opus-4-8", Name: "Opus 4.8", Efforts: allEfforts},
		{ID: "claude-opus-4-7", Name: "Opus 4.7", Efforts: allEfforts},
		{ID: "claude-opus-4-6", Name: "Opus 4.6", Efforts: noXHigh},
		{ID: "claude-sonnet-4-6", Name: "Sonnet 4.6", Efforts: noXHigh}, // not on Pro, Max, and Ultra
	}

	// aliases are the names that Claude Code takes for a model family.
	aliases = map[string]string{
		"opus": "claude-opus-5-6", "best": "claude-opus-5-6", "opus[1m]": "claude-opus-5-6",
		"sonnet": "claude-sonnet-5-6", "sonnet[1m]": "claude-sonnet-5-6",
		"haiku": "claude-haiku-5-5", "fable": "claude-fable-5-2",
	}
)

// Models lists the models that rex-tg can switch to.
func (adapter) Models() []agents.Model { return append([]agents.Model(nil), models...) }

var modelSuffix = regexp.MustCompile(`(\[1m\]|-20\d{6})+$`)

// PlainModel drops the context mark and the date from a model ID, so it can
// be compared with the file.
func PlainModel(id string) string { return modelSuffix.ReplaceAllString(id, "") }

// modelByName finds the model that Claude Code calls name, such as
// "Opus 4.6 (1M context)".
func modelByName(name string) (agents.Model, bool) {
	for _, m := range models {
		if name == m.Name || strings.HasPrefix(name, m.Name+" ") {
			return m, true
		}
	}
	return agents.Model{}, false
}

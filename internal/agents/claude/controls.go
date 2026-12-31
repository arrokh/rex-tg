package claude

import (
	"bytes"
	"encoding/json"
	"strings"

	"rex-tg/internal/agents"
)

var controls = []agents.Control{
	agents.ModelControl(models, aliases, false),
	{Name: "effort", Title: "Thinking effort", Choices: allEfforts},
}

// Controls lists the settings that /model and /effort change.
func (adapter) Controls() []agents.Control { return append([]agents.Control(nil), controls...) }

// Command names the change. It is not typed like this, because Claude Code
// would also save the value for new sessions: see SwitchText.
func (adapter) Command(control, value string, _ map[string]string) (string, error) {
	v, err := agents.CheckControl(controls, control, value)
	if err != nil {
		return "", err
	}
	return "/" + control + " " + v, nil
}

// Seen reads the model and the effort from an assistant line: the model is
// message.model and the effort is the top-level "effort" string. Both field
// names come from the transcript survey in docs/agent-transcripts.md; a
// non-string effort is ignored. Lines of nested agents and the synthetic
// model that Claude Code writes for errors are skipped. A change also writes a
// line with the output of /model or /effort, before the next answer.
func (adapter) Seen(line []byte) map[string]string {
	// Cheap checks first: this runs for every line of the transcript.
	if bytes.Contains(line, []byte(`<local-command-stdout>Set `)) {
		return seenCommand(line)
	}
	if !bytes.Contains(line, []byte(`"type":"assistant"`)) || (!bytes.Contains(line, []byte(`"model"`)) && !bytes.Contains(line, []byte(`"effort"`))) {
		return nil
	}
	var l struct {
		Type        string `json:"type"`
		IsSidechain bool   `json:"isSidechain"`
		Effort      any    `json:"effort"`
		Message     *struct {
			Model string `json:"model"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &l) != nil || l.Type != "assistant" || l.IsSidechain {
		return nil
	}
	out := map[string]string{}
	if l.Message != nil && l.Message.Model != "" && l.Message.Model[0] != '<' {
		out["model"] = PlainModel(l.Message.Model)
	}
	if e, ok := l.Effort.(string); ok && e != "" {
		out["effort"] = e
	}
	return out
}

// SeenChange: a change writes a line with the output of its command.
func (adapter) SeenChange(line []byte) bool {
	return bytes.Contains(line, []byte(`<local-command-stdout>Set `)) && len(seenCommand(line)) > 0
}

// seenCommand reads a change from the output of /model or /effort.
func seenCommand(line []byte) map[string]string {
	var l struct {
		Type        string `json:"type"`
		IsSidechain bool   `json:"isSidechain"`
		Content     any    `json:"content"`
		Message     *struct {
			Content any `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &l) != nil || l.IsSidechain {
		return nil
	}
	content := l.Content
	if l.Type == "user" && l.Message != nil {
		content = l.Message.Content
	} else if l.Type != "system" {
		return nil
	}
	text, _ := content.(string)
	text, ok := strings.CutPrefix(text, "<local-command-stdout>")
	if !ok {
		return nil // such as a prompt that quotes one
	}
	return settingSet(strings.TrimSuffix(text, "</local-command-stdout>"))
}

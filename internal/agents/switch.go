package agents

// Model is one entry of an agent's model file (models.go in each adapter).
type Model struct {
	ID      string   // the name in the agent's transcript, and the value of the model control
	Name    string   // how the agent shows it
	Efforts []string // the effort levels that it takes; nil when it has none
}

// ModelLister is implemented by adapters that have a model file.
type ModelLister interface {
	Models() []Model
}

// FindModel returns the model with the given ID.
func FindModel(ms []Model, id string) (Model, bool) {
	for _, m := range ms {
		if m.ID == id {
			return m, true
		}
	}
	return Model{}, false
}

// Switcher is implemented by adapters that can follow a setting change on the
// screen, so that a value counts as active only when the agent says so.
type Switcher interface {
	// SwitchText is what to type for a command that Command returned.
	SwitchText(command string) string
	// NewSwitch follows one change after that text was typed.
	NewSwitch(control, value string) Switch
}

// Switch follows one change. It never sees more than the screen, so its steps
// are plain functions of it. The caller checks before every key that the agent
// is still in front.
type Switch interface {
	// Before gets the screen from before the text was typed, so that an answer
	// to an earlier change is not taken for the answer to this one.
	Before(screen string)
	Step(screen string) SwitchStep
	// Cancel is the key that closes what the change left open, or "".
	Cancel(screen string) string
}

// SwitchStep says what to do next. The zero value means: look again.
type SwitchStep struct {
	Key     string            // press this key, then look again
	Done    bool              // the agent confirmed the change
	Values  map[string]string // with Done: the values that are active now
	Fail    string            // the change did not happen, and why
	Missing bool              // with Fail: the agent does not offer this model
}

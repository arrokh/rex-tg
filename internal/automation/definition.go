package automation

import (
	"errors"
	"strings"
	"time"
)

// Definition is an owner-reviewed intent. Origin identifies a conversation,
// not the current occupant of a pane or a topic.
type Definition struct {
	ID       string    `json:"id"`
	Revision int64     `json:"revision"`
	Owner    int64     `json:"-"`
	Thread   int64     `json:"thread"`
	Origin   int64     `json:"origin"`
	Runtime  string    `json:"runtime"`
	Name     string    `json:"name"`
	Action   string    `json:"action"`
	Text     string    `json:"text"`
	Trigger  Trigger   `json:"trigger"`
	Expires  time.Time `json:"expires,omitzero"`
	// Preset is an opaque versioned identity, not a shell command.
	Preset string    `json:"preset,omitempty"`
	State  string    `json:"state"`
	Next   time.Time `json:"next,omitzero"`
}

// Validate checks the shape of a draft. The owner binding, source enrollment
// and runner preset are validated by the caller at approval and execution.
func (d Definition) Validate() error {
	if !generationID.MatchString(d.ID) || d.Revision < 0 {
		return errors.New("invalid automation identity")
	}
	if d.Owner == 0 || d.Thread <= 0 || d.Origin <= 0 || d.Runtime == "" {
		return errors.New("choose an exact linked origin conversation")
	}
	if strings.TrimSpace(d.Name) == "" || len(d.Name) > 120 || strings.TrimSpace(d.Text) == "" || len(d.Text) > 4000 {
		return errors.New("provide a name and bounded reminder text or prompt")
	}
	switch d.Action {
	case Reminder:
		if d.Preset != "" {
			return errors.New("reminders do not use an agent preset")
		}
	case Pi:
		if d.Runtime != Pi || d.Preset == "" {
			return errors.New("agent runs require a Pi origin and an approved runner preset")
		}
	default:
		return errors.New("choose a supported action")
	}
	if d.Trigger.Kind != Once && d.Expires.IsZero() {
		return errors.New("recurring and event automations need an expiry")
	}
	return d.Trigger.Validate()
}

// Run is the durable occurrence record. An unknown run must not be restarted.
type Run struct {
	ID         string    `json:"id"`
	Automation string    `json:"automation"`
	Revision   int64     `json:"revision"`
	Occurrence string    `json:"occurrence"`
	Origin     int64     `json:"origin"`
	State      string    `json:"state"`
	Started    time.Time `json:"started"`
	Result     string    `json:"result,omitempty"`
}

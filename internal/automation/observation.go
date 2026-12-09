package automation

import (
	"encoding/json"
	"errors"
	"io"
	"regexp"
)

// Observation is the complete data a ready-record watcher can return. It
// contains no command, prompt, output destination, path, or credentials.
type Observation struct {
	Generation string `json:"generation"`
	Ready      bool   `json:"ready"`
}

var generationID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,79}$`)

func (o Observation) Valid() bool { return generationID.MatchString(o.Generation) }

// ReadObservation accepts a small completion record from an approved
// source. Malformed data and unavailable sources are not state transitions.
func ReadObservation(r io.Reader) (Observation, error) {
	const maxSize = 4096
	raw, err := io.ReadAll(io.LimitReader(r, maxSize+1))
	if err != nil {
		return Observation{}, err
	}
	var v struct {
		Generation string `json:"generation"`
		Ready      *bool  `json:"ready"`
	}
	if len(raw) > maxSize || json.Unmarshal(raw, &v) != nil || v.Ready == nil {
		return Observation{}, errors.New("invalid ready record")
	}
	o := Observation{Generation: v.Generation, Ready: *v.Ready}
	if !o.Valid() {
		return Observation{}, errors.New("invalid ready record generation")
	}
	return o, nil
}

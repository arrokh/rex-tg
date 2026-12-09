package automation

import (
	"strings"
	"testing"
)

func TestReadyRecordAcceptsOnlyBoundedObservation(t *testing.T) {
	o, err := ReadObservation(strings.NewReader(`{"generation":"backup-42","ready":false,"ignored":"not a runner instruction"}`))
	if err != nil || o != (Observation{Generation: "backup-42", Ready: false}) {
		t.Fatalf("observation = %+v %v", o, err)
	}
	for _, input := range []string{
		`{"generation":"backup-42"}`,
		`{"generation":"../../unexpected","ready":true}`,
		`{"generation":"backup-42","ready":true}` + strings.Repeat(" ", 4096),
	} {
		if _, err := ReadObservation(strings.NewReader(input)); err == nil {
			t.Fatalf("unexpectedly accepted invalid input with length %d", len(input))
		}
	}
}

package daemon

import (
	"slices"
	"testing"
)

func TestMediaWorkIsBoundedAndKeepsItsOrder(t *testing.T) {
	var w mediaWork
	var done []int
	var runs []func()
	for i := range maxMediaWorkers + maxMediaWaiting {
		run, ok := w.add(func() { done = append(done, i) })
		if !ok || (run != nil) != (i < maxMediaWorkers) {
			t.Fatalf("job %d: taken %v, starts a worker %v", i, ok, run != nil)
		}
		if run != nil {
			runs = append(runs, run)
		}
	}
	if _, ok := w.add(func() {}); ok {
		t.Fatal("excess media work was accepted")
	}
	runs[0]() // one worker does its own job and all that wait
	want := []int{0}
	for i := range maxMediaWaiting {
		want = append(want, maxMediaWorkers+i)
	}
	if !slices.Equal(done, want) {
		t.Fatalf("done %v, want %v", done, want)
	}
	for _, run := range runs[1:] {
		run()
	}
	if w.running != 0 || len(done) != maxMediaWorkers+maxMediaWaiting {
		t.Fatalf("%d workers are left, %d jobs done", w.running, len(done))
	}
}

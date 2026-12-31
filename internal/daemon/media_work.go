package daemon

import "sync"

const (
	maxMediaWorkers = 4  // downloads and local Hex transcriptions share this budget
	maxMediaWaiting = 20 // work that waits for a worker
)

// mediaWork runs downloads and transcriptions, a few at a time. More work waits
// in a short line, without a goroutine: an album of ten photos is normal.
// What waits is lost when the daemon stops, but its marker is in the store, so
// recoverMediaWork finds it at the next start.
type mediaWork struct {
	mu      sync.Mutex
	running int
	waiting []func()
}

// add takes a job, and reports false when the line is full. run is not nil when
// a worker must start for it: the caller runs it in a goroutine.
func (w *mediaWork) add(job func()) (run func(), ok bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.running < maxMediaWorkers {
		w.running++
		return func() { w.work(job) }, true
	}
	if len(w.waiting) >= maxMediaWaiting {
		return nil, false
	}
	w.waiting = append(w.waiting, job)
	return nil, true
}

// work runs a job, and then the jobs that wait, oldest first.
func (w *mediaWork) work(job func()) {
	for job != nil {
		job()
		job = w.next()
	}
}

func (w *mediaWork) next() func() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.waiting) == 0 {
		w.running--
		return nil
	}
	job := w.waiting[0]
	w.waiting[0] = nil
	w.waiting = w.waiting[1:]
	return job
}

// startMedia runs job in a media worker, now or when one is free. It reports
// false when too much work waits already.
func (d *daemon) startMedia(kind string, thread int64, job func()) bool {
	run, ok := d.mediaWork.add(func() {
		if d.ctx.Err() == nil { // the daemon stops: the marker stays for the next start
			job()
		}
	})
	switch {
	case !ok:
		d.log.Warn("media work refused: too much of it waits", "kind", kind, "thread", thread)
	case run == nil:
		d.log.Info("media work waits for a worker", "kind", kind, "thread", thread)
	default:
		d.spawn(run)
	}
	return ok
}

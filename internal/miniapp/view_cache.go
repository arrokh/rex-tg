package miniapp

import (
	"os"
	"sync"
	"syscall"
	"time"
)

// The view cache keeps the finished views of the text files shown last:
// redacted and rendered. It never holds text that was not redacted, and it
// decides nothing about access: browse checks the folder, the names, git's
// ignore rules, and links before every read, cached or not.
const (
	viewCacheFiles = 32
	viewCacheBytes = 16 << 20 // of rendered text, over all views
	viewCacheOne   = 4 << 20  // a larger view is not kept
	// A file changed this short a time ago is not cached: two writes can
	// leave the same times.
	viewCacheSettle = 2 * time.Second
)

// viewKey is what a text file's view depends on: the file (device and
// inode), its content (size and times), and the two paths: the real one and
// the one asked for, which names the view and decides how it is rendered.
// The redaction and the rendering are the same for every read of one cache:
// a cache belongs to one Server.
type viewKey struct {
	real, rel    string
	dev, ino     uint64
	size         int64
	mtime, ctime int64 // unix nanoseconds
}

func newViewKey(real, rel string, fi os.FileInfo) (viewKey, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return viewKey{}, false
	}
	return viewKey{
		real: real, rel: rel, dev: uint64(st.Dev), ino: uint64(st.Ino),
		size: fi.Size(), mtime: fi.ModTime().UnixNano(), ctime: changeTime(st),
	}, true
}

type cachedView struct {
	key  viewKey
	view View
}

// viewCache is safe for concurrent use. The zero value is ready, and a nil
// cache keeps nothing.
type viewCache struct {
	mu    sync.Mutex
	views []cachedView // the one used last is at the end
	bytes int
	now   func() time.Time // nil: time.Now
}

func viewBytes(v View) int { return len(v.HTML) + len(v.externalHTML) + len(v.Note) }

func (c *viewCache) get(k viewKey) (View, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, e := range c.views {
		if e.key == k {
			c.views = append(append(c.views[:i], c.views[i+1:]...), e)
			return e.view, true
		}
	}
	return View{}, false
}

// put keeps v, the view of the file with key k, when the file has been at
// rest and the view is not too large.
func (c *viewCache) put(k viewKey, v View) {
	now := time.Now
	if c.now != nil {
		now = c.now
	}
	t := now()
	if t.Sub(time.Unix(0, k.mtime)) < viewCacheSettle || t.Sub(time.Unix(0, k.ctime)) < viewCacheSettle || viewBytes(v) > viewCacheOne {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	// An older view of the same path is of no more use.
	kept := c.views[:0]
	for _, e := range c.views {
		if e.key.real == k.real && e.key.rel == k.rel {
			c.bytes -= viewBytes(e.view)
			continue
		}
		kept = append(kept, e)
	}
	clear(c.views[len(kept):])
	c.views = append(kept, cachedView{k, v})
	c.bytes += viewBytes(v)
	for len(c.views) > viewCacheFiles || c.bytes > viewCacheBytes {
		c.bytes -= viewBytes(c.views[0].view)
		c.views[0] = cachedView{}
		c.views = c.views[1:]
	}
}

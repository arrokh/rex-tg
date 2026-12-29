package miniapp

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"rex-tg/internal/format"
)

// settledCache takes every file as long at rest.
func settledCache() *viewCache {
	return &viewCache{now: func() time.Time { return time.Now().Add(time.Hour) }}
}

func countingRedact(n *atomic.Int32) func(string) string {
	return func(s string) string {
		n.Add(1)
		return strings.ReplaceAll(s, "SECRET", "[redacted]")
	}
}

func TestViewCacheShowsWhatIsThereNow(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(root, "a.md")
	var redactions atomic.Int32
	redact, cache, ctx := countingRedact(&redactions), settledCache(), context.Background()
	view := func(rel string) View {
		t.Helper()
		got, err := browse(ctx, root, rel, redact, "", cache)
		if err != nil {
			t.Fatal(err)
		}
		plain, err := Browse(ctx, root, rel, func(s string) string { return strings.ReplaceAll(s, "SECRET", "[redacted]") })
		if err != nil || !reflect.DeepEqual(got, plain) {
			t.Fatalf("cached %+v, plain %+v %v", got, plain, err)
		}
		if strings.Contains(got.HTML, "SECRET") {
			t.Fatal("unredacted text")
		}
		return got
	}
	write(t, p, "# one SECRET\n")
	view("a.md")
	view("a.md")
	if n := redactions.Load(); n != 1 {
		t.Fatalf("%d redactions for two views", n)
	}
	changed := func(what string) {
		t.Helper()
		before := redactions.Load()
		view("a.md")
		if redactions.Load() != before+1 {
			t.Errorf("%s: the old view was shown", what)
		}
	}
	write(t, p, "# one SECRET\nmore\n")
	changed("appended")
	write(t, p, "# on")
	changed("truncated")
	write(t, p, "# no")
	changed("the same size")
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	write(t, p+".new", "# ni")
	if err := os.Chtimes(p+".new", fi.ModTime(), fi.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(p+".new", p); err != nil {
		t.Fatal(err)
	}
	changed("a new inode")

	// The same file by another name renders as that name says.
	if err := os.Symlink("a.md", filepath.Join(root, "b.txt")); err != nil {
		t.Fatal(err)
	}
	if v := view("b.txt"); v.Path != "b.txt" || !strings.Contains(v.HTML, `<pre class="code">`) {
		t.Errorf("b.txt: %+v", v)
	}
}

// The access checks run before the cache: a file that is now hidden is not
// shown from it.
func TestViewCacheKeepsTheAccessChecks(t *testing.T) {
	root := changesRepo(t)
	cache, ctx := settledCache(), context.Background()
	write(t, filepath.Join(root, "note.txt"), "hello\n")
	if _, err := browse(ctx, root, "note.txt", format.Redact, "", cache); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(root, ".gitignore"), "note.txt\n")
	if _, err := browse(ctx, root, "note.txt", format.Redact, "", cache); err != ErrNoFile {
		t.Fatalf("an ignored file: %v", err)
	}
}

func TestViewCacheLeavesAFreshFile(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "a.txt"), "a\n")
	var redactions atomic.Int32
	cache := &viewCache{}
	for range 2 {
		if _, err := browse(context.Background(), root, "a.txt", countingRedact(&redactions), "", cache); err != nil {
			t.Fatal(err)
		}
	}
	if redactions.Load() != 2 || len(cache.views) != 0 {
		t.Fatalf("a file written just now was cached: %d redactions", redactions.Load())
	}
}

func TestViewCacheIsBounded(t *testing.T) {
	c := settledCache()
	for i := range viewCacheFiles + 5 {
		c.put(viewKey{rel: fmt.Sprint(i)}, View{HTML: "x"})
	}
	if len(c.views) != viewCacheFiles || c.bytes != viewCacheFiles {
		t.Fatalf("%d views, %d bytes", len(c.views), c.bytes)
	}
	c.put(viewKey{rel: "huge"}, View{HTML: strings.Repeat("x", viewCacheOne+1)})
	if _, ok := c.get(viewKey{rel: "huge"}); ok {
		t.Fatal("a view over the bound of one was kept")
	}
	big := strings.Repeat("x", viewCacheOne)
	for i := range 6 {
		c.put(viewKey{rel: fmt.Sprint("big", i)}, View{HTML: big})
	}
	if c.bytes > viewCacheBytes || len(c.views) != viewCacheBytes/viewCacheOne {
		t.Fatalf("%d views, %d bytes", len(c.views), c.bytes)
	}
}

func TestViewCacheWithConcurrentReads(t *testing.T) {
	root := t.TempDir()
	for i := range 4 {
		write(t, filepath.Join(root, fmt.Sprint(i, ".md")), fmt.Sprint("# file ", i, "\n"))
	}
	cache := settledCache()
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for i := range 40 {
				v, err := browse(context.Background(), root, fmt.Sprint(i%4, ".md"), format.Redact, "", cache)
				if err != nil || !strings.Contains(v.HTML, fmt.Sprint("file ", i%4)) {
					t.Errorf("%d: %+v %v", i%4, v, err)
					return
				}
			}
		})
	}
	wg.Wait()
}

// A 512 KB Markdown file.
func BenchmarkFileView(b *testing.B) {
	root := b.TempDir()
	var t strings.Builder
	for i := 0; t.Len() < maxTextBytes-200; i++ {
		fmt.Fprintf(&t, "## Part %d\n\nSome **bold** text with a [link](https://example.com) and `code`.\n\n- one\n- two\n\n", i)
	}
	if err := os.WriteFile(filepath.Join(root, "big.md"), []byte(t.String()), 0o600); err != nil {
		b.Fatal(err)
	}
	for name, cache := range map[string]*viewCache{"cold": nil, "warm": settledCache()} {
		b.Run(name, func(b *testing.B) {
			for b.Loop() {
				if _, err := browse(context.Background(), root, "big.md", format.Redact, "", cache); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

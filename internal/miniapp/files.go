package miniapp

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"html"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"
)

// The file browser shows the files of one folder, the agent's, read-only.
// It never leaves that folder: a path is cleaned, and a link that leads out
// of it is refused. It hides what is likely secret or noise: .git, files
// that git ignores (such as .env and node_modules), names of keys and
// credentials, and, outside a git repository, every name that starts with a
// dot. An exact regular file explicitly offered by an answer may still be
// previewed when git ignores it; the exception never lists its folder.

// Limits of the file browser.
const (
	maxEntries          = 2000      // entries of one folder
	maxDirectoryEntries = 4096      // raw names retained from one folder listing
	maxTextBytes        = 512 << 10 // of a text file; a longer one shows its start
	maxImageBytes       = 4 << 20   // of an image shown as a picture
)

// Entry is a file or folder in a listing.
type Entry struct {
	Name string `json:"name"`
	Dir  bool   `json:"dir"`
	Size int64  `json:"size"`
}

// View is a folder's listing or a file's content.
type View struct {
	Path    string  `json:"path"` // relative to the root, with "/"; "" is the root
	Dir     bool    `json:"dir"`
	Entries []Entry `json:"entries,omitempty"`
	HTML    string  `json:"html,omitempty"` // a file's content, rendered and escaped
	Note    string  `json:"note,omitempty"` // such as "Binary file, 2.1 MB."
	// Lines tells that the shown lines have the numbers of the file's own lines,
	// so a note can name them. Redaction can join lines; then it is false.
	Lines bool `json:"lines,omitempty"`
	// Full is the whole path of a file. The Project page can have another folder
	// than the page that shows the file, so a link to it needs this path.
	Full         string `json:"full,omitempty"`
	externalHTML string // redacted HTML source, only for the owner-authenticated external preview
}

// ErrNoFile is a path that is not there, hidden, or outside the root.
var ErrNoFile = errors.New("miniapp: no such file")

// secretNames are names that are never shown, as path.Match patterns.
var secretNames = []string{
	".git", ".env", ".env.*", "*.pem", "*.key", "*.p12", "*.pfx", "*.keystore",
	"id_rsa*", "id_dsa*", "id_ecdsa*", "id_ed25519*", "credentials.json", ".netrc",
}

// secretName tells whether a name is never shown. An example or sample
// file (".env.example") is shown: it holds no secrets. Case does not count:
// macOS finds ".env" by ".ENV" too.
func secretName(name string) bool {
	name = strings.ToLower(name)
	if strings.HasSuffix(name, ".example") || strings.HasSuffix(name, ".sample") {
		return false
	}
	for _, p := range secretNames {
		if ok, _ := path.Match(p, name); ok {
			return true
		}
	}
	return false
}

// hiddenName tells whether a name is not shown: a secret's name, or,
// outside a git repository, a name that starts with a dot.
func hiddenName(name string, repo bool) bool {
	return secretName(name) || (!repo && strings.HasPrefix(name, "."))
}

// hiddenPath tells whether any part of a slash path is hidden.
func hiddenPath(rel string, repo bool) bool {
	if rel == "" {
		return false
	}
	for _, part := range strings.Split(rel, "/") {
		if hiddenName(part, repo) {
			return true
		}
	}
	return false
}

// relSlash is p relative to base, with "/"; "" is base itself.
func relSlash(base, p string) string {
	r, err := filepath.Rel(base, p)
	if err != nil || r == "." {
		return ""
	}
	return filepath.ToSlash(r)
}

// Browse shows rel inside root: a folder's entries or a file's content.
// redact cleans a text file's content before it is shown (nil: as it is).
func Browse(ctx context.Context, root, rel string, redact func(string) string) (View, error) {
	return browse(ctx, root, rel, redact, "", nil)
}

// browse may include one explicitly offered ignored file. The caller binds
// this exception to the exact regular file saved on the page.
// cache keeps the views of text files between calls (nil: none); all of its
// calls must have the same redact.
func browse(ctx context.Context, root, rel string, redact func(string) string, offeredFile string, cache *viewCache) (View, error) {
	rel = cleanFilePath(rel)
	offeredFile = cleanFilePath(offeredFile)
	base, err := filepath.EvalSymlinks(root)
	if err != nil {
		return View{}, ErrNoFile
	}
	repo := inRepo(ctx, base)
	if hiddenPath(rel, repo) {
		return View{}, ErrNoFile
	}
	abs := filepath.Join(base, filepath.FromSlash(rel))
	real, err := filepath.EvalSymlinks(abs)
	if err != nil || !within(base, real) {
		return View{}, ErrNoFile
	}
	// Where a link leads is checked like the path asked for: a link must not
	// open a hidden file.
	realRel := relSlash(base, real)
	if hiddenPath(realRel, repo) {
		return View{}, ErrNoFile
	}
	if repo && rel != "" {
		// git does not look past a link in a path, so it is asked about the
		// target, and about the link itself in its real folder.
		check := []string{realRel}
		if parent, err := filepath.EvalSymlinks(filepath.Dir(abs)); err == nil && within(base, parent) {
			check = append(check, path.Join(relSlash(base, parent), path.Base(rel)))
		}
		ign := ignored(ctx, base, check)
		allowIgnored := offeredFile != "" && rel == offeredFile && strings.EqualFold(realRel, rel) && regularNoSymlinkFile(base, rel)
		for _, c := range check {
			if c != "" && ign[c] && !allowIgnored {
				return View{}, ErrNoFile
			}
		}
	}
	fi, err := os.Stat(real)
	if err != nil {
		return View{}, ErrNoFile
	}
	if fi.IsDir() {
		return listDir(ctx, base, rel, realRel, real, repo)
	}
	return showFile(real, rel, redact, cache)
}

// cleanFilePath keeps a browser path relative to its page root.
func cleanFilePath(rel string) string {
	return strings.Trim(path.Clean("/"+filepath.ToSlash(rel)), "/")
}

// namingAnswer returns an Annotate page as the page of the answer that names the
// file rel, so that the file opens as it does from a whole answer. It reads the
// answers only for a file that needs a name: one that Git ignores, or one
// outside the page's folder.
func (s *Server) namingAnswer(ctx context.Context, p Page, rel string) Page {
	if p.Kind != KindAnnotate || s.annot == nil {
		return p
	}
	rel = pageFilePath(p.Dir, rel)
	full, whole := wholePath(rel)
	if !whole {
		base, err := filepath.EvalSymlinks(p.Dir)
		if clean := cleanFilePath(rel); err != nil || clean == "" || !inRepo(ctx, base) || !ignored(ctx, base, []string{clean})[clean] {
			return p
		}
	}
	for before, page := int64(0), 0; page < namingPages; page++ {
		items, more, err := s.annot.Answers(ctx, p.Thread, p.Conv, before, namingAnswers)
		if err != nil {
			return p
		}
		for _, it := range items {
			before = it.ID
			if whole && namesWhole(it.Markdown, full) || !whole && namesFile(it.Markdown, p.Dir, rel) {
				p.Kind, p.Text = KindAnswer, it.Markdown
				return p
			}
		}
		if !more || len(items) == 0 {
			break
		}
	}
	return p
}

// The newest answers that namingAnswer looks at.
const (
	namingAnswers = 50
	namingPages   = 4
)

// linkedFile finds the file that a link on page p opens. Its path is relative
// to the page's folder, or whole. A file outside that folder opens only when
// the page's answer names it and the daemon allows its place (WithPlaces); in
// is then a page of that one file, and shown is its whole path. The place is
// checked at each read, because a link in the path can change.
func (s *Server) linkedFile(p Page, rel string) (in Page, path, shown string) {
	rel = pageFilePath(p.Dir, rel)
	full, ok := wholePath(rel)
	if !ok || s.places == nil {
		return p, rel, ""
	}
	named := p.Kind == KindFiles && rel == p.InitialFile || p.Kind == KindAnswer && namesWhole(p.Text, full)
	if !named {
		return p, rel, ""
	}
	real, ok := s.places(full, p.Dir)
	if !ok || secretName(filepath.Base(real)) {
		return p, rel, ""
	}
	in = p
	in.Kind, in.Dir, in.InitialFile = KindFiles, filepath.Dir(real), filepath.Base(real)
	return in, in.InitialFile, filepath.ToSlash(full)
}

// wholePath reads "/…" and "~/…" as a clean path of this Mac.
func wholePath(rel string) (string, bool) {
	full := filepath.FromSlash(rel)
	if rest, ok := strings.CutPrefix(rel, "~/"); ok {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", false
		}
		full = filepath.Join(home, filepath.FromSlash(rest))
	}
	return filepath.Clean(full), filepath.IsAbs(full)
}

// pageFilePath turns a path from a link into one relative to the page's folder.
// An answer often names a file by its whole path ("/Users/me/project/a.md" or
// "~/project/a.md"). A whole path outside the folder stays as it is; when it
// names no file there, a leading "/" means the root of the folder, as in
// Markdown.
func pageFilePath(root, rel string) string {
	full, ok := wholePath(rel)
	if root == "" || !ok {
		return rel
	}
	roots := []string{root}
	if real, err := filepath.EvalSymlinks(root); err == nil && real != root {
		roots = append(roots, real)
	}
	for _, r := range roots {
		if in, err := filepath.Rel(r, full); err == nil && filepath.IsLocal(in) {
			return filepath.ToSlash(in)
		}
	}
	return rel
}

// namesFile tells whether an answer's text names the file rel of the folder
// root: as a relative path, a whole path, or a path from the home folder.
func namesFile(text, root, rel string) bool {
	rel = cleanFilePath(rel)
	return rel != "" && (namesAny(text, rel, "./"+rel) || namesWhole(text, filepath.Join(root, filepath.FromSlash(rel))))
}

// namesWhole tells whether text names the file full by its whole path or by
// its path from the home folder.
func namesWhole(text, full string) bool {
	names := []string{filepath.ToSlash(full)}
	if home, err := os.UserHomeDir(); err == nil {
		if in, err := filepath.Rel(home, full); err == nil && filepath.IsLocal(in) {
			names = append(names, "~/"+filepath.ToSlash(in))
		}
	}
	return namesAny(text, names...)
}

// namesAny tells whether one of the names is in text and stands alone there,
// so "ab.md" does not name "b.md".
func namesAny(text string, names ...string) bool {
	part := func(r rune) bool {
		return r == '/' || r == '-' || r == '_' || r == '~' || unicode.IsLetter(r) || unicode.IsDigit(r)
	}
	for _, name := range names {
		for at := 0; ; {
			i := strings.Index(text[at:], name)
			if i < 0 {
				break
			}
			start, end := at+i, at+i+len(name)
			before, _ := utf8.DecodeLastRuneInString(text[:start])
			after, n := utf8.DecodeRuneInString(text[end:])
			next, _ := utf8.DecodeRuneInString(text[end+n:])
			longer := part(after) || after == '.' && part(next) // "a.md.bak"
			if !(start > 0 && (part(before) || before == '.')) && !(end < len(text) && longer) {
				return true
			}
			at = start + 1
		}
	}
	return false
}

// regularNoSymlinkFile tells whether rel names a regular file whose path
// components contain no symlinks. This keeps the explicit ignored-file
// exception from following a path that changed after the offer was created.
func regularNoSymlinkFile(root, rel string) bool {
	if rel == "" {
		return false
	}
	current := root
	parts := strings.Split(filepath.ToSlash(rel), "/")
	for i, part := range parts {
		current = filepath.Join(current, filepath.FromSlash(part))
		fi, err := os.Lstat(current)
		if err != nil || fi.Mode()&os.ModeSymlink != 0 {
			return false
		}
		if i < len(parts)-1 && !fi.IsDir() {
			return false
		}
		if i == len(parts)-1 && !fi.Mode().IsRegular() {
			return false
		}
	}
	return true
}

// within tells whether p is root or inside it.
func within(root, p string) bool {
	return p == root || strings.HasPrefix(p, strings.TrimSuffix(root, string(filepath.Separator))+string(filepath.Separator))
}

// readDirPrefix retains at most maxDirectoryEntries names and reads one extra
// to detect truncation. File.ReadDir returns directory order, so callers sort
// the bounded prefix themselves.
func readDirPrefix(dir string) ([]os.DirEntry, bool, error) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	entries, err := f.ReadDir(maxDirectoryEntries + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, false, err
	}
	if len(entries) > maxDirectoryEntries {
		return entries[:maxDirectoryEntries], true, nil
	}
	return entries, false, nil
}

// listDir lists the folder real, which is rel as asked and realRel inside
// base. A large folder is only read up to maxDirectoryEntries raw names; a
// partial listing says so rather than implying it is complete.
func listDir(ctx context.Context, base, rel, realRel, real string, repo bool) (View, error) {
	des, partial, err := readDirPrefix(real)
	if err != nil {
		return View{}, ErrNoFile
	}
	v := View{Path: rel, Dir: true}
	var shown []os.DirEntry
	for _, de := range des {
		if !hiddenName(de.Name(), repo) {
			shown = append(shown, de)
		}
	}
	// Folders first: a link to a folder counts as a file here, and moves
	// with the folders once it is looked at.
	sort.Slice(shown, func(i, j int) bool {
		a, b := shown[i], shown[j]
		if a.IsDir() != b.IsDir() {
			return a.IsDir()
		}
		return strings.ToLower(a.Name()) < strings.ToLower(b.Name())
	})
	if partial {
		v.Note = "This folder is too large to list completely; some entries may be omitted."
	} else if len(shown) > maxEntries {
		v.Note = fmt.Sprintf("The first %d of %d entries.", maxEntries, len(shown))
	}
	if len(shown) > maxEntries {
		shown = shown[:maxEntries]
	}
	var ign map[string]bool
	if repo && len(shown) > 0 {
		paths := make([]string, len(shown))
		for i, de := range shown {
			paths[i] = path.Join(realRel, de.Name())
		}
		ign = ignored(ctx, base, paths)
	}
	for _, de := range shown {
		n := de.Name()
		if ign[path.Join(realRel, n)] {
			continue
		}
		e := Entry{Name: n}
		if fi, err := os.Stat(filepath.Join(real, n)); err == nil { // follows a link
			e.Dir = fi.IsDir()
			if !e.Dir {
				e.Size = fi.Size()
			}
		}
		v.Entries = append(v.Entries, e)
	}
	sort.SliceStable(v.Entries, func(i, j int) bool {
		a, b := v.Entries[i], v.Entries[j]
		if a.Dir != b.Dir {
			return a.Dir
		}
		return strings.ToLower(a.Name) < strings.ToLower(b.Name)
	})
	return v, nil
}

var imageTypes = map[string]string{
	".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif", ".webp": "image/webp",
}

// videoTypes are browser-previewable formats served with byte-range support.
var videoTypes = map[string]string{
	".mp4": "video/mp4", ".m4v": "video/x-m4v", ".mov": "video/quicktime",
	".webm": "video/webm", ".ogv": "video/ogg", ".mpeg": "video/mpeg", ".mpg": "video/mpeg",
	".3gp": "video/3gpp",
}

// audioTypes are streamed like videoTypes.
var audioTypes = map[string]string{
	".mp3": "audio/mpeg", ".m4a": "audio/mp4", ".aac": "audio/aac", ".wav": "audio/wav",
	".flac": "audio/flac", ".ogg": "audio/ogg", ".oga": "audio/ogg", ".opus": "audio/ogg",
	".aif": "audio/aiff", ".aiff": "audio/aiff",
}

// mediaType is the content type of a video or audio extension (".mp4").
func mediaType(ext string) (string, bool) {
	ext = strings.ToLower(ext)
	if t, ok := videoTypes[ext]; ok {
		return t, true
	}
	t, ok := audioTypes[ext]
	return t, ok
}

// IsMedia tells whether the Mini App can play a file with this name.
func IsMedia(name string) bool {
	_, ok := mediaType(filepath.Ext(name))
	return ok
}

// MediaExts lists the extensions of the video and audio files that the Mini
// App can play, with the dot.
func MediaExts() []string {
	return append(slices.Collect(maps.Keys(videoTypes)), slices.Collect(maps.Keys(audioTypes))...)
}

// openExternalPDF opens only a PDF, using the same root, hidden-file, ignored-
// file, and no-symlink checks as external media streams.
func openExternalPDF(ctx context.Context, root, rel, offeredFile string) (*os.File, os.FileInfo, error) {
	rel = cleanFilePath(rel)
	if rel == "" || !strings.EqualFold(path.Ext(rel), ".pdf") {
		return nil, nil, ErrNoFile
	}
	return openExternalMedia(ctx, root, rel, offeredFile)
}

// openExternalMedia opens a visible regular file under root. Unlike the
// ordinary browser preview, this rejects symlink components so a later stream
// request cannot use a link to redirect the file after validation.
func openExternalMedia(ctx context.Context, root, rel, offeredFile string) (*os.File, os.FileInfo, error) {
	rel = cleanFilePath(rel)
	if rel == "" {
		return nil, nil, ErrNoFile
	}
	base, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, nil, ErrNoFile
	}
	repo := inRepo(ctx, base)
	if hiddenPath(rel, repo) {
		return nil, nil, ErrNoFile
	}
	if repo {
		if ignored(ctx, base, []string{rel})[rel] && (offeredFile == "" || cleanFilePath(offeredFile) != rel) {
			return nil, nil, ErrNoFile
		}
	}
	f, info, err := openRegularNoSymlink(base, rel)
	if err != nil {
		return nil, nil, ErrNoFile
	}
	return f, info, nil
}

// openRegularNoSymlink opens rel beneath root without following any symlink
// component. Each directory is opened relative to an anchored os.Root, then
// compared with the entry seen by Lstat to detect replacement during the
// check. The final file is opened with O_NOFOLLOW and checked the same way.
func openRegularNoSymlink(root, rel string) (*os.File, os.FileInfo, error) {
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if rel == "" || len(parts) == 0 {
		return nil, nil, ErrNoFile
	}
	current, err := os.OpenRoot(root)
	if err != nil {
		return nil, nil, ErrNoFile
	}
	for _, part := range parts[:len(parts)-1] {
		info, err := current.Lstat(filepath.FromSlash(part))
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			current.Close()
			return nil, nil, ErrNoFile
		}
		next, err := current.OpenRoot(filepath.FromSlash(part))
		if err != nil {
			current.Close()
			return nil, nil, ErrNoFile
		}
		opened, err := next.Stat(".")
		if err != nil || !os.SameFile(info, opened) {
			next.Close()
			current.Close()
			return nil, nil, ErrNoFile
		}
		current.Close()
		current = next
	}
	defer current.Close()
	name := filepath.FromSlash(parts[len(parts)-1])
	before, err := current.Lstat(name)
	if err != nil || before.Mode()&os.ModeSymlink != 0 || !before.Mode().IsRegular() {
		return nil, nil, ErrNoFile
	}
	f, err := current.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, ErrNoFile
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(before, info) {
		f.Close()
		return nil, nil, ErrNoFile
	}
	return f, info, nil
}

// showFile shows the file real. It opens the file without following a
// link and without waiting (a FIFO put there since the checks does not
// block), and shows it only when what it opened is a regular file.
func showFile(real, rel string, redact func(string) string, cache *viewCache) (View, error) {
	v := View{Path: rel}
	f, err := os.OpenFile(real, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return View{}, ErrNoFile
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return View{}, ErrNoFile
	}
	size := fi.Size()
	ext := strings.ToLower(path.Ext(rel))
	if ext == ".pdf" {
		v.Note = fmt.Sprintf("PDF file, %s.", Size(size))
		return v, nil
	}
	if t, ok := mediaType(ext); ok {
		kind := "Video"
		if strings.HasPrefix(t, "audio/") {
			kind = "Audio"
		}
		v.Note = fmt.Sprintf("%s file, %s.", kind, Size(size))
		return v, nil
	}
	if mime, ok := imageTypes[ext]; ok {
		if size > maxImageBytes {
			v.Note = fmt.Sprintf("Image, %s: too big to show.", Size(size))
			return v, nil
		}
		data, err := io.ReadAll(io.LimitReader(f, maxImageBytes))
		if err != nil {
			return View{}, ErrNoFile
		}
		v.HTML = `<img class="image" alt="" src="data:` + mime + ";base64," + base64.StdEncoding.EncodeToString(data) + `">`
		return v, nil
	}
	// Only a text's view is cached, and only a redacted one.
	var key viewKey
	keep := false
	if cache != nil && redact != nil {
		if key, keep = newViewKey(real, rel, fi); keep {
			if got, ok := cache.get(key); ok {
				return got, nil
			}
		}
	}
	data, err := io.ReadAll(io.LimitReader(f, maxTextBytes))
	if err != nil {
		return View{}, ErrNoFile
	}
	if !isText(data, size > maxTextBytes) {
		v.Note = fmt.Sprintf("Binary file, %s.", Size(size))
		return v, nil
	}
	text := string(data)
	if size > maxTextBytes {
		// Cut at the last whole line, so no character is cut in two.
		if i := strings.LastIndexByte(text, '\n'); i > 0 {
			text = text[:i+1]
		}
		v.Note = fmt.Sprintf("The first %s of %s.", Size(int64(len(text))), Size(size))
	}
	lines := strings.Count(text, "\n")
	if redact != nil {
		text = redact(text)
	}
	switch ext {
	case ".md", ".markdown":
		v.HTML = `<div class="markdown">` + RenderAnswer(text) + `</div>`
	case ".html", ".htm":
		policy := `<meta http-equiv="Content-Security-Policy" content="default-src 'none'; script-src 'none'; connect-src 'none'; img-src data:; style-src 'unsafe-inline'; font-src data:; object-src 'none'; frame-src 'none'; base-uri 'none'; form-action 'none'; navigate-to 'none">`
		doc := `<!doctype html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">` + policy + `</head><body>` + text + `</body></html>`
		v.HTML = `<iframe class="html-viewer" sandbox="" title="` + html.EscapeString(filepath.Base(rel)) + `" srcdoc="` + html.EscapeString(doc) + `"></iframe>`
		v.externalHTML = text
	default:
		// HTML drops a line break right after <pre>, and reads a lone \r as one.
		first := ""
		if strings.HasPrefix(text, "\n") || strings.HasPrefix(text, "\r") {
			first = "\n"
		}
		v.HTML = `<pre class="code">` + first + html.EscapeString(text) + `</pre>`
		v.Lines = strings.Count(text, "\n") == lines && strings.Count(text, "\r") == strings.Count(text, "\r\n")
	}
	if keep {
		// Not when the file changed while it was read.
		if after, err := f.Stat(); err == nil {
			if k, ok := newViewKey(real, rel, after); ok && k == key {
				cache.put(key, v)
			}
		}
	}
	return v, nil
}

// isText tells whether data looks like text: no NUL byte, and valid UTF-8
// (the end may be cut when the file was cut).
func isText(data []byte, cut bool) bool {
	if bytes.IndexByte(data, 0) >= 0 {
		return false
	}
	if cut {
		for i := 0; i < utf8.UTFMax && len(data) > 0 && !utf8.Valid(data); i++ {
			data = data[:len(data)-1]
		}
	}
	return utf8.Valid(data)
}

// Size is a byte count for people: "512 B", "2.1 KB", "3.4 MB".
func Size(n int64) string {
	switch {
	case n < 1000:
		return fmt.Sprintf("%d B", n)
	case n < 1000*1000:
		return fmt.Sprintf("%.1f KB", float64(n)/1000)
	}
	return fmt.Sprintf("%.1f MB", float64(n)/1000/1000)
}

// gitSlots caps the git calls of the file browser that run at once.
var gitSlots = make(chan struct{}, 2)

// gitCmd runs git in dir with a time limit, without the user's fsmonitor
// (it can start a daemon).
func gitCmd(ctx context.Context, dir string, stdin string, args ...string) ([]byte, error) {
	return gitRun(ctx, dir, 5*time.Second, stdin, args...)
}

// maxGitOutput caps what one git call may print: more is an error.
const maxGitOutput = 32 << 20

// errGitOutput is a git call that printed more than its cap.
var errGitOutput = errors.New("miniapp: git printed too much")

// gitRun runs git in dir like gitCmd, with a time limit of its own. Output
// beyond maxGitOutput is an error.
func gitRun(ctx context.Context, dir string, limit time.Duration, stdin string, args ...string) ([]byte, error) {
	out, over, err := gitOut(ctx, dir, limit, maxGitOutput, stdin, args...)
	if over {
		return nil, errGitOutput
	}
	return out, err
}

// capped keeps the first max bytes written to it. A write beyond them
// fails, so git stops at once (a broken pipe).
type capped struct {
	b    bytes.Buffer
	max  int
	over bool
}

func (c *capped) Write(p []byte) (int, error) {
	if room := c.max - c.b.Len(); len(p) > room {
		c.b.Write(p[:max(room, 0)])
		c.over = true
		return 0, errGitOutput
	}
	return c.b.Write(p)
}

// gitOut runs git in dir and keeps the first max bytes of its output; over
// tells that there was more (then err is nil).
func gitOut(ctx context.Context, dir string, limit time.Duration, max int, stdin string, args ...string) (out []byte, over bool, err error) {
	// The wait for a slot has a limit of its own: the calls of one request can
	// wait for each other.
	wait, stop := context.WithTimeout(ctx, 2*limit)
	defer stop()
	select { // a few at a time, however many requests come
	case gitSlots <- struct{}{}:
		defer func() { <-gitSlots }()
	case <-wait.Done():
		return nil, false, wait.Err()
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir, "-c", "core.fsmonitor=false"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0")
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	c := &capped{max: max}
	cmd.Stdout = c
	err = cmd.Run()
	if c.over {
		return c.b.Bytes(), true, nil
	}
	return c.b.Bytes(), false, err
}

// inRepo tells whether dir is in a git repository's work tree.
func inRepo(ctx context.Context, dir string) bool {
	out, err := gitCmd(ctx, dir, "", "rev-parse", "--is-inside-work-tree")
	return err == nil && strings.TrimSpace(string(out)) == "true"
}

// ignored returns which of the paths (relative to dir, with "/") git
// ignores. A tracked file is not ignored. When git fails, every path counts
// as ignored: nothing is shown that should be hidden.
func ignored(ctx context.Context, dir string, paths []string) map[string]bool {
	out := make(map[string]bool, len(paths))
	var in strings.Builder
	for _, p := range paths {
		in.WriteString(p)
		in.WriteByte(0)
	}
	res, err := gitCmd(ctx, dir, in.String(), "check-ignore", "-z", "--stdin")
	var exit *exec.ExitError
	if err != nil && !(errors.As(err, &exit) && exit.ExitCode() == 1) { // 1: none is ignored
		for _, p := range paths {
			out[p] = true
		}
		return out
	}
	for _, p := range strings.Split(string(res), "\x00") {
		if p != "" {
			out[p] = true
		}
	}
	return out
}

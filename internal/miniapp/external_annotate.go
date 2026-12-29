package miniapp

import (
	"bytes"
	"encoding/json"
	"html/template"
	"net/http"
	"strings"
)

const externalAnnotateHeader = "X-Rex-External-Annotate"

func (s *Server) externalAnnotateAvailable(login string) bool {
	return s.annot != nil && s.externalAnswerAvailable(login)
}

func (s *Server) externalAnnotateRequestOK(r *http.Request) bool {
	if r.Method != http.MethodGet || r.URL.Path != "/api/annotate" ||
		!fromTailnet(r) || !s.externalAnnotateAvailable(tailnetLogin(r)) {
		return false
	}
	p, ok := s.load(r.URL.Query().Get("id"))
	return ok && p.Kind == KindAnnotate
}

type initialAnnotateCard struct {
	At   string
	Body template.HTML // produced by RenderPlain or RenderAnswer
}

var initialAnnotatePage = template.Must(template.New("initial-annotate").Parse(`<main id="page" class="annot-page">
<div class="alist" data-initial-annotate="{{.Data}}">{{range .Cards}}<article class="ans-card"><div class="ans-head"><span class="ans-at">{{.At}}</span></div><div class="ans content">{{.Body}}</div></article>{{end}}</div>
</main>`))

// Render initial answer blocks into the document so Safari can focus a real
// answer without waiting for a fetch. Older answers still load in batches.
func (s *Server) externalAnnotate(w http.ResponseWriter, r *http.Request) {
	if !fromTailnet(r) || !s.externalAnnotateAvailable(tailnetLogin(r)) {
		http.NotFound(w, r)
		return
	}
	q := r.URL.Query()
	p, ok := s.load(q.Get("p"))
	if !ok || p.Kind != KindAnnotate || q.Has("k") {
		http.NotFound(w, r)
		return
	}
	list, err := s.renderAnnotateList(r, p, 0)
	if err != nil {
		http.Error(w, "Could not read the answers. Try again.", http.StatusServiceUnavailable)
		return
	}
	cards := make([]initialAnnotateCard, 0, len(list.Items))
	for i := range list.Items {
		it := &list.Items[i]
		cards = append(cards, initialAnnotateCard{At: it.At, Body: template.HTML(it.HTML)})
		it.HTML = "" // the HTML is already in the document
	}
	data, err := json.Marshal(list)
	if err != nil {
		http.Error(w, "Could not prepare Annotate.", http.StatusInternalServerError)
		return
	}
	var page bytes.Buffer
	if err := initialAnnotatePage.Execute(&page, struct {
		Data  string
		Cards []initialAnnotateCard
	}{string(data), cards}); err != nil {
		http.Error(w, "Could not prepare Annotate.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("X-Frame-Options", "DENY")
	policy := strings.Replace(w.Header().Get("Content-Security-Policy"), " https://telegram.org", "", 1)
	w.Header().Set("Content-Security-Policy", policy+"; frame-ancestors 'none'")
	shell := bytes.Replace(appShell, []byte(telegramWebAppScript), nil, 1)
	shell = bytes.Replace(shell, []byte(`<main id="page" class="note">Loading…</main>`), page.Bytes(), 1)
	_, _ = w.Write(shell)
}

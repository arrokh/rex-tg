package miniapp

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
)

// AttachBlockHeader carries the Rex block of the pane that asks for a topic.
// It is a header, not a body, so a web page cannot send it without a CORS
// preflight, which this server never allows.
const AttachBlockHeader = "X-Rex-Attach-Block"

// Status values of an AttachResult.
const (
	AttachExists  = "exists"  // the session had a topic already
	AttachCreated = "created" // the topic was made now
)

// AttachResult is the topic of a pane's session.
type AttachResult struct {
	Status string `json:"status"`
	Name   string `json:"name"`
	Link   string `json:"link"`
}

// Attacher finds or makes the topic of the agent session in a Rex block. The
// text of its error is shown to the user.
type Attacher func(ctx context.Context, block string) (AttachResult, error)

// WithAttach turns on POST /api/local/attach, which `rex-tg attach` calls.
func (s *Server) WithAttach(a Attacher) *Server {
	s.attach = a
	return s
}

func (s *Server) localAttach(w http.ResponseWriter, r *http.Request) {
	s.headers(w, "application/json")
	fail := func(code int, text string) {
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": text})
	}
	if !localOpenRequestOK(r) {
		fail(http.StatusForbidden, "Attach a session with rex-tg attach.")
		return
	}
	block := strings.TrimSpace(r.Header.Get(AttachBlockHeader))
	if block == "" || len(block) > 200 {
		fail(http.StatusBadRequest, "The Rex pane is missing.")
		return
	}
	if s.owner() == 0 || s.attach == nil {
		fail(http.StatusServiceUnavailable, "rex-tg is not paired with a Telegram account. Run rex-tg pair.")
		return
	}
	res, err := s.attach(r.Context(), block)
	if err != nil {
		fail(http.StatusConflict, err.Error())
		return
	}
	_ = json.NewEncoder(w).Encode(res)
}

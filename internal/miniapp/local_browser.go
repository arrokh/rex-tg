package miniapp

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	localTicketTTL   = 2 * time.Minute
	localSessionTTL  = 8 * time.Hour
	localCookieName  = "rex-tg-local"
	maxLocalTickets  = 64
	maxLocalSessions = 64
)

func newLocalToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func isLocalToken(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, c := range value {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func loopbackHost(value string) bool {
	if host, _, err := net.SplitHostPort(value); err == nil {
		value = host
	}
	value = strings.Trim(value, "[]")
	if strings.EqualFold(value, "localhost") {
		return true
	}
	ip := net.ParseIP(value)
	return ip != nil && ip.IsLoopback()
}

// localRequest accepts only direct loopback requests, not requests forwarded
// through Tailscale or Funnel.
func localRequest(r *http.Request) bool {
	if strings.TrimSpace(r.Header.Get("Tailscale-User-Login")) != "" ||
		strings.TrimSpace(r.Header.Get("Tailscale-Funnel-Request")) != "" {
		return false
	}
	return loopbackHost(r.RemoteAddr) && loopbackHost(r.Host)
}

func sameLocalOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return false
	}
	u, err := url.Parse(origin)
	if err != nil || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if !strings.EqualFold(u.Scheme, scheme) || !strings.EqualFold(u.Host, r.Host) {
		return false
	}
	fetchSite := r.Header.Get("Sec-Fetch-Site")
	return fetchSite == "" || fetchSite == "same-origin"
}

func (s *Server) localShellRequest(r *http.Request) bool {
	if r.Method != http.MethodGet || !localRequest(r) {
		return false
	}
	if r.Header.Get("Origin") != "" && !sameLocalOrigin(r) {
		return false
	}
	fetchSite := r.Header.Get("Sec-Fetch-Site")
	if fetchSite != "" && fetchSite != "none" && fetchSite != "same-origin" {
		return false
	}
	if r.URL.Path == "/app" && r.URL.Query().Get("local") != "1" {
		return false
	}
	switch r.URL.Path {
	case "/app", "/app.js",
		"/dashboard", "/dashboard.js", "/dashboard-analysis.js", "/dashboard-auth.js",
		"/ui-sdk-0.1.0-beta.24.js", "/ui-sdk-0.1.0-beta.24.css",
		"/xterm-5.5.0.js", "/xterm-5.5.0.css", "/mermaid-12.0.0.min.js":
		return true
	default:
		return false
	}
}

func isLocalBootstrapPath(path string) bool {
	return path == "/api/local/open" || path == "/api/local/attach" || path == "/api/local/dashboard/open" || path == "/api/local/redeem"
}

func localOpenRequestOK(r *http.Request) bool {
	return localRequest(r) && r.Header.Get("Origin") == "" &&
		r.Header.Get("Referer") == "" && r.Header.Get("Sec-Fetch-Site") == "" &&
		r.Header.Get("X-Telegram-Init-Data") == "" && r.Header.Get("X-Rex-Key") == "" &&
		r.ContentLength == 0 && len(r.TransferEncoding) == 0
}

func (s *Server) localOpen(w http.ResponseWriter, r *http.Request) {
	s.headers(w, "application/json")
	if !localOpenRequestOK(r) {
		http.Error(w, `{"error":"Open the local Board with rex-tg open."}`, http.StatusForbidden)
		return
	}
	if s.owner() == 0 || s.launch == nil || s.control == nil {
		http.Error(w, `{"error":"The Board is not ready. Check rex-tg status and try again."}`, http.StatusServiceUnavailable)
		return
	}
	result := s.launch.Launch(r.Context(), ViewPanel, 0)
	if result.Page == "" {
		http.Error(w, `{"error":"The Board is not ready. Check rex-tg status and try again."}`, http.StatusServiceUnavailable)
		return
	}
	ticket, err := newLocalToken()
	if err != nil {
		http.Error(w, `{"error":"Could not open the local Board."}`, http.StatusInternalServerError)
		return
	}
	now := s.now()
	s.localMu.Lock()
	s.pruneLocalAuthLocked(now)
	if len(s.localTickets) >= maxLocalTickets {
		s.localMu.Unlock()
		http.Error(w, `{"error":"Too many local Board openings. Wait a moment and try again."}`, http.StatusTooManyRequests)
		return
	}
	s.localTickets[ticket] = now.Add(localTicketTTL)
	s.localMu.Unlock()

	_ = json.NewEncoder(w).Encode(struct {
		Page   string `json:"page"`
		Ticket string `json:"ticket"`
	}{Page: result.Page, Ticket: ticket})
}

func (s *Server) localRedeem(w http.ResponseWriter, r *http.Request) {
	s.headers(w, "application/json")
	if !localRequest(r) || !sameLocalOrigin(r) {
		http.Error(w, `{"error":"This local Board session cannot be verified. Run rex-tg open again."}`, http.StatusForbidden)
		return
	}
	var body struct {
		Ticket string `json:"ticket"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil || !isLocalToken(body.Ticket) {
		http.Error(w, `{"error":"This local Board link is not valid. Run rex-tg open again."}`, http.StatusBadRequest)
		return
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		http.Error(w, `{"error":"This local Board link is not valid. Run rex-tg open again."}`, http.StatusBadRequest)
		return
	}
	session, err := newLocalToken()
	if err != nil {
		http.Error(w, `{"error":"Could not verify the local Board session."}`, http.StatusInternalServerError)
		return
	}
	now := s.now()
	s.localMu.Lock()
	s.pruneLocalAuthLocked(now)
	expires, ok := s.localTickets[body.Ticket]
	if !ok || !now.Before(expires) {
		s.localMu.Unlock()
		http.Error(w, `{"error":"This local Board link expired or was already used. Run rex-tg open again."}`, http.StatusForbidden)
		return
	}
	if len(s.localSessions) >= maxLocalSessions {
		s.localMu.Unlock()
		http.Error(w, `{"error":"Too many local Board sessions. Close an old Board and try again later."}`, http.StatusTooManyRequests)
		return
	}
	delete(s.localTickets, body.Ticket)
	sessionExpiry := now.Add(localSessionTTL)
	s.localSessions[session] = sessionExpiry
	s.localMu.Unlock()

	http.SetCookie(w, &http.Cookie{
		Name:     localCookieName,
		Value:    session,
		Path:     "/",
		HttpOnly: true,
		Secure:   r.TLS != nil,
		SameSite: http.SameSiteStrictMode,
		Expires:  sessionExpiry,
		MaxAge:   int(localSessionTTL.Seconds()),
	})
	_ = json.NewEncoder(w).Encode(struct {
		OK bool `json:"ok"`
	}{OK: true})
}

func (s *Server) pruneLocalAuthLocked(now time.Time) {
	for ticket, expires := range s.localTickets {
		if !now.Before(expires) {
			delete(s.localTickets, ticket)
		}
	}
	for session, expires := range s.localSessions {
		if !now.Before(expires) {
			delete(s.localSessions, session)
		}
	}
}

func (s *Server) localSessionOK(r *http.Request) bool {
	if !localRequest(r) || s.owner() == 0 {
		return false
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead && !sameLocalOrigin(r) {
		return false
	}
	cookie, err := r.Cookie(localCookieName)
	if err != nil || !isLocalToken(cookie.Value) {
		return false
	}
	now := s.now()
	s.localMu.Lock()
	s.pruneLocalAuthLocked(now)
	expires, ok := s.localSessions[cookie.Value]
	s.localMu.Unlock()
	return ok && now.Before(expires)
}

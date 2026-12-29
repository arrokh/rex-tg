package miniapp

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"rex-tg/internal/metrics"
)

//go:embed dashboard.html
var dashboardHTML []byte

//go:embed dashboard.js
var dashboardJS []byte

//go:embed dashboard_auth.js
var dashboardAuthJS []byte

// SetDashboard provides the authenticated, read-only dashboard snapshot. Set
// it before serving requests.
func (s *Server) SetDashboard(read func(context.Context, string, string) (metrics.Report, error)) *Server {
	s.dashboard = read
	return s
}

func (s *Server) dashboardShell(w http.ResponseWriter, r *http.Request) {
	s.headers(w, "text/html; charset=utf-8")
	var shell []byte
	localValues, localMarked := r.URL.Query()["local"]
	if localMarked {
		if len(localValues) != 1 || localValues[0] != "1" || !s.localShellRequest(r) {
			http.Error(w, "Open the local dashboard with rex-tg dashboard.", http.StatusForbidden)
			return
		}
		shell = localDashboardShell(w)
	} else if localRequest(r) {
		if !s.localSessionOK(r) {
			http.Error(w, "Open the local dashboard with rex-tg dashboard.", http.StatusForbidden)
			return
		}
		shell = localDashboardShell(w)
	} else {
		writeUnlessKnown(w, r, dashboardPage, version(dashboardPage), "no-cache")
		return
	}
	_, _ = w.Write(shell)
}

func localDashboardShell(w http.ResponseWriter) []byte {
	w.Header().Set("X-Frame-Options", "DENY")
	policy := strings.Replace(w.Header().Get("Content-Security-Policy"), " https://telegram.org", "", 1)
	w.Header().Set("Content-Security-Policy", policy+"; frame-ancestors 'none'")
	return bytes.Replace(dashboardPage, []byte(telegramWebAppScript), nil, 1)
}

func (s *Server) dashboardSummary(w http.ResponseWriter, r *http.Request) {
	s.headers(w, "application/json")
	if !s.dashboardAllowed(w, r) {
		return
	}
	if s.dashboard == nil {
		dashboardJSONError(w, http.StatusServiceUnavailable, "The dashboard is not ready.")
		return
	}
	rangeName, day, err := dashboardRange(r)
	if err != nil {
		dashboardJSONError(w, http.StatusBadRequest, "Invalid dashboard range.")
		return
	}
	report, err := s.dashboard(r.Context(), rangeName, day)
	if errors.Is(err, metrics.ErrRange) {
		dashboardJSONError(w, http.StatusBadRequest, "Invalid dashboard range.")
		return
	}
	if err != nil {
		dashboardJSONError(w, http.StatusServiceUnavailable, "Dashboard data is temporarily unavailable.")
		return
	}
	_ = json.NewEncoder(w).Encode(report)
}

// dashboardAllowed is deliberately narrower than allowed: a dashboard request
// requires a local browser session or Telegram-signed owner data, not a Board key.
func (s *Server) dashboardAllowed(w http.ResponseWriter, r *http.Request) bool {
	if s.dashboardLocalSessionOK(r) {
		return true
	}
	owner := int64(0)
	if s.owner != nil {
		owner = s.owner()
	}
	user, err := CheckInitData(r.Header.Get("X-Telegram-Init-Data"), s.secret, s.now(), MaxAge)
	if err == nil && owner != 0 && user == owner {
		if s.tailnet && s.logins != nil {
			s.logins.Owner(tailnetLogin(r))
		}
		return true
	}
	s.noteRefusal("unauthenticated dashboard request")
	dashboardJSONError(w, http.StatusForbidden, "Open the dashboard from Telegram or run rex-tg dashboard on your Mac.")
	return false
}

func (s *Server) dashboardLocalSessionOK(r *http.Request) bool {
	if !s.localSessionOK(r) {
		return false
	}
	if r.Header.Get("Origin") != "" && !sameLocalOrigin(r) {
		return false
	}
	fetchSite := r.Header.Get("Sec-Fetch-Site")
	return fetchSite == "" || fetchSite == "same-origin" || fetchSite == "none"
}

func dashboardRange(r *http.Request) (string, string, error) {
	if len(r.URL.RawQuery) > 128 {
		return "", "", metrics.ErrRange
	}
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(values) > 2 {
		return "", "", metrics.ErrRange
	}
	for key, vals := range values {
		if (key != "range" && key != "day") || len(vals) != 1 {
			return "", "", metrics.ErrRange
		}
	}
	ranges, hasRange := values["range"]
	days, hasDay := values["day"]
	if hasRange && hasDay {
		return "", "", metrics.ErrRange
	}
	if hasDay {
		return "", days[0], nil
	}
	if !hasRange {
		return "24h", "", nil
	}
	if ranges[0] == "" || len(ranges[0]) > 8 {
		return "", "", metrics.ErrRange
	}
	return ranges[0], "", nil
}

func dashboardJSONError(w http.ResponseWriter, status int, message string) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(struct {
		Error string `json:"error"`
	}{Error: message})
}

func (s *Server) dashboardLocalOpen(w http.ResponseWriter, r *http.Request) {
	s.headers(w, "application/json")
	if !localOpenRequestOK(r) {
		dashboardJSONError(w, http.StatusForbidden, "Open the local dashboard with rex-tg dashboard.")
		return
	}
	if s.owner == nil || s.owner() == 0 || s.dashboard == nil {
		dashboardJSONError(w, http.StatusServiceUnavailable, "The dashboard is not ready. Check rex-tg status and try again.")
		return
	}
	ticket, err := newLocalToken()
	if err != nil {
		dashboardJSONError(w, http.StatusInternalServerError, "Could not open the local dashboard.")
		return
	}
	now := s.now()
	s.localMu.Lock()
	s.pruneLocalAuthLocked(now)
	if len(s.localTickets) >= maxLocalTickets {
		s.localMu.Unlock()
		dashboardJSONError(w, http.StatusTooManyRequests, "Too many local dashboard openings. Wait a moment and try again.")
		return
	}
	s.localTickets[ticket] = now.Add(localTicketTTL)
	s.localMu.Unlock()
	_ = json.NewEncoder(w).Encode(struct {
		Ticket string `json:"ticket"`
	}{Ticket: ticket})
}

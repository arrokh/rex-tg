package miniapp

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"rex-tg/internal/metrics"
)

//go:embed dashboard_analysis.js
var dashboardAnalysisJS []byte

const maxAnalysisQuery = 512

// SetDashboardAnalysis provides comparisons for the dashboard and its
// exports. Set it before serving requests.
func (s *Server) SetDashboardAnalysis(read func(context.Context, metrics.AnalysisQuery) (metrics.Analysis, error)) *Server {
	s.analysis = read
	return s
}

func (s *Server) dashboardAnalysis(w http.ResponseWriter, r *http.Request) {
	a, _, ok := s.readAnalysis(w, r, false)
	if ok {
		_ = json.NewEncoder(w).Encode(a)
	}
}

// dashboardExport makes a new authorized read for each download. It sends a
// file only after the whole file is encoded.
func (s *Server) dashboardExport(w http.ResponseWriter, r *http.Request) {
	a, format, ok := s.readAnalysis(w, r, true)
	if !ok {
		return
	}
	raw, err := metrics.Export(a, format)
	if err != nil {
		analysisError(w, err)
		return
	}
	if format == "csv" {
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	}
	name := "rex-tg-dashboard-" + time.UnixMilli(a.GeneratedAt).UTC().Format("20060102T150405Z") + "." + format
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	w.Header().Set("Content-Length", strconv.Itoa(len(raw)))
	w.Header().Set("X-Dashboard-Snapshot", a.Snapshot)
	_, _ = w.Write(raw)
}

func (s *Server) readAnalysis(w http.ResponseWriter, r *http.Request, export bool) (metrics.Analysis, string, bool) {
	s.headers(w, "application/json")
	if !s.dashboardAllowed(w, r) {
		return metrics.Analysis{}, "", false
	}
	if s.analysis == nil {
		dashboardJSONError(w, http.StatusServiceUnavailable, "The dashboard is not ready.")
		return metrics.Analysis{}, "", false
	}
	q, format, err := analysisQuery(r, export)
	if err != nil {
		analysisError(w, err)
		return metrics.Analysis{}, "", false
	}
	a, err := s.analysis(r.Context(), q)
	if err != nil {
		analysisError(w, err)
		return metrics.Analysis{}, "", false
	}
	return a, format, true
}

func analysisError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, metrics.ErrRange):
		dashboardJSONError(w, http.StatusBadRequest, "Invalid comparison filters.")
	case errors.Is(err, metrics.ErrDetail):
		dashboardJSONError(w, http.StatusUnprocessableEntity, "Hourly detail is not retained for this range. Choose daily rows or a more recent range.")
	case errors.Is(err, metrics.ErrStale):
		dashboardJSONError(w, http.StatusConflict, "The displayed snapshot is too old. Update the comparison.")
	case errors.Is(err, metrics.ErrTooLarge):
		dashboardJSONError(w, http.StatusRequestEntityTooLarge, "This result is too large. Choose a shorter range, longer rows or no breakdown.")
	default:
		dashboardJSONError(w, http.StatusServiceUnavailable, "Dashboard data is temporarily unavailable.")
	}
}

func analysisQuery(r *http.Request, export bool) (metrics.AnalysisQuery, string, error) {
	var q metrics.AnalysisQuery
	if len(r.URL.RawQuery) > maxAnalysisQuery {
		return q, "", metrics.ErrRange
	}
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return q, "", metrics.ErrRange
	}
	format, asOf := "", ""
	fields := map[string]*string{
		"range": &q.Range, "from": &q.From, "to": &q.To, "base": &q.Base, "version": &q.Version, "base_version": &q.BaseVersion,
		"dimension": &q.Dimension, "granularity": &q.Granularity, "as_of": &asOf,
	}
	if export {
		fields["format"] = &format
	}
	for key, list := range values {
		field := fields[key]
		if field == nil || len(list) != 1 || list[0] == "" {
			return q, "", metrics.ErrRange
		}
		*field = list[0]
	}
	if asOf != "" {
		if q.AsOf, err = strconv.ParseInt(asOf, 10, 64); err != nil || q.AsOf <= 0 {
			return q, "", metrics.ErrRange
		}
	}
	if export && format != "csv" && format != "json" {
		return q, "", metrics.ErrRange
	}
	return q, format, nil
}

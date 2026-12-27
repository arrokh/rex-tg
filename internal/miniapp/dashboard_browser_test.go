//go:build browser

package miniapp

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"rex-tg/internal/metrics"
)

// This opt-in suite needs agent-browser and Chromium. It uses the real local
// ticket, auth bootstrap, router and assets, but no Telegram or Rex service.
func TestDashboardBrowser(t *testing.T) {
	if _, err := exec.LookPath("agent-browser"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("dashboard.fixture.json")
	if err != nil {
		t.Fatal(err)
	}
	var report metrics.Report
	if err := json.Unmarshal(raw, &report); err != nil {
		t.Fatal(err)
	}
	offset := time.Now().UnixMilli() - report.Now
	report.Now += offset
	report.LastFlush = report.Now
	report.From += offset
	report.To += offset
	report.Totals.LastOutage += offset
	report.Totals.LastRecovery += offset
	for i := range report.Series {
		report.Series[i].Start += offset
		report.Series[i].End += offset
	}
	var mode, reads, requests atomic.Int64
	s := New(fakeToken, func() int64 { return 42 }, nil, nil).WithTailnetOnly(true).SetDashboard(func(context.Context, string, string) (metrics.Report, error) {
		reads.Add(1)
		r := report
		switch mode.Load() {
		case 1:
			r.CoveredMS = 0
			r.Totals = metrics.Counts{}
			r.Series = nil
		case 2:
			r.LastFlush = r.Now - 3600000
			r.Anomaly = metrics.AnomalyStatus{State: "normal", PollMS: r.PollMS, ValidSamples: 24, RequiredSamples: 12}
			filtered := r.Incidents[:0]
			for _, incident := range r.Incidents {
				if incident.Category != "traffic_anomaly" {
					filtered = append(filtered, incident)
				}
			}
			r.Incidents = filtered
		case 3:
			return metrics.Report{}, errors.New("synthetic-private-failure")
		}
		return r, nil
	})
	history := syntheticHistory(t)
	s.SetDashboardAnalysis(func(ctx context.Context, q metrics.AnalysisQuery) (metrics.Analysis, error) {
		return history.Analyze(ctx, q, time.Now())
	})
	handler := s.Handler()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/dashboard/summary" {
			requests.Add(1)
		}
		if r.URL.Path == "/test-clock.js" {
			w.Header().Set("Content-Type", "text/javascript")
			_, _ = w.Write([]byte(dashboardTestClock))
			return
		}
		if r.URL.Path == "/dashboard" {
			captured := httptest.NewRecorder()
			handler.ServeHTTP(captured, r)
			for k, v := range captured.Header() {
				w.Header()[k] = v
			}
			w.WriteHeader(captured.Code)
			body := bytes.Replace(captured.Body.Bytes(), []byte(`<script src="/dashboard.js"></script>`), []byte(`<script src="/test-clock.js"></script><script src="/dashboard.js"></script>`), 1)
			_, _ = w.Write(body)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	defer server.Close()
	artifacts := os.Getenv("DASHBOARD_ARTIFACTS")
	if artifacts == "" {
		artifacts = t.TempDir()
	}
	if err := os.MkdirAll(artifacts, 0700); err != nil {
		t.Fatal(err)
	}
	session := "dashboard-" + rand.Text()
	ab := func(input string, args ...string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "agent-browser", append([]string{"--session", session, "--engine", "chrome"}, args...)...)
		if input != "" {
			cmd.Stdin = strings.NewReader(input)
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("agent-browser %s: %v\n%s", args[0], err, out)
		}
		return string(out)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "agent-browser", "--session", session, "close")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("owned browser cleanup: %v %s", err, out)
		}
	}()
	response, err := http.Post(server.URL+"/api/local/dashboard/open", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	var launch struct{ Ticket string }
	if err := json.NewDecoder(response.Body).Decode(&launch); err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if !isLocalToken(launch.Ticket) {
		t.Fatal("invalid local ticket")
	}
	ab("", "open", server.URL+"/dashboard?local=1#rex-tg-local="+launch.Ticket)
	ab("", "wait", "--fn", "document.querySelector('#attempts-value').textContent === '13'")
	helper, err := os.ReadFile("dashboard.agent-test.js")
	if err != nil {
		t.Fatal(err)
	}
	result := ab("(async()=>{"+string(helper)+"\nreturn await window.dashboardAgentTest();})()", "eval", "--stdin")
	t.Log("agent controls:", result)
	checks, err := os.ReadFile("testdata/dashboard/checks.js")
	if err != nil {
		t.Fatal(err)
	}
	t.Log("browser invariants:", ab(string(checks), "eval", "--stdin"))
	ab("", "press", "Tab")
	ab(`if(document.activeElement!==document.querySelector(".section-nav a[href='#overview']"))throw Error("Tab did not focus Overview");true`, "eval", "--stdin")
	ab("", "press", "Enter")
	ab("", "wait", "--fn", "location.hash === '#overview'")
	ab("", "focus", "#refresh-button")
	ab(`if(document.activeElement.id!=="refresh-button")throw Error("Refresh could not receive keyboard focus");true`, "eval", "--stdin")
	ab("", "press", "Space")
	ab("", "wait", "--fn", "window.__dashboardTestFetchCount === 4")
	compare, err := os.ReadFile("testdata/dashboard/compare.js")
	if err != nil {
		t.Fatal(err)
	}
	t.Log("comparison:", ab(string(compare), "eval", "--stdin"))
	ab(`(async()=>{const before=window.__dashboardTestFetchCount;window.dispatchEvent(new Event("pagehide"));await window.__advance(180000);if(window.__dashboardTestFetchCount!==before)throw Error("closed page refreshed");window.__restoreDashboardTestFetch();return true})()`, "eval", "--stdin")
	for _, view := range []struct{ name, width, height string }{{"desktop", "1280", "900"}, {"mobile", "390", "844"}} {
		for _, theme := range []string{"light", "dark"} {
			label := view.name + "-" + theme
			ab("", "set", "viewport", view.width, view.height)
			ab("", "open", server.URL+"/dashboard?local=1&theme="+theme)
			ab("", "wait", "--fn", "document.querySelector('#attempts-value').textContent === '13'")
			ab("", "wait", "--fn", "document.querySelectorAll('#heatmap-body tr').length === 7")
			t.Log(label, ab(`if(document.documentElement.scrollWidth>innerWidth)throw Error("horizontal overflow");({width:innerWidth,theme:document.documentElement.dataset.theme})`, "eval", "--stdin"))
			var icon struct {
				Present    bool    `json:"present"`
				Decorative bool    `json:"decorative"`
				Display    string  `json:"display"`
				Width      float64 `json:"width"`
				Height     float64 `json:"height"`
			}
			if err := json.Unmarshal([]byte(ab(`(()=>{const i=document.querySelector("#refresh-button svg.refresh-icon");const r=i&&i.getBoundingClientRect();return {present:!!i,decorative:i&&i.getAttribute("aria-hidden")==="true",display:i?getComputedStyle(i).display:"none",width:r?r.width:0,height:r?r.height:0}})()`, "eval", "--stdin")), &icon); err != nil {
				t.Fatalf("%s refresh icon: %v", label, err)
			}
			if !icon.Present || !icon.Decorative || icon.Display == "none" || icon.Width <= 0 || icon.Height <= 0 {
				t.Fatalf("%s refresh icon should be visible and decorative at every viewport, got %+v", label, icon)
			}
			if view.name == "mobile" {
				var button struct {
					Width  float64 `json:"width"`
					Height float64 `json:"height"`
				}
				if err := json.Unmarshal([]byte(ab(`(()=>{const r=document.querySelector("#refresh-button").getBoundingClientRect();return {width:r.width,height:r.height}})()`, "eval", "--stdin")), &button); err != nil {
					t.Fatalf("%s refresh button size: %v", label, err)
				}
				if button.Width < 44 || button.Width > 96 || button.Height < 44 || button.Height > 48 {
					t.Fatalf("%s refresh button should stay compact with a 44px touch target, got %.1fx%.1f", label, button.Width, button.Height)
				}
				ab(`document.querySelector(".section-nav a[href='#incidents']").click();true`, "eval", "--stdin")
				ab("", "wait", "--fn", "location.hash === '#incidents'")
				var incident struct {
					Category       string  `json:"category"`
					Status         string  `json:"status"`
					When           string  `json:"when"`
					Duration       string  `json:"duration"`
					Details        string  `json:"details"`
					Display        string  `json:"display"`
					Visibility     string  `json:"visibility"`
					Width          float64 `json:"width"`
					Height         float64 `json:"height"`
					Top            float64 `json:"top"`
					Bottom         float64 `json:"bottom"`
					ViewportHeight float64 `json:"viewport_height"`
					ScrollWidth    float64 `json:"scroll_width"`
					ClientWidth    float64 `json:"client_width"`
					CurrentSection string  `json:"current_section"`
				}
				inspection := `(()=>{const item=[...document.querySelectorAll(".incident-item")].find(x=>x.querySelector("h3")?.textContent==="Network outage");if(!item)throw Error("network incident missing");item.scrollIntoView({block:"center"});const details=item.querySelector(".incident-details"),r=item.getBoundingClientRect(),style=getComputedStyle(details);return {category:item.querySelector("h3").textContent,status:item.querySelector(".incident-status").textContent,when:item.querySelector(".incident-when").textContent,duration:item.querySelector(".incident-duration").textContent,details:details.textContent,display:style.display,visibility:style.visibility,width:r.width,height:r.height,top:r.top,bottom:r.bottom,viewport_height:innerHeight,scroll_width:item.scrollWidth,client_width:item.clientWidth,current_section:document.querySelector(".section-nav a[href='#incidents']").getAttribute("aria-current")}})()`
				if err := json.Unmarshal([]byte(ab(inspection, "eval", "--stdin")), &incident); err != nil {
					t.Fatalf("%s mobile incident inspection: %v", label, err)
				}
				if incident.Category != "Network outage" || incident.Status != "Resolved" || !strings.Contains(incident.When, "ended") || !strings.Contains(incident.Duration, "9h") || incident.Details != "A normal response confirmed recovery." {
					t.Fatalf("%s mobile incident content is incomplete: %+v", label, incident)
				}
				if incident.Display == "none" || incident.Visibility != "visible" || incident.Width <= 0 || incident.Height <= 0 || incident.Top < 0 || incident.Bottom > incident.ViewportHeight || incident.ScrollWidth > incident.ClientWidth || incident.CurrentSection != "location" {
					t.Fatalf("%s incident cannot be inspected without hover or clipping: %+v", label, incident)
				}
				if theme == "light" {
					ab("", "screenshot", filepath.Join(artifacts, "dashboard-mobile-incident-light.png"))
				}
			}
			ab("", "screenshot", filepath.Join(artifacts, "dashboard-"+label+".png"), "--full")
			ab(`document.querySelector("#compare").scrollIntoView();if(document.querySelector("#compare-title").getBoundingClientRect().top<document.querySelector(".section-nav").getBoundingClientRect().bottom)throw Error("navigation covers the heading");true`, "eval", "--stdin")
			ab("", "screenshot", filepath.Join(artifacts, "compare-"+label+".png"))
			ab(`document.querySelector("#heatmap-area").scrollIntoView();true`, "eval", "--stdin")
			ab("", "screenshot", filepath.Join(artifacts, "heatmap-"+label+".png"))
			audit := ab("", "a11y", "--json")
			if err := os.WriteFile(filepath.Join(artifacts, "dashboard-a11y-"+label+".json"), []byte(audit), 0600); err != nil {
				t.Fatal(err)
			}
			var result struct {
				Success bool `json:"success"`
				Data    struct {
					Violations []json.RawMessage `json:"violations"`
				} `json:"data"`
			}
			if err := json.Unmarshal([]byte(audit), &result); err != nil || !result.Success {
				t.Fatal("unreadable accessibility result", err)
			}
			if len(result.Data.Violations) > 0 {
				t.Fatalf("%s accessibility violations: %s", label, audit)
			}
		}
	}
	for _, tc := range []struct {
		mode int64
		want string
	}{{1, "No coverage"}, {2, "Data is stale"}} {
		mode.Store(tc.mode)
		ab("", "open", server.URL+"/dashboard?local=1")
		ab("", "wait", "--fn", "document.querySelector('#health-label').textContent.includes("+strconvQuote(tc.want)+")")
	}
	mode.Store(3)
	ab("", "open", server.URL+"/dashboard?local=1")
	ab("", "wait", "--fn", "document.querySelector('#error-banner').textContent.includes('temporarily unavailable')")
	ab(`if(document.body.textContent.includes("synthetic-private"))throw Error("raw error exposed");true`, "eval", "--stdin")
	s.localMu.Lock()
	s.localSessions = make(map[string]time.Time)
	s.localMu.Unlock()
	ab("", "open", server.URL+"/dashboard?local=1")
	ab("", "wait", "--fn", "document.querySelector('#refresh-button').disabled && document.querySelector('#request-status').textContent.includes('expired')")
	ab("", "wait", "--fn", "document.querySelector('#compare-status').textContent.includes('expired') && document.querySelector('#export-csv').disabled")
	refused := requests.Load()
	ab("window.__advance(180000)", "eval", "--stdin")
	if requests.Load() != refused {
		t.Fatal("expired session kept refreshing")
	}
	// Every successful data request really passed the authenticated callback.
	if reads.Load() < 8 {
		t.Fatalf("too few authenticated requests: %d", reads.Load())
	}
	t.Logf("authenticated reads=%d; artifacts=%s", reads.Load(), artifacts)
}

// syntheticHistory has two builds with unequal uptime, a gap, a quiet stretch
// and an upgrade in the middle of a bucket.
func syntheticHistory(t *testing.T) *metrics.Storage {
	t.Helper()
	db, err := metrics.OpenStorage(filepath.Join(t.TempDir(), "state", "metrics.db"), "Asia/Jakarta")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	const bucket = 5 * time.Minute
	end := time.Now().Truncate(bucket)
	upgrade := end.Add(-20*time.Hour + 2*time.Minute)
	add := func(version string, start, stop time.Time, attempts int64) {
		covered := stop.Sub(start).Milliseconds()
		b := metrics.Batch{
			Key: strings.ToLower(hex.EncodeToString([]byte(start.Format("20060102150405")))), Version: version, PollMS: 30_000,
			Start: start.UnixMilli(), End: stop.UnixMilli(), CoveredMS: covered,
			Counts: metrics.Counts{
				ActivityCoveredMS: covered, Attempts: attempts, Initial: attempts, Polls: attempts / 2,
				Outcomes: map[string]int64{"success": attempts}, Sources: map[string]int64{"outbox.sendMessage": attempts},
				Activity: map[string]metrics.RuntimeActivity{"pi": {Outcomes: map[string]int64{"final": attempts / 4}}},
			},
		}
		if err := db.Write(t.Context(), b); err != nil {
			t.Fatal(err)
		}
	}
	for at := end.Add(-46 * time.Hour); at.Before(end); at = at.Add(bucket) {
		hours := int(end.Sub(at).Hours())
		attempts := int64(at.Hour() % 7 * 2)
		switch {
		case hours >= 30 && hours < 34: // gap
		case at.Before(upgrade) && at.Add(bucket).After(upgrade):
			add("0.9.0", at, upgrade, 4)
			add("0.10.0", upgrade, at.Add(bucket), 8)
		case at.Before(upgrade):
			add("0.9.0", at, at.Add(bucket), attempts)
		default:
			add("0.10.0", at, at.Add(bucket), attempts+2)
		}
	}
	return db
}

func strconvQuote(s string) string { b, _ := json.Marshal(s); return string(b) }

const dashboardTestClock = `
(function(){
 const nativeTimeout=window.setTimeout.bind(window);
 const nativeClear=window.clearTimeout.bind(window);
 let now=Date.now(), next=100000, timers=new Map();
 Date.now=()=>now;
 window.setTimeout=(fn,delay,...args)=>{
  if(delay<1000)return nativeTimeout(fn,delay,...args);
  const id=next++;timers.set(id,{at:now+delay,fn:()=>fn(...args)});return id;
 };
 window.clearTimeout=id=>{if(!timers.delete(id))nativeClear(id)};
 window.__advance=async ms=>{
  now+=ms;
  const due=[...timers.entries()].filter(([,t])=>t.at<=now);
  for(const [id,t] of due){timers.delete(id);t.fn()}
  await new Promise(r=>nativeTimeout(r,100));
 };
 const dark=new URLSearchParams(location.search).get("theme")==="dark";
 window.matchMedia=()=>({matches:dark,addEventListener(){}});
})();
`

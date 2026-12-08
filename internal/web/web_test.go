package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/diaskooo/app-quota-keenetic/internal/router"
	"github.com/diaskooo/app-quota-keenetic/internal/service"
	"github.com/diaskooo/app-quota-keenetic/internal/store"
)

type fakeCtl struct {
	st       service.Status
	calls    []string
	applyErr error

	updateErr error
	gotRaw    string
	gotRev    string
	catQ      string
	catKind   router.TargetKind
	catLimit  int
	histDays  int
	trafficQ  service.TrafficQuery
	loginErr  error
	setupErr  error
}

func (f *fakeCtl) Wake() { f.calls = append(f.calls, "wake") }
func (f *fakeCtl) Login(ctx context.Context, login, password string) error {
	if f.loginErr != nil {
		return f.loginErr
	}
	if login == "vpn-user" && password == "s3cret" {
		return service.ErrNoWebAccess
	}
	if login != "parent" || password != "s3cret" {
		return router.ErrBadCredentials
	}
	return nil
}
func (f *fakeCtl) Config() (*store.Config, string) {
	return &store.Config{Version: 1, PollIntervalSec: 300}, "rev1"
}
func (f *fakeCtl) UpdateConfig(raw []byte, rev string) (string, error) {
	f.calls = append(f.calls, "update")
	f.gotRaw, f.gotRev = string(raw), rev
	if f.updateErr != nil {
		return "", f.updateErr
	}
	return "rev2", nil
}
func (f *fakeCtl) Hosts(ctx context.Context) ([]service.HostInfo, error) {
	return []service.HostInfo{{Host: router.Host{MAC: "02:00:00:00:0a:01", Name: "<b>TAB</b>", Active: true}, Known: true, Random: true}}, nil
}
func (f *fakeCtl) Catalog(ctx context.Context, q string, kind router.TargetKind, limit int) ([]router.CatalogItem, error) {
	f.catQ, f.catKind, f.catLimit = q, kind, limit
	return nil, nil
}
func (f *fakeCtl) History(days int) (service.History, error) {
	f.histDays = days
	return service.History{Days: []store.DayRecord{}}, nil
}

func (f *fakeCtl) Journal() service.Journal {
	return service.Journal{Days: store.JournalDays, Entries: []store.JournalEntry{
		{At: 1764565200, Kind: store.JournalRule, Event: store.JournalOn, Rule: "youtube", Name: "<b>YT</b>", Reason: "limit"}}}
}

func (f *fakeCtl) Traffic(ctx context.Context, q service.TrafficQuery) (service.Traffic, error) {
	f.trafficQ = q
	if q.Range == "2h" {
		return service.Traffic{}, fmt.Errorf("%w: range", service.ErrBadTrafficQuery)
	}
	if q.Range == "1d" {
		return service.Traffic{}, errors.New("router down")
	}
	return service.Traffic{Range: q.Range, By: q.By, Series: []service.TrafficSeries{{Key: "application/28", Name: "<i>YT</i>"}}}, nil
}

func (f *fakeCtl) Status() service.Status { return f.st }
func (f *fakeCtl) LANAddrs() ([]service.LANAddr, error) {
	return []service.LANAddr{{IP: "192.168.1.1", Interface: "br0"}}, nil
}
func (f *fakeCtl) rule(name, rule string) error {
	f.calls = append(f.calls, name+":"+rule)
	if rule != "youtube" {
		return service.ErrUnknownRule
	}
	return nil
}
func (f *fakeCtl) BonusMB(rule string, mb int) error {
	f.calls = append(f.calls, "bonus-mb:"+itoa(mb))
	return f.rule("bonus", rule)
}
func (f *fakeCtl) Bonus(rule string, m int) error {
	f.calls = append(f.calls, "bonus-amount:"+itoa(m))
	return f.rule("bonus", rule)
}
func (f *fakeCtl) BlockNow(rule string) error     { return f.rule("block", rule) }
func (f *fakeCtl) UnblockToday(rule string) error { return f.rule("unblock", rule) }
func (f *fakeCtl) AllowFor(rule string, minutes int) error {
	f.calls = append(f.calls, "allow-minutes:"+itoa(minutes))
	return f.rule("allow", rule)
}
func (f *fakeCtl) ResetOverrides(rule string) error { return f.rule("reset", rule) }
func (f *fakeCtl) SetPaused(p bool) {
	f.calls = append(f.calls, map[bool]string{true: "pause:true", false: "pause:false"}[p])
}
func (f *fakeCtl) Apply(ctx context.Context) error {
	f.calls = append(f.calls, "apply")
	return f.applyErr
}
func (f *fakeCtl) Uninstall(ctx context.Context) error {
	f.calls = append(f.calls, "uninstall")
	return nil
}
func (f *fakeCtl) EnableNTCE(ctx context.Context) error {
	f.calls = append(f.calls, "ntce")
	return f.setupErr
}
func (f *fakeCtl) SetPublish(ctx context.Context, on bool) error {
	f.calls = append(f.calls, fmt.Sprintf("publish:%v", on))
	return f.setupErr
}

func (f *fakeCtl) SetRCIToken(ctx context.Context, token string) error {
	f.calls = append(f.calls, "rci-token:"+token)
	return f.setupErr
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func healthy() service.Status {
	return service.Status{
		Mode: "run", LastPoll: testNow(), ClockSynced: true,
		NTCE:  router.NTCEHealth{ServiceEnabled: true},
		Rules: []service.RuleStatus{{ID: "youtube", Name: "YouTube", Limit: 120, Used: 30, Remaining: 90}},
	}
}

func do(h http.Handler, method, path, body string, csrf bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if csrf {
		req.Header.Set(RequestHeader, "1")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestStatusJSON(t *testing.T) {
	rec := do(signedIn(t, &fakeCtl{st: healthy()}), http.MethodGet, "/api/status", "", false)
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("code=%d ct=%q", rec.Code, rec.Header().Get("Content-Type"))
	}
	var got service.Status
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Rules) != 1 || got.Rules[0].Remaining != 90 {
		t.Errorf("status = %+v", got)
	}
	if rec.Header().Get("X-Frame-Options") != "DENY" || rec.Header().Get("Cache-Control") != "no-store" {
		t.Error("security headers missing")
	}
}

func TestHealth(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*service.Status)
		code   int
	}{
		{"healthy", func(*service.Status) {}, http.StatusOK},
		{"ntce off", func(s *service.Status) { s.NTCE.ServiceEnabled = false }, http.StatusServiceUnavailable},
		{"clock unsynced", func(s *service.Status) { s.ClockSynced = false }, http.StatusServiceUnavailable},
		{"stale poll", func(s *service.Status) { s.LastPoll = testNow().Add(-time.Hour) }, http.StatusServiceUnavailable},
		{"router error", func(s *service.Status) { s.LastError = "rci: timeout" }, http.StatusServiceUnavailable},
		{"enforce error", func(s *service.Status) { s.EnforceError = "assign failed" }, http.StatusServiceUnavailable},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			st := healthy()
			tt.mutate(&st)
			if rec := do(signedIn(t, &fakeCtl{st: st}), http.MethodGet, "/api/health", "", false); rec.Code != tt.code {
				t.Errorf("code = %d, want %d", rec.Code, tt.code)
			}
		})
	}
}

func TestActions(t *testing.T) {
	tests := []struct {
		name      string
		path      string
		body      string
		code      int
		wantCalls []string
	}{
		{"bonus", "/api/rules/youtube/bonus", `{"minutes":30}`, http.StatusOK, []string{"bonus-amount:30", "bonus:youtube", "apply"}},
		{"bonus zero rejected", "/api/rules/youtube/bonus", `{"minutes":0}`, http.StatusBadRequest, nil},
		{"bonus too large", "/api/rules/youtube/bonus", `{"minutes":1000}`, http.StatusBadRequest, nil},
		{"bonus bad json", "/api/rules/youtube/bonus", `{`, http.StatusBadRequest, nil},
		{"traffic bonus", "/api/rules/youtube/bonus", `{"mb":500}`, http.StatusOK, []string{"bonus-mb:500", "bonus:youtube", "apply"}},
		{"traffic bonus too large", "/api/rules/youtube/bonus", `{"mb":200000}`, http.StatusBadRequest, nil},
		{"minutes and mb together", "/api/rules/youtube/bonus", `{"minutes":15,"mb":500}`, http.StatusBadRequest, nil},
		{"bonus empty", "/api/rules/youtube/bonus", `{}`, http.StatusBadRequest, nil},
		{"block", "/api/rules/youtube/block", ``, http.StatusOK, []string{"block:youtube", "apply"}},
		{"unblock", "/api/rules/youtube/unblock", ``, http.StatusOK, []string{"unblock:youtube", "apply"}},
		{"allow", "/api/rules/youtube/allow", `{"minutes":30}`, http.StatusOK, []string{"allow-minutes:30", "allow:youtube", "apply"}},
		{"allow zero rejected", "/api/rules/youtube/allow", `{"minutes":0}`, http.StatusBadRequest, nil},
		{"allow too long", "/api/rules/youtube/allow", `{"minutes":1441}`, http.StatusBadRequest, nil},
		{"allow empty", "/api/rules/youtube/allow", ``, http.StatusBadRequest, nil},
		{"reset", "/api/rules/youtube/reset", ``, http.StatusOK, []string{"reset:youtube", "apply"}},
		{"unknown rule", "/api/rules/nope/block", ``, http.StatusNotFound, []string{"block:nope"}},
		{"pause", "/api/pause", `{"paused":true}`, http.StatusOK, []string{"pause:true", "apply"}},
		{"pause needs value", "/api/pause", `{}`, http.StatusBadRequest, nil},
		{"uninstall", "/api/uninstall", ``, http.StatusOK, []string{"uninstall"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctl := &fakeCtl{st: healthy()}
			rec := do(signedIn(t, ctl), http.MethodPost, tt.path, tt.body, true)
			if rec.Code != tt.code {
				t.Fatalf("code = %d, want %d (%s)", rec.Code, tt.code, rec.Body)
			}
			if strings.Join(ctl.calls, ",") != strings.Join(tt.wantCalls, ",") {
				t.Errorf("calls = %v, want %v", ctl.calls, tt.wantCalls)
			}
		})
	}
}

func TestActionWithRouterDownIsAccepted(t *testing.T) {
	ctl := &fakeCtl{st: healthy(), applyErr: errors.New("rci: timeout")}
	rec := do(signedIn(t, ctl), http.MethodPost, "/api/rules/youtube/block", "", true)
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), "роутер недоступен") {
		t.Errorf("code=%d body=%s", rec.Code, rec.Body)
	}
}

func TestActionsRequireCSRFHeader(t *testing.T) {
	for _, path := range []string{"/api/rules/youtube/bonus", "/api/rules/youtube/block", "/api/pause", "/api/uninstall"} {
		ctl := &fakeCtl{st: healthy()}
		if rec := do(signedIn(t, ctl), http.MethodPost, path, `{"minutes":30,"paused":true}`, false); rec.Code != http.StatusForbidden || len(ctl.calls) != 0 {
			t.Errorf("%s without header: code=%d calls=%v", path, rec.Code, ctl.calls)
		}
	}
}

func TestGuardRejectsCrossSiteWrites(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	h := guard(ok)
	tests := []struct {
		name    string
		method  string
		headers map[string]string
		code    int
	}{
		{"get allowed", http.MethodGet, nil, http.StatusNoContent},
		{"post without header", http.MethodPost, nil, http.StatusForbidden},
		{"post with wrong header", http.MethodPost, map[string]string{RequestHeader: "yes"}, http.StatusForbidden},
		{"post cross-site", http.MethodPost, map[string]string{RequestHeader: "1", "Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
		{"post same-origin", http.MethodPost, map[string]string{RequestHeader: "1", "Sec-Fetch-Site": "same-origin"}, http.StatusNoContent},
		{"post no fetch metadata (old browser, curl)", http.MethodPost, map[string]string{RequestHeader: "1"}, http.StatusNoContent},
		{"preflight never approved", http.MethodOptions, map[string]string{"Origin": "https://evil.example"}, http.StatusMethodNotAllowed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(tt.method, "/api/x", nil)
			for k, v := range tt.headers {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tt.code {
				t.Errorf("code = %d, want %d", rec.Code, tt.code)
			}
			if rec.Header().Get("Access-Control-Allow-Origin") != "" {
				t.Error("CORS header must never be set")
			}
		})
	}
}

func TestPutConfig(t *testing.T) {
	cases := []struct {
		name      string
		body      string
		updateErr error
		wantCode  int
		wantCalls []string
	}{
		{"saved and applied", `{"revision":"rev1","config":{"version":1}}`, nil, http.StatusOK, []string{"update", "apply", "wake"}},
		{"validation error", `{"revision":"rev1","config":{"version":2}}`, &service.ConfigError{Err: errors.New("version: поддерживается только 1")}, http.StatusBadRequest, []string{"update"}},
		{"stale revision", `{"revision":"old","config":{"version":1}}`, service.ErrConflict, http.StatusConflict, []string{"update"}},
		{"no config", `{"revision":"rev1"}`, nil, http.StatusBadRequest, nil},
		{"not json", `version=1`, nil, http.StatusBadRequest, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeCtl{st: healthy(), updateErr: tc.updateErr}
			rec := do(signedIn(t, f), http.MethodPut, "/api/config", tc.body, true)
			if rec.Code != tc.wantCode {
				t.Fatalf("code = %d, want %d: %s", rec.Code, tc.wantCode, rec.Body)
			}
			if strings.Join(f.calls, ",") != strings.Join(tc.wantCalls, ",") {
				t.Errorf("calls = %v, want %v", f.calls, tc.wantCalls)
			}
			if tc.wantCode == http.StatusOK {
				if f.gotRev != "rev1" || f.gotRaw != `{"version":1}` {
					t.Errorf("passed rev=%q raw=%q", f.gotRev, f.gotRaw)
				}
				var resp struct{ Revision string }
				json.Unmarshal(rec.Body.Bytes(), &resp)
				if resp.Revision != "rev2" {
					t.Errorf("revision = %q, want rev2", resp.Revision)
				}
			}
		})
	}
}

func TestPutConfigRequiresCSRFHeader(t *testing.T) {
	f := &fakeCtl{st: healthy()}
	rec := do(signedIn(t, f), http.MethodPut, "/api/config", `{"revision":"rev1","config":{"version":1}}`, false)
	if rec.Code != http.StatusForbidden || len(f.calls) != 0 {
		t.Fatalf("code = %d calls = %v, want 403 and no update", rec.Code, f.calls)
	}
}

func TestQueryParamsAreClamped(t *testing.T) {
	f := &fakeCtl{st: healthy()}
	h := signedIn(t, f)
	rec := do(h, http.MethodGet, "/api/catalog?q=you&limit=100000", "", false)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" || f.catQ != "you" || f.catLimit != 200 {
		t.Errorf("catalog: code=%d body=%s q=%q limit=%d", rec.Code, rec.Body, f.catQ, f.catLimit)
	}
	if rec := do(h, http.MethodGet, "/api/catalog?kind=group", "", false); rec.Code != http.StatusOK || f.catKind != router.KindGroup || f.catLimit != 200 {
		t.Errorf("catalog kind=group: code=%d kind=%q limit=%d (all categories by default)", rec.Code, f.catKind, f.catLimit)
	}
	if do(h, http.MethodGet, "/api/catalog?q=you&kind=application", "", false); f.catLimit != 30 {
		t.Errorf("application search: limit=%d, want 30", f.catLimit)
	}
	if rec := do(h, http.MethodGet, "/api/catalog?kind=app", "", false); rec.Code != http.StatusBadRequest {
		t.Errorf("catalog kind=app: code=%d, want 400", rec.Code)
	}
	do(h, http.MethodGet, "/api/history?days=-5", "", false)
	if f.histDays != 1 {
		t.Errorf("history days = %d, want clamped to 1", f.histDays)
	}
	do(h, http.MethodGet, "/api/history?days=abc", "", false)
	if f.histDays != 30 {
		t.Errorf("history days = %d, want default 30", f.histDays)
	}
}

func TestJournalIsJSONEscaped(t *testing.T) {
	rec := do(signedIn(t, &fakeCtl{st: healthy()}), http.MethodGet, "/api/journal", "", false)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "<b>") || !strings.Contains(rec.Body.String(), `"days":7`) ||
		!strings.Contains(rec.Body.String(), `"event":"on"`) {
		t.Errorf("code=%d body=%s", rec.Code, rec.Body)
	}
}

func TestHostsAreJSONEscaped(t *testing.T) {
	rec := do(signedIn(t, &fakeCtl{st: healthy()}), http.MethodGet, "/api/hosts", "", false)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "<b>") || !strings.Contains(rec.Body.String(), `"random_mac":true`) {
		t.Errorf("code=%d body=%s", rec.Code, rec.Body)
	}
}

func TestServesUIWithCSP(t *testing.T) {
	h := signedIn(t, &fakeCtl{st: healthy()})
	for path, want := range map[string]string{"/": "<title>", "/app.js": "X-AQ-Request", "/style.css": "--series"} {
		rec := do(h, http.MethodGet, path, "", false)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), want) {
			t.Errorf("%s: code=%d, body lacks %q", path, rec.Code, want)
		}
		csp := rec.Header().Get("Content-Security-Policy")
		if !strings.Contains(csp, "default-src 'self'") || strings.Contains(csp, "unsafe-inline") {
			t.Errorf("%s: CSP = %q", path, csp)
		}
	}
	// paths of the router's own UI, remembered by browsers for this host name, lead to the page
	for _, p := range []string{"/dashboard", "/login", "/nope.js"} {
		if rec := do(h, http.MethodGet, p, "", false); rec.Code != http.StatusFound || rec.Header().Get("Location") != "/" {
			t.Errorf("%s: code = %d location = %q, want 302 to /", p, rec.Code, rec.Header().Get("Location"))
		}
	}
	if rec := do(h, http.MethodGet, "/api/nope", "", false); rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "error") {
		t.Errorf("unknown API: code = %d body = %s, want JSON 404", rec.Code, rec.Body)
	}
}

// The stylesheet's fonts exist, are served as woff2, cached for good and kept for offline start.
func TestServesFonts(t *testing.T) {
	h := signedIn(t, &fakeCtl{st: healthy()})
	css := do(h, http.MethodGet, "/style.css", "", false).Body.String()
	fonts := regexp.MustCompile(`url\((fonts/[^)]+\.woff2)\)`).FindAllStringSubmatch(css, -1)
	if len(fonts) == 0 {
		t.Fatal("style.css references no fonts")
	}
	for _, m := range fonts {
		rec := do(h, http.MethodGet, "/"+m[1], "", false)
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "font/woff2" || !strings.HasPrefix(rec.Body.String(), "wOF2") {
			t.Errorf("%s: code = %d, type = %q", m[1], rec.Code, rec.Header().Get("Content-Type"))
		}
		if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "immutable") {
			t.Errorf("%s: Cache-Control = %q, want immutable", m[1], cc)
		}
	}
	if cc := do(h, http.MethodGet, "/style.css", "", false).Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("style.css: Cache-Control = %q, want no-store", cc)
	}
	if !strings.Contains(do(h, http.MethodGet, "/sw.js", "", false).Body.String(), "'"+fonts[0][1]+"'") {
		t.Errorf("sw.js does not cache %s for offline start", fonts[0][1])
	}
}

func TestInstallableAsPWA(t *testing.T) {
	h := signedIn(t, &fakeCtl{st: healthy()})

	page := do(h, http.MethodGet, "/", "", false).Body.String()
	// behind the Keenetic proxy the manifest is fetched only with credentials
	if !strings.Contains(page, `rel="manifest" href="manifest.json" crossorigin="use-credentials"`) {
		t.Error("page lacks a manifest link with use-credentials")
	}

	rec := do(h, http.MethodGet, "/manifest.json", "", false)
	var m struct {
		Name     string
		StartURL string `json:"start_url"`
		Display  string
		Icons    []struct{ Src, Sizes, Type, Purpose string }
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &m) != nil {
		t.Fatalf("manifest: code=%d body=%s", rec.Code, rec.Body)
	}
	if m.Name == "" || m.StartURL != "/" || m.Display != "standalone" {
		t.Errorf("manifest = %+v", m)
	}
	sizes := map[string]bool{}
	for _, ic := range m.Icons {
		rec := do(h, http.MethodGet, "/"+ic.Src, "", false)
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != ic.Type {
			t.Errorf("icon %s: code=%d type=%q, want %q", ic.Src, rec.Code, rec.Header().Get("Content-Type"), ic.Type)
		}
		if ic.Type == "image/png" {
			sizes[ic.Sizes+" "+ic.Purpose] = true
		}
	}
	for _, want := range []string{"192x192 any", "512x512 any", "512x512 maskable"} {
		if !sizes[want] {
			t.Errorf("manifest lacks a PNG icon %q", want)
		}
	}

	rec = do(h, http.MethodGet, "/sw.js", "", false)
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/javascript") {
		t.Fatalf("sw.js: code=%d type=%q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if strings.Contains(body, swVersionMark) || !regexp.MustCompile(`const VERSION = '[0-9a-f]{12}'`).MatchString(body) {
		t.Errorf("sw.js: version not stamped:\n%s", body)
	}
	// the worker caches the shell for offline start: every file it lists must exist
	list := regexp.MustCompile(`(?s)const SHELL = \[(.*?)\];`).FindStringSubmatch(body)
	if list == nil {
		t.Fatal("sw.js: SHELL list not found")
	}
	for _, f := range regexp.MustCompile(`'([^']+)'`).FindAllStringSubmatch(list[1], -1) {
		if rec := do(h, http.MethodGet, "/"+strings.TrimPrefix(f[1], "./"), "", false); rec.Code != http.StatusOK {
			t.Errorf("sw.js caches %s: code=%d", f[1], rec.Code)
		}
	}
}

func TestServiceWorkerVersionFollowsUI(t *testing.T) {
	ui := fstest.MapFS{
		"sw.js":      {Data: []byte("const VERSION = '" + swVersionMark + "';")},
		"index.html": {Data: []byte("<title>a</title>")},
	}
	v1, err := serviceWorker(ui)
	if err != nil {
		t.Fatal(err)
	}
	again, _ := serviceWorker(ui)
	ui["index.html"] = &fstest.MapFile{Data: []byte("<title>b</title>")}
	v2, _ := serviceWorker(ui)
	if !bytes.Equal(v1, again) || bytes.Equal(v1, v2) {
		t.Errorf("version must be stable for the same UI and change with it: %s / %s / %s", v1, again, v2)
	}
}

func TestTrafficParams(t *testing.T) {
	f := &fakeCtl{st: healthy()}
	h := signedIn(t, f)
	rec := do(h, http.MethodGet, "/api/traffic", "", false)
	if rec.Code != http.StatusOK || f.trafficQ != (service.TrafficQuery{By: "app", Range: "3h"}) {
		t.Errorf("defaults: code=%d query=%+v", rec.Code, f.trafficQ)
	}
	if strings.Contains(rec.Body.String(), "<i>") {
		t.Errorf("names must be JSON-escaped: %s", rec.Body)
	}
	rec = do(h, http.MethodGet, "/api/traffic?mac=02:00:00:00:0A:01&app=89&group=2069&by=host&range=1h", "", false)
	if rec.Code != http.StatusOK || f.trafficQ != (service.TrafficQuery{MAC: "02:00:00:00:0A:01", App: 89, Group: 2069, By: "host", Range: "1h"}) {
		t.Errorf("explicit: code=%d query=%+v", rec.Code, f.trafficQ)
	}
	for path, code := range map[string]int{
		"/api/traffic?mac=evil": http.StatusBadRequest,
		"/api/traffic?app=-1":   http.StatusBadRequest,
		"/api/traffic?app=yt":   http.StatusBadRequest,
		"/api/traffic?group=0":  http.StatusBadRequest,
		"/api/traffic?group=x":  http.StatusBadRequest,
		"/api/traffic?range=2h": http.StatusBadRequest,
		"/api/traffic?range=1d": http.StatusBadGateway,
	} {
		if rec := do(h, http.MethodGet, path, "", false); rec.Code != code {
			t.Errorf("%s: code %d, want %d (%s)", path, rec.Code, code, rec.Body)
		}
	}
}

func TestRequireHost(t *testing.T) {
	tests := []struct {
		addr, host string
		want       int
	}{
		{"192.168.1.1:8091", "192.168.1.1:8091", http.StatusOK},
		{"192.168.1.1:8091", "192.168.1.1", http.StatusMisdirectedRequest},
		{"192.168.1.1:80", "192.168.1.1", http.StatusOK},
		{"192.168.1.1:8091", "evil.example:8091", http.StatusMisdirectedRequest}, // DNS rebinding
		{"192.168.1.1:8091", "127.0.0.1", http.StatusMisdirectedRequest},
	}
	for _, tt := range tests {
		t.Run(tt.addr+" "+tt.host, func(t *testing.T) {
			f := &fakeCtl{}
			h := RequireHost(signedIn(t, f), tt.addr)
			req := httptest.NewRequest(http.MethodPost, "/api/pause", strings.NewReader(`{"paused": true}`))
			req.Host = tt.host
			req.Header.Set(RequestHeader, "1")
			req.Header.Set("Sec-Fetch-Site", "same-origin")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tt.want {
				t.Fatalf("status = %d, want %d: %s", rec.Code, tt.want, rec.Body)
			}
			if paused := len(f.calls) > 0; paused != (tt.want == http.StatusOK) {
				t.Errorf("calls = %v", f.calls)
			}
		})
	}
}

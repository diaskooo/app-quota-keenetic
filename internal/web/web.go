package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/diaskooo/app-quota-keenetic/internal/router"
	"github.com/diaskooo/app-quota-keenetic/internal/service"
	"github.com/diaskooo/app-quota-keenetic/internal/store"
)

//go:embed ui
var uiFiles embed.FS

// UI returns the page's static files (index.html, app.js, style.css, fonts, icons) as served at "/".
// tools/demo uses it to build the static demo for GitHub Pages.
func UI() fs.FS {
	static, _ := fs.Sub(uiFiles, "ui")
	return static
}

// RequestHeader must be present on every state-changing request. Browsers cannot add a custom header to a
// cross-site request without a CORS preflight, which this server never approves — together with
// Sec-Fetch-Site this replaces Origin checks (the Keenetic proxy strips Origin and Referer).
const RequestHeader = "X-AQ-Request"

// Controller is what the API needs from the service.
type Controller interface {
	Status() service.Status
	Bonus(rule string, minutes int) error
	BonusMB(rule string, mb int) error
	BlockNow(rule string) error
	UnblockToday(rule string) error
	// AllowFor lifts a rule for the given minutes (extends a running allowance).
	AllowFor(rule string, minutes int) error
	ResetOverrides(rule string) error
	SetPaused(paused bool)
	Apply(ctx context.Context) error
	Uninstall(ctx context.Context) error
	Wake()
	// Login checks a Keenetic user's password (router.ErrBadCredentials when it is wrong).
	Login(ctx context.Context, login, password string) error

	Config() (*store.Config, string)
	UpdateConfig(raw []byte, ifRevision string) (string, error)
	Hosts(ctx context.Context) ([]service.HostInfo, error)
	Catalog(ctx context.Context, q string, kind router.TargetKind, limit int) ([]router.CatalogItem, error)
	History(days int) (service.History, error)
	// Journal is the log of rules and IntelliQoS schedule entries coming into force and lifted (last 7 days).
	Journal() service.Journal
	Traffic(ctx context.Context, q service.TrafficQuery) (service.Traffic, error)
	LANAddrs() ([]service.LANAddr, error)
	// EnableNTCE switches the traffic classifier and its statistics collector on.
	EnableNTCE(ctx context.Context) error
	// SetPublish publishes the page on KeenDNS (the router's reverse proxy) or removes the publication.
	SetPublish(ctx context.Context, on bool) error
	// SetRCIToken keeps the owner's RCI access token after checking it on the router; "" issues a new one
	// (router.ErrBadToken when the token is malformed or rejected).
	SetRCIToken(ctx context.Context, token string) error
}

// NewHandler returns the HTTP API and the page. Every /api/ path except login and health needs a session.
func NewHandler(c Controller, now func() time.Time) http.Handler {
	auth := newSessions(now)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/login", auth.handleLogin(c))
	mux.HandleFunc("POST /api/logout", auth.handleLogout)
	mux.HandleFunc("GET /api/session", func(w http.ResponseWriter, r *http.Request) {
		login, _ := auth.lookup(r)
		writeJSON(w, http.StatusOK, map[string]string{"login": login})
	})
	mux.HandleFunc("GET /api/status", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, c.Status())
	})
	mux.HandleFunc("GET /api/health", func(w http.ResponseWriter, r *http.Request) {
		st := c.Status()
		ok := st.LastError == "" && st.EnforceError == "" && st.NTCE.ServiceEnabled && st.ClockSynced && now().Sub(st.LastPoll) < 15*time.Minute
		code := http.StatusOK
		if !ok {
			code = http.StatusServiceUnavailable
		}
		if _, signedIn := auth.lookup(r); !signedIn {
			writeJSON(w, code, map[string]any{"ok": ok}) // the details are for signed-in users only
			return
		}
		writeJSON(w, code, map[string]any{"ok": ok, "last_poll": st.LastPoll, "last_error": st.LastError,
			"enforce_error": st.EnforceError, "warnings": st.Warnings})
	})

	ruleAction := func(do func(rule string, body []byte) error) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			body, err := io.ReadAll(io.LimitReader(r.Body, 4096))
			if err != nil {
				writeError(w, http.StatusBadRequest, "не удалось прочитать запрос")
				return
			}
			if err := do(r.PathValue("id"), body); err != nil {
				switch {
				case errors.Is(err, service.ErrUnknownRule):
					writeError(w, http.StatusNotFound, err.Error())
				case errors.Is(err, errBadRequest):
					writeError(w, http.StatusBadRequest, err.Error())
				default:
					writeError(w, http.StatusInternalServerError, err.Error())
				}
				return
			}
			applyAndRespond(w, r, c)
		}
	}
	// bonus: {"minutes": n} extends today's time limit, {"mb": n} today's traffic limit
	mux.HandleFunc("POST /api/rules/{id}/bonus", ruleAction(func(rule string, body []byte) error {
		var req struct {
			Minutes int `json:"minutes"`
			MB      int `json:"mb"`
		}
		if err := json.Unmarshal(body, &req); err != nil || (req.Minutes == 0) == (req.MB == 0) {
			return errBadRequestf(`ожидается {"minutes": n} или {"mb": n}`)
		}
		if req.MB != 0 {
			if req.MB < -102400 || req.MB > 102400 {
				return errBadRequestf("mb: целое число от -102400 до 102400, не 0")
			}
			return c.BonusMB(rule, req.MB)
		}
		if req.Minutes < -600 || req.Minutes > 600 {
			return errBadRequestf("minutes: целое число от -600 до 600, не 0")
		}
		return c.Bonus(rule, req.Minutes)
	}))
	mux.HandleFunc("POST /api/rules/{id}/block", ruleAction(func(rule string, _ []byte) error { return c.BlockNow(rule) }))
	mux.HandleFunc("POST /api/rules/{id}/unblock", ruleAction(func(rule string, _ []byte) error { return c.UnblockToday(rule) }))
	// allow: {"minutes": n} lifts the rule for n minutes from now (or extends a running allowance)
	mux.HandleFunc("POST /api/rules/{id}/allow", ruleAction(func(rule string, body []byte) error {
		var req struct {
			Minutes int `json:"minutes"`
		}
		if err := json.Unmarshal(body, &req); err != nil || req.Minutes < 1 || req.Minutes > 1440 {
			return errBadRequestf(`ожидается {"minutes": n}, n от 1 до 1440`)
		}
		return c.AllowFor(rule, req.Minutes)
	}))
	mux.HandleFunc("POST /api/rules/{id}/reset", ruleAction(func(rule string, _ []byte) error { return c.ResetOverrides(rule) }))
	mux.HandleFunc("POST /api/pause", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Paused *bool `json:"paused"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil || req.Paused == nil {
			writeError(w, http.StatusBadRequest, `ожидается {"paused": true|false}`)
			return
		}
		c.SetPaused(*req.Paused)
		applyAndRespond(w, r, c)
	})
	mux.HandleFunc("POST /api/uninstall", func(w http.ResponseWriter, r *http.Request) {
		if err := c.Uninstall(r.Context()); err != nil {
			writeError(w, http.StatusBadGateway, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, c.Status())
	})
	mux.HandleFunc("GET /api/config", func(w http.ResponseWriter, r *http.Request) {
		cfg, rev := c.Config()
		writeJSON(w, http.StatusOK, map[string]any{"revision": rev, "config": cfg})
	})
	mux.HandleFunc("PUT /api/config", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Revision string          `json:"revision"`
			Config   json.RawMessage `json:"config"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 256<<10)).Decode(&req); err != nil || len(req.Config) == 0 {
			writeError(w, http.StatusBadRequest, `ожидается {"revision": "...", "config": {...}}`)
			return
		}
		rev, err := c.UpdateConfig(req.Config, req.Revision)
		var ce *service.ConfigError
		switch {
		case errors.As(err, &ce):
			writeError(w, http.StatusBadRequest, ce.Error())
			return
		case errors.Is(err, service.ErrConflict):
			writeError(w, http.StatusConflict, err.Error())
			return
		case err != nil:
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		cfg, _ := c.Config()
		resp := map[string]any{"revision": rev, "config": cfg}
		if err := c.Apply(r.Context()); err != nil {
			resp["warning"] = "настройки сохранены, но роутер недоступен: " + err.Error()
		}
		c.Wake() // full cycle: new rules and hosts are accounted right away
		writeJSON(w, http.StatusOK, resp)
	})
	mux.HandleFunc("GET /api/hosts", func(w http.ResponseWriter, r *http.Request) {
		hosts, err := c.Hosts(r.Context())
		if err != nil {
			writeError(w, http.StatusBadGateway, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, hosts)
	})
	mux.HandleFunc("GET /api/catalog", func(w http.ResponseWriter, r *http.Request) {
		kind := router.TargetKind(r.URL.Query().Get("kind"))
		if kind != "" && kind != router.KindApplication && kind != router.KindGroup {
			writeError(w, http.StatusBadRequest, "kind: application или group")
			return
		}
		limit := 30 // applications: a search shows the best matches
		if kind == router.KindGroup || r.URL.Query().Get("q") == "" {
			limit = 200 // categories (52): all of them
		}
		items, err := c.Catalog(r.Context(), r.URL.Query().Get("q"), kind, intParam(r, "limit", limit, 1, 200))
		if err != nil {
			writeError(w, http.StatusBadGateway, err.Error())
			return
		}
		if items == nil {
			items = []router.CatalogItem{}
		}
		writeJSON(w, http.StatusOK, items)
	})
	mux.HandleFunc("GET /api/history", func(w http.ResponseWriter, r *http.Request) {
		h, err := c.History(intParam(r, "days", 30, 1, service.HistoryDays))
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, h)
	})
	mux.HandleFunc("GET /api/journal", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, c.Journal())
	})
	mux.HandleFunc("GET /api/traffic", func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Query()
		q := service.TrafficQuery{MAC: p.Get("mac"), By: orDefault(p.Get("by"), service.ByApp), Range: orDefault(p.Get("range"), "3h")}
		if q.MAC != "" && !macRe.MatchString(q.MAC) {
			writeError(w, http.StatusBadRequest, "mac: ожидается MAC-адрес вида aa:bb:cc:dd:ee:ff")
			return
		}
		if a := p.Get("app"); a != "" {
			n, err := strconv.Atoi(a)
			if err != nil || n < 0 {
				writeError(w, http.StatusBadRequest, "app: ожидается id приложения")
				return
			}
			q.App = n
		}
		if g := p.Get("group"); g != "" {
			n, err := strconv.Atoi(g)
			if err != nil || n <= 0 {
				writeError(w, http.StatusBadRequest, "group: ожидается id категории")
				return
			}
			q.Group = n
		}
		t, err := c.Traffic(r.Context(), q)
		switch {
		case errors.Is(err, service.ErrBadTrafficQuery):
			writeError(w, http.StatusBadRequest, err.Error())
		case err != nil:
			writeError(w, http.StatusBadGateway, err.Error())
		default:
			writeJSON(w, http.StatusOK, t)
		}
	})
	mux.HandleFunc("GET /api/lan-addrs", func(w http.ResponseWriter, r *http.Request) {
		addrs, err := c.LANAddrs()
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, addrs)
	})
	mux.HandleFunc("GET /api/diag", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, diagnostics())
	})

	setupRoutes(mux, c)

	mux.HandleFunc("GET /api/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "нет такого метода API")
	})
	static := UI()
	files := http.FileServerFS(static)
	sw, swErr := serviceWorker(static)
	mux.HandleFunc("GET /sw.js", func(w http.ResponseWriter, r *http.Request) {
		if swErr != nil {
			writeError(w, http.StatusInternalServerError, swErr.Error())
			return
		}
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Write(sw)
	})
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		// Unknown paths go to the page: browsers remember paths of the router's own web UI, which KeenDNS served
		// on this name before the proxy existed (/dashboard, /login, ...).
		if name := strings.TrimPrefix(r.URL.Path, "/"); name != "" {
			if _, err := fs.Stat(static, name); err != nil {
				http.Redirect(w, r, "/", http.StatusFound)
				return
			}
			if strings.HasPrefix(name, "fonts/") {
				// fonts never change under the same name: no point fetching ~60 KB again on every page load
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				if strings.HasSuffix(name, ".woff2") {
					w.Header().Set("Content-Type", "font/woff2") // not in Go's built-in MIME table
				}
			}
		}
		files.ServeHTTP(w, r)
	})
	return guard(auth.require(mux))
}

// swVersionMark in ui/sw.js is replaced with a hash of the UI files, so every build that changes the page
// changes the worker script, and the browser installs it and refreshes the offline copy.
const swVersionMark = "__AQ_VERSION__"

func serviceWorker(static fs.FS) ([]byte, error) {
	src, err := fs.ReadFile(static, "sw.js")
	if err != nil {
		return nil, fmt.Errorf("service worker: %w", err)
	}
	h := sha256.New()
	err = fs.WalkDir(static, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(static, path)
		if err != nil {
			return err
		}
		fmt.Fprintf(h, "%s\x00%d\x00", path, len(b))
		h.Write(b)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("service worker: hash UI: %w", err)
	}
	return bytes.Replace(src, []byte(swVersionMark), []byte(hex.EncodeToString(h.Sum(nil))[:12]), 1), nil
}

// applyAndRespond enforces immediately (no rrd polling) and returns the fresh status.
func applyAndRespond(w http.ResponseWriter, r *http.Request, c Controller) {
	if err := c.Apply(r.Context()); err != nil {
		// the action is stored; the next cycle applies it
		writeJSON(w, http.StatusAccepted, map[string]any{"warning": "действие сохранено, но роутер недоступен: " + err.Error(), "status": c.Status()})
		return
	}
	writeJSON(w, http.StatusOK, c.Status())
}

// intParam reads an integer query parameter clamped to [lo, hi]; def when absent or malformed.
func intParam(r *http.Request, name string, def, lo, hi int) int {
	n, err := strconv.Atoi(r.URL.Query().Get(name))
	if err != nil {
		return def
	}
	return min(max(n, lo), hi)
}

var macRe = regexp.MustCompile(`^[0-9A-Fa-f]{2}(:[0-9A-Fa-f]{2}){5}$`)

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

var errBadRequest = errors.New("bad request")

func errBadRequestf(msg string) error { return &badRequest{msg} }

type badRequest struct{ msg string }

func (e *badRequest) Error() string   { return e.msg }
func (e *badRequest) Is(t error) bool { return t == errBadRequest }

// RequireHost serves only requests addressed to addr ("ip:port", or the bare ip when the port is 80). It wraps
// the handler on the home-network address: that listener has no Keenetic login in front of it, and a site the
// victim opens could otherwise point its own name at the router's IP (DNS rebinding) and call the API as a
// same-origin page. Such requests carry the attacker's name in Host and get 421.
func RequireHost(next http.Handler, addr string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !hostMatches(r.Host, addr) {
			writeError(w, http.StatusMisdirectedRequest, "откройте страницу по адресу http://"+addr)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func hostMatches(host, addr string) bool {
	if strings.EqualFold(host, addr) {
		return true
	}
	ip, port, err := net.SplitHostPort(addr)
	return err == nil && port == "80" && strings.EqualFold(host, ip)
}

// guard applies security headers and CSRF protection.
func guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'")
		switch r.Method {
		case http.MethodGet, http.MethodHead:
		case http.MethodOptions:
			// never approve CORS preflights
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		default:
			if r.Header.Get(RequestHeader) != "1" || r.Header.Get("Sec-Fetch-Site") == "cross-site" {
				writeError(w, http.StatusForbidden, "запрос отклонён: нет заголовка "+RequestHeader+" или межсайтовый запрос")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func writeError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(true)
	enc.Encode(v)
}

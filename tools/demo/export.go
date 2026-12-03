package main

import (
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/diaskooo/app-quota-keenetic/internal/web"
)

// pages holds the browser side of the static demo: mock.js answers the page's /api/ requests from the
// snapshots written next to it.
//
//go:embed pages
var pages embed.FS

// export writes the static demo for GitHub Pages into dir: the page's own files, mock.js and data/<lang>/ with
// the answers of the demo's API in each language of the made-up names, taken through the real HTTP handler (the
// snapshots have the API's exact shape). mock.js reads the set of the page's language.
func export(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("каталог %s: %w", dir, err)
	}
	if err := copyUI(dir); err != nil {
		return err
	}
	mock, err := pages.ReadFile("pages/mock.js")
	if err != nil {
		return err
	}
	if err := writeFile(dir, "mock.js", mock); err != nil {
		return err
	}
	for _, lang := range demoLangs {
		if err := exportData(filepath.Join(dir, "data", lang), newDemo(lang)); err != nil {
			return fmt.Errorf("%s: %w", lang, err)
		}
	}
	return nil
}

// exportData writes the API snapshots of one demo into dir.
func exportData(dir string, d *demo) error {
	c := &client{h: web.NewHandler(d, time.Now)}
	if err := c.login(); err != nil {
		return err
	}
	snap := func(path, name string) error {
		raw, err := c.get(path)
		if err != nil {
			return err
		}
		return writeFile(dir, name+".json", raw)
	}
	for _, name := range []string{"status", "config", "hosts", "journal", "lan-addrs", "diag", "system", "update"} {
		if err := snap("/api/"+name, name); err != nil {
			return err
		}
	}
	// the page asks for 7…90 days: mock.js cuts the last N days out of the longest history
	if err := snap("/api/history?days=90", "history"); err != nil {
		return err
	}
	// the catalog is searched by name in the browser (mock.js does what demo.Catalog does)
	raw, err := json.Marshal(allCatalog())
	if err != nil {
		return err
	}
	if err := writeFile(dir, "catalog.json", raw); err != nil {
		return err
	}
	// traffic: every view and range, without a filter and with one filter (device, application, category);
	// mock.js drops the rest of a combined filter
	var filters []url.Values
	filters = append(filters, url.Values{})
	for _, mac := range []string{tablet, phone, laptop, tv, guest} {
		filters = append(filters, url.Values{"mac": {mac}})
	}
	for _, a := range apps {
		filters = append(filters, url.Values{"app": {strconv.Itoa(a.t.ID)}})
	}
	for _, g := range groups {
		filters = append(filters, url.Values{"group": {strconv.Itoa(g.ID)}})
	}
	for _, by := range []string{"app", "group", "host"} {
		for _, rng := range []string{"3m", "1h", "3h", "1d"} {
			for _, f := range filters {
				if by == "group" && f.Has("app") {
					continue // the page sends no application filter in the category view
				}
				q := url.Values{"by": {by}, "range": {rng}}
				for k, v := range f {
					q[k] = v
				}
				if err := snap("/api/traffic?"+q.Encode(), "traffic/"+trafficKey(q)); err != nil {
					return err
				}
			}
		}
	}
	meta, _ := json.Marshal(map[string]any{"built_at": time.Now().UnixMilli()})
	return writeFile(dir, "meta.json", meta)
}

// trafficKey names a traffic snapshot; mock.js builds the same name from the page's query.
func trafficKey(q url.Values) string {
	key := q.Get("by") + "_" + q.Get("range")
	if v := q.Get("mac"); v != "" {
		key += "_m" + strings.ReplaceAll(v, ":", "")
	}
	if v := q.Get("app"); v != "" {
		key += "_a" + v
	}
	if v := q.Get("group"); v != "" {
		key += "_g" + v
	}
	return key
}

// copyUI copies the page's files; index.html loads mock.js before app.js. The service worker is left out:
// mock.js does not register it (a cached copy would outlive a new deploy).
func copyUI(dir string) error {
	ui := web.UI()
	return fs.WalkDir(ui, ".", func(path string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() || path == "sw.js" {
			return err
		}
		raw, err := fs.ReadFile(ui, path)
		if err != nil {
			return err
		}
		if path == "index.html" {
			const app = `<script src="app.js"></script>`
			if !bytes.Contains(raw, []byte(app)) {
				return fmt.Errorf("index.html: нет %s", app)
			}
			raw = bytes.Replace(raw, []byte(app), []byte(`<script src="mock.js"></script>`+"\n"+app), 1)
		}
		return writeFile(dir, path, raw)
	})
}

func writeFile(dir, name string, raw []byte) error {
	p := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return os.WriteFile(p, raw, 0o644)
}

// client calls the demo's HTTP handler in-process, signed in.
type client struct {
	h       http.Handler
	cookies []*http.Cookie
}

func (c *client) login() error {
	req := httptest.NewRequest(http.MethodPost, "/api/login", strings.NewReader(`{"login":"demo","password":"demo"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(web.RequestHeader, "1")
	rec := httptest.NewRecorder()
	c.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		return fmt.Errorf("вход в демо: %d %s", rec.Code, rec.Body)
	}
	c.cookies = rec.Result().Cookies()
	return nil
}

func (c *client) get(path string) ([]byte, error) {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	for _, ck := range c.cookies {
		req.AddCookie(ck)
	}
	rec := httptest.NewRecorder()
	c.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		return nil, fmt.Errorf("GET %s: %d %s", path, rec.Code, rec.Body)
	}
	return rec.Body.Bytes(), nil
}

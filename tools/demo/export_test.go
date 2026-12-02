package main

import (
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExport(t *testing.T) {
	dir := t.TempDir()
	if err := export(dir, newDemo()); err != nil {
		t.Fatalf("export: %v", err)
	}
	read := func(name string) []byte {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}

	index := string(read("index.html"))
	if i, j := strings.Index(index, `src="mock.js"`), strings.Index(index, `src="app.js"`); i < 0 || j < i {
		t.Errorf("index.html must load mock.js before app.js")
	}
	read("mock.js")
	read("fonts/roboto-latin-400-normal.woff2")
	if _, err := os.Stat(filepath.Join(dir, "sw.js")); !os.IsNotExist(err) {
		t.Errorf("sw.js exported: a cached page would outlive the next deploy")
	}

	var st struct {
		Today string            `json:"today"`
		Rules []json.RawMessage `json:"rules"`
	}
	if err := json.Unmarshal(read("data/status.json"), &st); err != nil || st.Today == "" || len(st.Rules) == 0 {
		t.Errorf("status snapshot: %v, today %q, %d rules", err, st.Today, len(st.Rules))
	}
	var meta struct {
		BuiltAt int64 `json:"built_at"`
	}
	if err := json.Unmarshal(read("data/meta.json"), &meta); err != nil || meta.BuiltAt == 0 {
		t.Errorf("meta: %v %+v", err, meta)
	}
	for _, name := range []string{"config", "hosts", "history", "journal", "catalog", "lan-addrs", "diag", "system", "update"} {
		if !json.Valid(read("data/" + name + ".json")) {
			t.Errorf("data/%s.json is not JSON", name)
		}
	}
	// the names mock.js builds for the page's queries
	for _, q := range []url.Values{
		{"by": {"app"}, "range": {"3m"}},
		{"by": {"host"}, "range": {"1d"}, "mac": {tablet}},
		{"by": {"group"}, "range": {"1h"}, "group": {"2050"}},
		{"by": {"app"}, "range": {"3h"}, "app": {"28"}},
	} {
		if !json.Valid(read("data/traffic/" + trafficKey(q) + ".json")) {
			t.Errorf("traffic %v: not JSON", q)
		}
	}
	if got := trafficKey(url.Values{"by": {"app"}, "range": {"1h"}, "mac": {tablet}}); got != "app_1h_m020000000a01" {
		t.Errorf("trafficKey = %q (mock.js builds app_1h_m020000000a01)", got)
	}
}

package router

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestParseProxies(t *testing.T) {
	lines := []string{
		"ip http proxy appquota",
		"    upstream http 127.0.0.1 8091",
		"    domain ndns",
		"    ssl redirect",
		"    security-level public",
		"!",
		"ip http proxy nas",
		"    upstream http 192.168.1.10 5000",
		"    domain ndns",
		"    auth",
		"    security-level private",
		"!",
		"ip http webdav",
		"    security-level public",
	}
	got := ParseProxies(lines)
	want := map[string]Proxy{
		"appquota": {Proto: "http", Host: "127.0.0.1", Port: 8091, NDNS: true, Security: "public"},
		"nas":      {Proto: "http", Host: "192.168.1.10", Port: 5000, NDNS: true, Auth: true, Security: "private"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d proxies, want %d: %+v", len(got), len(want), got)
	}
	for name, w := range want {
		if got[name] != w {
			t.Errorf("%s = %+v, want %+v", name, got[name], w)
		}
	}
}

func TestStatsDisabled(t *testing.T) {
	tests := []struct {
		name  string
		lines []string
		want  bool
	}{
		{"enabled", []string{"ntce", "    qos category streaming priority 3", "!"}, false},
		{"single line", []string{"ntce stats disable"}, true},
		{"ntce block", []string{"ntce", "    stats disable", "!"}, true},
		{"other block", []string{"interface Home", "    stats disable", "!"}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := statsDisabled(tc.lines); got != tc.want {
				t.Errorf("statsDisabled = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSetProxySendsJSONFormAndSaves(t *testing.T) {
	var got []map[string]any
	srv := fixtureServer(t, func(cmd map[string]any) json.RawMessage {
		got = append(got, cmd)
		return json.RawMessage(`{}`)
	})
	p := &Proxy{Proto: "http", Host: "127.0.0.1", Port: 8091, NDNS: true, Security: "public"}
	if err := NewRCI(srv.URL).SetProxy(context.Background(), "appquota", p); err != nil {
		t.Fatalf("SetProxy: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d commands, want proxy + save", len(got))
	}
	raw, _ := json.Marshal(got[0])
	for _, want := range []string{`"name":"appquota"`, `"upstream":{"port":"8091","proto":"http","upstream":"127.0.0.1"}`,
		`"domain":{"ndns":true}`, `"auth":{"no":true}`, `"security-level":{"public":true}`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("proxy command %s lacks %s", raw, want)
		}
	}
	if p, _ := path(got[1]); p != "system.configuration.save" {
		t.Errorf("second command = %s, want system.configuration.save", p)
	}
}

func TestSetProxyRemoveAndRouterError(t *testing.T) {
	srv := fixtureServer(t, func(cmd map[string]any) json.RawMessage {
		if p, _ := path(cmd); p == "system.configuration.save" {
			return json.RawMessage(`{}`)
		}
		raw, _ := json.Marshal(cmd)
		if !strings.Contains(string(raw), `"no":true`) {
			t.Errorf("remove command %s lacks \"no\": true", raw)
		}
		return json.RawMessage(`{"ip":{"http":{"proxy":{"status":[{"status":"error","code":"1","ident":"Http::Manager","message":"no such proxy"}]}}}}`)
	})
	err := NewRCI(srv.URL).SetProxy(context.Background(), "appquota", nil)
	if err == nil || !strings.Contains(err.Error(), "no such proxy") {
		t.Fatalf("SetProxy(nil) error = %v, want the router's message", err)
	}
}

func TestParseKeenDNSWithoutName(t *testing.T) {
	for _, raw := range []string{`{"show":{"ndns":{"name":"","domain":""}}}`, `{"show":{"ndns":{"status":[{"status":"error"}]}}}`} {
		if got := parseKeenDNS(json.RawMessage(raw)); got != "" {
			t.Errorf("parseKeenDNS(%s) = %q, want empty", raw, got)
		}
	}
}

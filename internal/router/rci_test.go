package router

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// loadAnswers reads a fixture file (a JSON array of RCI answers).
func loadAnswers(t *testing.T, name string) []json.RawMessage {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "testdata", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	var out []json.RawMessage
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode fixture %s: %v", name, err)
	}
	return out
}

// fixtureServer answers each command of an RCI batch from fixtures, keyed by the command path.
func fixtureServer(t *testing.T, answer func(cmd map[string]any) json.RawMessage) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		var cmds []map[string]any
		if err := json.NewDecoder(r.Body).Decode(&cmds); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		out := make([]json.RawMessage, len(cmds))
		for i, c := range cmds {
			out[i] = answer(c)
		}
		json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// path returns "show.ntce.rrd"-like dotted path of a single-key nested command.
func path(cmd map[string]any) (string, map[string]any) {
	var parts []string
	node := cmd
	for len(node) == 1 {
		var k string
		var v any
		for k, v = range node {
		}
		next, ok := v.(map[string]any)
		parts = append(parts, k)
		if !ok {
			break
		}
		node = next
		if len(next) != 1 {
			break
		}
	}
	return strings.Join(parts, "."), node
}

func stateAnswers(t *testing.T) func(map[string]any) json.RawMessage {
	files := map[string]string{
		"show.system":         "rci_show_system.json",
		"show.ntp.status":     "rci_show_ntp_status.json",
		"show.clock.date":     "rci_show_clock_date.json",
		"show.ntce.status":    "rci_show_ntce_status.json",
		"show.ntce.hosts":     "rci_show_ntce_hosts.json",
		"show.running-config": "rci_show_running_config_min.json",
		"show.ndns":           "rci_show_ndns.json",
	}
	cache := map[string]json.RawMessage{}
	for p, f := range files {
		cache[p] = loadAnswers(t, f)[0]
	}
	return func(cmd map[string]any) json.RawMessage {
		p, _ := path(cmd)
		if a, ok := cache[p]; ok {
			return a
		}
		t.Errorf("unexpected command %s", p)
		return json.RawMessage(`{}`)
	}
}

func TestParseZone(t *testing.T) {
	tests := []struct {
		name, raw string
		wantNil   bool
		wantOff   int
	}{
		{"zone database", `{"show":{"clock":{"date":{"tz":[{"locality":"Asia/Almaty","stdoffset":18000}]}}}}`, false, 5 * 3600},
		{"unknown locality: standard offset", `{"show":{"clock":{"date":{"tz":[{"locality":"Nowhere","stdoffset":-7200}]}}}}`, false, -2 * 3600},
		// no zone in the answer: unknown, not UTC (the service keeps the zone it has)
		{"no zone", `{"show":{"clock":{"date":{}}}}`, true, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			loc, err := parseZone(json.RawMessage(tt.raw))
			if err != nil {
				t.Fatal(err)
			}
			if tt.wantNil {
				if loc != nil {
					t.Errorf("zone = %v, want nil", loc)
				}
				return
			}
			if loc == nil {
				t.Fatal("zone = nil")
			}
			if _, off := time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC).In(loc).Zone(); off != tt.wantOff {
				t.Errorf("offset = %d, want %d", off, tt.wantOff)
			}
		})
	}
}

func TestRCIState(t *testing.T) {
	srv := fixtureServer(t, stateAnswers(t))
	st, err := NewRCI(srv.URL).State(context.Background())
	if err != nil {
		t.Fatalf("State: %v", err)
	}
	if st.Uptime != 5362 {
		t.Errorf("Uptime = %v, want 5362", st.Uptime)
	}
	if !st.Synced {
		t.Error("Synced = false, want true")
	}
	if _, off := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC).In(st.Zone).Zone(); off != 5*3600 {
		t.Errorf("zone offset = %d, want +5h", off)
	}
	if !st.NTCE.ServiceEnabled {
		t.Error("NTCE.ServiceEnabled = false, want true")
	}
	if !st.NTCE.StatsEnabled {
		t.Error("NTCE.StatsEnabled = false, want true (no \"ntce stats disable\" in running-config)")
	}
	if st.KeenDNS != "example.keenetic.name" {
		t.Errorf("KeenDNS = %q, want example.keenetic.name", st.KeenDNS)
	}
	if st.NTCE.DatabaseHosts != 8 {
		t.Errorf("NTCE.DatabaseHosts = %d, want 8", st.NTCE.DatabaseHosts)
	}
	tablet := st.Present["02:00:00:00:0a:01"]
	if !tablet[Target{KindApplication, 28}] {
		t.Error("tablet: YouTube (application 28) not present")
	}
	if !tablet[Target{KindGroup, 2056}] {
		t.Error("tablet: Streaming group 2056 not derived from its applications")
	}
	if tablet[Target{KindApplication, 223}] {
		t.Error("tablet: application 223 must not be present")
	}
}

func TestRCIStateServiceDisabled(t *testing.T) {
	base := stateAnswers(t)
	srv := fixtureServer(t, func(cmd map[string]any) json.RawMessage {
		if p, _ := path(cmd); p == "show.running-config" {
			return json.RawMessage(`{"show":{"running-config":{"message":["service dhcp","service ssh"]}}}`)
		}
		return base(cmd)
	})
	st, err := NewRCI(srv.URL).State(context.Background())
	if err != nil {
		t.Fatalf("State: %v", err)
	}
	if st.NTCE.ServiceEnabled {
		t.Error("ServiceEnabled = true without \"service ntce\" line")
	}
}

func TestRCISeries(t *testing.T) {
	// Fixture order: applications 28, 223, 771, 1020, 2087, 2092, then group 2056 (detail 1, tablet).
	rrd := loadAnswers(t, "rci_show_ntce_rrd_detail1.json")
	byKey := map[string]json.RawMessage{
		"application/28": rrd[0], "application/223": rrd[1], "group/2056": rrd[6],
	}
	var gotArgs []map[string]any
	srv := fixtureServer(t, func(cmd map[string]any) json.RawMessage {
		p, args := path(cmd)
		if p != "show.ntce.rrd" {
			t.Errorf("unexpected command %s", p)
		}
		gotArgs = append(gotArgs, args)
		key := ""
		if args["application"] == true {
			key = "application/" + jsonNum(args["application-id"])
		} else if args["group"] == true {
			key = "group/" + jsonNum(args["group-id"])
		}
		if a, ok := byKey[key]; ok {
			return a
		}
		return json.RawMessage(`{"show":{"ntce":{"rrd":{"status":[{"status":"error","code":"7471107","ident":"Command::Root","message":"no input"}]}}}}`)
	})
	mac := "02:00:00:00:0a:01"
	qs := []Query{
		{MAC: mac, Target: Target{KindApplication, 28}, Detail: 1},
		{MAC: mac, Target: Target{KindApplication, 223}, Detail: 1},
		{MAC: mac, Target: Target{KindGroup, 2056}, Detail: 1},
		{MAC: mac, Target: Target{KindApplication, 5}, Detail: 1},
	}
	got, err := NewRCI(srv.URL).Series(context.Background(), qs)
	if err != nil {
		t.Fatalf("Series: %v", err)
	}
	if len(got) != 4 {
		t.Fatalf("len = %d, want 4", len(got))
	}
	// request shape
	if a := gotArgs[0]; a["mac"] != mac || a["attrib"] != "sumbytes" || jsonNum(a["detail"]) != "1" || jsonNum(a["application-id"]) != "28" {
		t.Errorf("request args = %v", a)
	}
	if a := gotArgs[2]; a["group"] != true || jsonNum(a["group-id"]) != "2056" {
		t.Errorf("group request args = %v", a)
	}
	// YouTube: 64 points, newest first, parsed numbers
	if s := got[0]; s.Err != nil || s.Missing || len(s.Points) != 64 {
		t.Fatalf("app 28: err=%v missing=%v points=%d", s.Err, s.Missing, len(s.Points))
	}
	if p := got[0].Points[0]; p.Uptime != 5314.5 || p.Bytes != 3418212 {
		t.Errorf("app 28 first point = %+v", p)
	}
	if got[0].Points[0].Uptime <= got[0].Points[1].Uptime {
		t.Error("points must be newest first")
	}
	// "ID 223 not found" -> Missing, not an error
	if s := got[1]; !s.Missing || s.Err != nil {
		t.Errorf("app 223: missing=%v err=%v, want missing", s.Missing, s.Err)
	}
	if s := got[2]; s.Err != nil || len(s.Points) != 64 {
		t.Errorf("group 2056: err=%v points=%d", s.Err, len(s.Points))
	}
	// Command::Root error -> per-query error, batch still succeeds
	if s := got[3]; s.Err == nil || s.Missing {
		t.Errorf("app 5: err=%v missing=%v, want error", s.Err, s.Missing)
	}
}

func TestRCIHostSeries(t *testing.T) {
	const phone, unregistered = "02:00:00:00:0a:03", "02:00:00:00:00:01"
	answers := map[string]json.RawMessage{
		phone + "/1":        loadAnswers(t, "rci_show_ip_hotspot_chart_detail1.json")[0],
		phone + "/3":        loadAnswers(t, "rci_show_ip_hotspot_chart_detail3.json")[0],
		unregistered + "/1": loadAnswers(t, "rci_show_ip_hotspot_chart_absent.json")[0],
	}
	var gotArgs []map[string]any
	srv := fixtureServer(t, func(cmd map[string]any) json.RawMessage {
		p, args := path(cmd)
		if p != "show.ip.hotspot.chart" {
			t.Errorf("unexpected command %s", p)
		}
		gotArgs = append(gotArgs, args)
		if a, ok := answers[fmt.Sprint(args["items"])+"/"+jsonNum(args["detail"])]; ok {
			return a
		}
		return json.RawMessage(`{"show":{"ip":{"hotspot":{"chart":{"status":[{"status":"error","ident":"Command::Root","message":"no input"}]}}}}}`)
	})
	host := Target{Kind: KindHost}
	qs := []Query{
		{MAC: phone, Target: host, Detail: 1},
		{MAC: phone, Target: host, Detail: 3},
		{MAC: unregistered, Target: host, Detail: 1},
		{MAC: phone, Target: host, Detail: 2},
	}
	got, err := NewRCI(srv.URL).Series(context.Background(), qs)
	if err != nil {
		t.Fatalf("Series: %v", err)
	}
	// one command per host, total of both directions
	if len(gotArgs) != 4 {
		t.Fatalf("commands = %d, want 4", len(gotArgs))
	}
	if a := gotArgs[0]; a["items"] != phone || a["attributes"] != "sumbytes" || jsonNum(a["detail"]) != "1" {
		t.Errorf("request args = %v", a)
	}
	if s := got[0]; s.Err != nil || s.Missing || len(s.Points) != 64 {
		t.Fatalf("detail 1: err=%v missing=%v points=%d", s.Err, s.Missing, len(s.Points))
	}
	if p := got[0].Points[0]; p.Uptime != 74313 || p.Bytes != 86392 {
		t.Errorf("detail 1 first point = %+v", p)
	}
	if got[0].Points[0].Uptime-got[0].Points[1].Uptime != StepSeconds(1) {
		t.Errorf("detail 1 step = %v", got[0].Points[0].Uptime-got[0].Points[1].Uptime)
	}
	if s := got[1]; s.Err != nil || len(s.Points) != 64 || s.Points[0].Uptime-s.Points[1].Uptime != StepSeconds(3) {
		t.Errorf("detail 3: err=%v points=%d", s.Err, len(s.Points))
	}
	// an unregistered host has no chart of its own: Missing, not an error
	if s := got[2]; !s.Missing || s.Err != nil {
		t.Errorf("unregistered: missing=%v err=%v, want missing", s.Missing, s.Err)
	}
	if s := got[3]; s.Err == nil || s.Missing {
		t.Errorf("command error: err=%v missing=%v, want error", s.Err, s.Missing)
	}
}

// The bucket widths are those of the real answers: NTCE rrd of an application at every detail.
func TestStepSecondsMatchesFixtures(t *testing.T) {
	q := Query{MAC: "02:00:00:00:0a:01", Target: Target{Kind: KindApplication, ID: 28}}
	for d, want := range []float64{3, 60, 180, 1440} {
		if got := StepSeconds(d); got != want {
			t.Errorf("StepSeconds(%d) = %v, want %v", d, got, want)
		}
		q.Detail = d
		s := parseSeries(q, loadAnswers(t, fmt.Sprintf("rci_show_ntce_rrd_detail%d.json", d))[0])
		if s.Err != nil || len(s.Points) < 2 {
			t.Fatalf("detail %d fixture: %+v", d, s)
		}
		for i := 1; i < len(s.Points); i++ {
			if step := s.Points[i-1].Uptime - s.Points[i].Uptime; step != want {
				t.Fatalf("detail %d fixture: step %v between points %d and %d, want %v", d, step, i-1, i, want)
			}
		}
	}
}

func TestRCIAbsentFixtureIsMissing(t *testing.T) {
	ans := loadAnswers(t, "rci_show_ntce_rrd_absent.json")
	s := parseSeries(Query{MAC: "x", Target: Target{KindApplication, 999999}, Detail: 1}, ans[0])
	if !s.Missing || s.Err != nil {
		t.Errorf("missing=%v err=%v, want missing", s.Missing, s.Err)
	}
	absent := json.RawMessage(`{"show":{"ntce":{"rrd":{"status":[{"status":"error","ident":"Ntce::Database","message":"application data is absent for host \"x\"."}]}}}}`)
	if s := parseSeries(Query{}, absent); !s.Missing {
		t.Error("\"data is absent\" must be Missing")
	}
}

func TestRCIErrors(t *testing.T) {
	t.Run("http status", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "nope", http.StatusUnauthorized)
		}))
		defer srv.Close()
		if _, err := NewRCI(srv.URL).State(context.Background()); err == nil || !strings.Contains(err.Error(), "401") {
			t.Errorf("err = %v, want HTTP 401", err)
		}
	})
	t.Run("answer count mismatch", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(`[{}]`))
		}))
		defer srv.Close()
		if _, err := NewRCI(srv.URL).State(context.Background()); err == nil || !strings.Contains(err.Error(), "answers") {
			t.Errorf("err = %v, want count mismatch", err)
		}
	})
	t.Run("context timeout", func(t *testing.T) {
		block := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-block }))
		defer srv.Close()
		defer close(block)
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		_, err := NewRCI(srv.URL).State(ctx)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("err = %v, want deadline exceeded", err)
		}
	})
	t.Run("empty series batch makes no request", func(t *testing.T) {
		got, err := NewRCI("http://127.0.0.1:1/").Series(context.Background(), nil)
		if err != nil || got != nil {
			t.Errorf("got %v, %v", got, err)
		}
	})
}

func jsonNum(v any) string {
	switch n := v.(type) {
	case float64:
		b, _ := json.Marshal(n)
		return string(b)
	case json.Number:
		return n.String()
	}
	return ""
}

// TestRCIUserTags: the tags come from "show rc user"; firmware that does not know it is asked for running-config.
func TestRCIUserTags(t *testing.T) {
	const rcUsers = `{"show":{"rc":{"user":{"admin":{"tag":["cli","http","opt"]},"kid":{"tag":"vpn"},"guest":{}}}}}`
	const rcError = `{"show":{"rc":{"status":[{"status":"error","code":"1179781","ident":"Core::Configurator","message":"not found: \"show/rc/user\""}]}}}`
	const running = `{"show":{"running-config":{"message":["user admin","    tag cli","    tag http","!"]}}}`
	tests := []struct {
		name, rc, login string
		want            []string
		wantCmds        []string
	}{
		{"rc user", rcUsers, "admin", []string{"cli", "http", "opt"}, []string{"show.rc.user"}},
		{"single tag as a string", rcUsers, "kid", []string{"vpn"}, []string{"show.rc.user"}},
		{"user without tags", rcUsers, "guest", []string{}, []string{"show.rc.user"}},
		{"unknown user", rcUsers, "nobody", nil, []string{"show.rc.user"}},
		{"no show rc: running-config", rcError, "admin", []string{"cli", "http"}, []string{"show.rc.user", "show.running-config"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var mu sync.Mutex
			var cmds []string
			srv := fixtureServer(t, func(cmd map[string]any) json.RawMessage {
				p, _ := path(cmd)
				mu.Lock()
				cmds = append(cmds, p)
				mu.Unlock()
				switch p {
				case "show.rc.user":
					return json.RawMessage(tt.rc)
				case "show.running-config":
					return json.RawMessage(running)
				}
				t.Errorf("unexpected command %s", p)
				return json.RawMessage(`{}`)
			})
			got, err := NewRCI(srv.URL).UserTags(context.Background(), tt.login)
			if err != nil {
				t.Fatalf("UserTags: %v", err)
			}
			if !slices.Equal(got, tt.want) || (got == nil) != (tt.want == nil) {
				t.Errorf("UserTags(%q) = %#v, want %#v", tt.login, got, tt.want)
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(cmds, tt.wantCmds) {
				t.Errorf("commands = %q, want %q", cmds, tt.wantCmds)
			}
		})
	}
}

func TestUserTags(t *testing.T) {
	lines := []string{
		"! $$$ Model: Keenetic",
		"user admin",
		"    password md5 0123456789abcdef0123456789abcdef",
		"    tag cli",
		"    tag http",
		"!",
		"user kid",
		"    tag vpn",
		"user admin2",
		"    tag http",
		"ip http port 80",
	}
	tests := []struct {
		login string
		want  []string
	}{
		{"admin", []string{"cli", "http"}},
		{"kid", []string{"vpn"}},
		{"admin2", []string{"http"}},
		{"adm", nil}, // no prefix matches
		{"nobody", nil},
	}
	for _, tt := range tests {
		if got := userTags(lines, tt.login); !slices.Equal(got, tt.want) {
			t.Errorf("userTags(%q) = %q, want %q", tt.login, got, tt.want)
		}
	}
}

package router

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
)

var sampleConfig = []string{
	"system",
	"    hostname Keenetic",
	"!",
	"ntce",
	"    qos category calling priority 1",
	"    filter profile ntce-profile0 description tiktok",
	"    filter profile ntce-profile0 type deny",
	"    filter profile ntce-profile0 enable",
	"    filter profile ntce-profile0 application tiktok-tv",
	"    filter profile ntce-profile0 application tiktok",
	"    filter profile aq_020000000a01 description \"appquota: base=ntce-profile0\"",
	"    filter profile aq_020000000a01 type deny",
	"    filter profile aq_020000000a01 enable",
	"    filter profile aq_020000000a01 group streaming",
	"    filter assign host 02:00:00:00:0A:02 ntce-profile0",
	"    filter assign host 02:00:00:00:0a:01 ntce-profile0",
	"    filter assign host 02:00:00:00:0a:01 aq_020000000a01",
	"    filter assign interface Home ntce-profile0",
	"!",
	"interface Home",
	"    filter profile bogus application nope",
	"!",
	"service ntce",
}

func TestParseFilter(t *testing.T) {
	fc := ParseFilter(sampleConfig)
	p := fc.Profiles["ntce-profile0"]
	if p == nil || p.Type != "deny" || !p.Enabled || p.Description != "tiktok" || !reflect.DeepEqual(p.Applications, []string{"tiktok", "tiktok-tv"}) {
		t.Errorf("ntce-profile0 = %+v", p)
	}
	aq := fc.Profiles["aq_020000000a01"]
	if aq == nil || aq.Description != "appquota: base=ntce-profile0" || !reflect.DeepEqual(aq.Groups, []string{"streaming"}) {
		t.Errorf("aq profile = %+v", aq)
	}
	if !fc.HasHostProfile("02:00:00:00:0A:02", "ntce-profile0") {
		t.Errorf("host profile (case-insensitive MAC) missing: %v", fc.Hosts)
	}
	// a host may have several profiles (as seen on the router)
	if got := fc.Hosts["02:00:00:00:0a:01"]; !reflect.DeepEqual(got, []string{"ntce-profile0", "aq_020000000a01"}) {
		t.Errorf("tablet profiles = %v", got)
	}
	if fc.Interfaces["Home"] != "ntce-profile0" {
		t.Errorf("interfaces = %v", fc.Interfaces)
	}
	if fc.Profiles["bogus"] != nil {
		t.Error("lines outside the ntce block must be ignored")
	}
}

func TestFieldsAndQuote(t *testing.T) {
	got := fields(`filter profile x description "a \"b\" c"`)
	want := []string{"filter", "profile", "x", "description", `a "b" c`}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("fields = %q", got)
	}
	if q := Quote(`a "b"`); q != `"a \"b\""` {
		t.Errorf("Quote = %s", q)
	}
	if got := fields(`description ""`); !reflect.DeepEqual(got, []string{"description", ""}) {
		t.Errorf("empty quoted field = %q", got)
	}
}

func TestStateParsesFilterFromRunningConfig(t *testing.T) {
	base := stateAnswers(t)
	srv := fixtureServer(t, func(cmd map[string]any) json.RawMessage {
		if p, _ := path(cmd); p == "show.running-config" {
			b, _ := json.Marshal(map[string]any{"show": map[string]any{"running-config": map[string]any{"message": sampleConfig}}})
			return b
		}
		return base(cmd)
	})
	st, err := NewRCI(srv.URL).State(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !st.NTCE.ServiceEnabled || !st.Filter.HasHostProfile("02:00:00:00:0a:01", "aq_020000000a01") {
		t.Errorf("state filter = %+v", st.Filter)
	}
}

func TestExecParsesStatuses(t *testing.T) {
	srv := fixtureServer(t, func(cmd map[string]any) json.RawMessage {
		switch cmd["parse"] {
		case "ntce filter profile x application youtube":
			return json.RawMessage(`{"parse":{"prompt":"(config)","status":[{"status":"message","code":"1","ident":"Ntce::Profiles","message":"\"x\": added application \"youtube\"."}]}}`)
		default:
			return json.RawMessage(`{"parse":{"prompt":"(config)","status":[{"status":"error","code":"2","ident":"Command::Base","message":"argument parse error."}]}}`)
		}
	})
	res, err := NewRCI(srv.URL).Exec(context.Background(), []string{"ntce filter profile x application youtube", "bogus"})
	if err != nil {
		t.Fatal(err)
	}
	if res[0].Err != nil || len(res[0].Messages) != 1 {
		t.Errorf("ok command: %+v", res[0])
	}
	if res[1].Err == nil {
		t.Error("error status not reported")
	}
}

func TestFakeAssignSemantics(t *testing.T) {
	// mirrors the router (verified on 5.2): assign adds, "no … MAC PROFILE" removes one, "no … MAC" removes all
	fc := FilterConfig{Profiles: map[string]*Profile{"a": {Name: "a"}, "b": {Name: "b"}}, Hosts: map[string][]string{}, Interfaces: map[string]string{}}
	for _, c := range []string{"ntce filter assign host m1 a", "ntce filter assign host m1 b", "ntce filter assign host m1 b"} {
		if err := ApplyFilterCommand(&fc, c); err != nil {
			t.Fatal(err)
		}
	}
	if !reflect.DeepEqual(fc.Hosts["m1"], []string{"a", "b"}) {
		t.Fatalf("after assigns: %v", fc.Hosts["m1"])
	}
	ApplyFilterCommand(&fc, "no ntce filter assign host m1 b")
	if !reflect.DeepEqual(fc.Hosts["m1"], []string{"a"}) {
		t.Fatalf("after removing one: %v", fc.Hosts["m1"])
	}
	ApplyFilterCommand(&fc, "ntce filter assign host m1 b")
	ApplyFilterCommand(&fc, "no ntce filter assign host m1")
	if _, ok := fc.Hosts["m1"]; ok {
		t.Fatalf("after removing all: %v", fc.Hosts["m1"])
	}
}

func TestFakeAppliesFilterCommands(t *testing.T) {
	f := NewFake()
	cmds := []string{
		`ntce filter profile aq_1 description "appquota: base="`,
		"ntce filter profile aq_1 type deny",
		"ntce filter profile aq_1 application youtube",
		"ntce filter profile aq_1 enable",
		"ntce filter assign host 02:00:00:00:0A:E1 aq_1",
		"no ntce filter profile aq_1 application youtube",
		"system configuration save",
	}
	res, _ := f.Exec(context.Background(), cmds)
	for _, r := range res {
		if r.Err != nil {
			t.Fatalf("%s: %v", r.Cmd, r.Err)
		}
	}
	st, _ := f.State(context.Background())
	p := st.Filter.Profiles["aq_1"]
	if p == nil || !p.Enabled || p.Type != "deny" || len(p.Applications) != 0 || !st.Filter.HasHostProfile("02:00:00:00:0a:e1", "aq_1") || f.Saves != 1 {
		t.Errorf("fake state = %+v hosts=%v saves=%d", p, st.Filter.Hosts, f.Saves)
	}
	f.Exec(context.Background(), []string{"no ntce filter profile aq_1"})
	st, _ = f.State(context.Background())
	if len(st.Filter.Profiles) != 0 || len(st.Filter.Hosts) != 0 {
		t.Error("profile removal must also drop its assignments")
	}
}

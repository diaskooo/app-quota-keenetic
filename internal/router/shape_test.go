package router

import (
	"reflect"
	"testing"
)

func TestParseShapes(t *testing.T) {
	lines := []string{
		"ip traffic-shape unknown-host rate 2048",
		"ip traffic-shape host 02:00:00:00:0A:01 rate 1024",
		"ip traffic-shape host 02:00:00:00:0a:02 rate 2048 asymmetric 512",
		"ip traffic-shape host 02:00:00:00:0a:03 rate 512 asymmetric 512 schedule \"night\"",
		"ip traffic-shape host 02:00:00:00:0a:04 rate fast",
		"interface Home",
		"    traffic-shape rate 10000",
		" ip traffic-shape host 02:00:00:00:0a:05 rate 64", // indented: not a top-level command
	}
	want := map[string]Shape{
		"02:00:00:00:0a:01": {Rate: 1024},
		"02:00:00:00:0a:02": {Rate: 2048, Upstream: 512},
		"02:00:00:00:0a:03": {Rate: 512, Schedule: "night"},
	}
	if got := ParseShapes(lines); !reflect.DeepEqual(got, want) {
		t.Errorf("ParseShapes = %+v, want %+v", got, want)
	}
}

func TestShapeCommandRoundTrip(t *testing.T) {
	tests := []struct {
		s    Shape
		want string
	}{
		{Shape{Rate: 1024}, "ip traffic-shape host 02:00:00:00:0a:01 rate 1024"},
		{Shape{Rate: 1024, Upstream: 1024}, "ip traffic-shape host 02:00:00:00:0a:01 rate 1024"},
		{Shape{Rate: 2048, Upstream: 512}, "ip traffic-shape host 02:00:00:00:0a:01 rate 2048 asymmetric 512"},
		{Shape{Rate: 256, Schedule: "work"}, "ip traffic-shape host 02:00:00:00:0a:01 rate 256 schedule work"},
	}
	for _, tt := range tests {
		cmd := tt.s.Command("02:00:00:00:0A:01")
		if cmd != tt.want {
			t.Errorf("Command(%+v) = %q, want %q", tt.s, cmd, tt.want)
		}
		m := map[string]Shape{}
		if err := ApplyShapeCommand(m, cmd); err != nil || m["02:00:00:00:0a:01"] != tt.s.Normalize() {
			t.Errorf("apply %q: %v, %+v", cmd, err, m)
		}
		if got := ParseShapes([]string{cmd}); got["02:00:00:00:0a:01"] != tt.s.Normalize() {
			t.Errorf("running-config line %q parsed as %+v", cmd, got)
		}
	}
}

func TestApplyShapeCommandRemoveAndErrors(t *testing.T) {
	m := map[string]Shape{"02:00:00:00:0a:01": {Rate: 1024}, "02:00:00:00:0a:02": {Rate: 512}}
	if err := ApplyShapeCommand(m, UnshapeCommand("02:00:00:00:0a:01")); err != nil || len(m) != 1 {
		t.Fatalf("remove one: %v %v", err, m)
	}
	if err := ApplyShapeCommand(m, UnshapeCommand("02:00:00:00:0a:01")); err != nil || len(m) != 1 {
		t.Errorf("removing a missing limit is not an error on the router: %v %v", err, m)
	}
	if err := ApplyShapeCommand(m, "ip traffic-shape host 02:00:00:00:0a:01 rate 10"); err == nil {
		t.Error("rate below 64 kbit/s accepted")
	}
	if err := ApplyShapeCommand(m, "no ip traffic-shape host"); err != nil || len(m) != 0 {
		t.Errorf("remove all: %v %v", err, m)
	}
}

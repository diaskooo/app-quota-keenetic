package router

import (
	"maps"
	"slices"
	"testing"
)

func TestParseQoS(t *testing.T) {
	lines := []string{
		"ntce",
		"    filter profile aq_020000000a01 type deny",
		"    qos category streaming priority 7",
		"    qos category filetransfering priority 3",
		"    qos category gaming priority x",
		"ntce qos category work priority 1",
		"interface Home",
		"    qos category calling priority 7", // not in the ntce block
	}
	want := map[string]int{"streaming": 7, "filetransfering": 3, "work": 1}
	if got := ParseQoS(lines); !maps.Equal(got, want) {
		t.Errorf("ParseQoS = %v, want %v", got, want)
	}
	if p := QoSPriority(want, "gaming"); p != 2 {
		t.Errorf("default gaming = %d, want 2", p)
	}
}

func TestApplyQoSCommandSwaps(t *testing.T) {
	// as on the router: streaming to 7 swaps it with filetransfering, which gets streaming's 3
	m := map[string]int{}
	if err := ApplyQoSCommand(m, QoSCommand("streaming", 7)); err != nil {
		t.Fatal(err)
	}
	want := map[string]int{"calling": 1, "gaming": 2, "filetransfering": 3, "work": 4, "surfing": 5, "other": 6, "streaming": 7}
	if !maps.Equal(m, want) {
		t.Errorf("after swap: %v", m)
	}
	if got := QoSOrder(m); !slices.Equal(got, []string{"calling", "gaming", "filetransfering", "work", "surfing", "other", "streaming"}) {
		t.Errorf("order: %v", got)
	}
	for _, bad := range []string{"ntce qos category streaming priority 8", "ntce qos category video priority 3", "ntce qos enable"} {
		if err := ApplyQoSCommand(m, bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if got := ParseQoS([]string{"ntce", " " + QoSCommand("streaming", 7)[len("ntce "):]}); got["streaming"] != 7 {
		t.Errorf("round trip: %v", got)
	}
}

func TestQoSOrderDefaults(t *testing.T) {
	if got := QoSOrder(nil); !slices.Equal(got, []string{"calling", "gaming", "streaming", "work", "surfing", "other", "filetransfering"}) {
		t.Errorf("default order: %v", got)
	}
}

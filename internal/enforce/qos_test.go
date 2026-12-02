package enforce

import (
	"maps"
	"reflect"
	"slices"
	"testing"

	"github.com/diaskooo/app-quota-keenetic/internal/router"
	"github.com/diaskooo/app-quota-keenetic/internal/store"
)

var factory = []string{"calling", "gaming", "streaming", "work", "surfing", "other", "filetransfering"}

// prios turns an order (first served first) into the router's priorities.
func prios(order ...string) map[string]int {
	m := map[string]int{}
	for i, c := range order {
		m[c] = i + 1
	}
	return m
}

func TestPlanQoS(t *testing.T) {
	streamingLast := []string{"calling", "gaming", "work", "surfing", "other", "filetransfering", "streaming"}
	ownerOrder := []string{"calling", "gaming", "work", "streaming", "surfing", "other", "filetransfering"} // work and streaming swapped
	gamingFirst := []string{"gaming", "calling", "work", "surfing", "other", "filetransfering", "streaming"}
	st := []string{"streaming"}
	halfDone := []string{"calling", "gaming", "work", "streaming", "surfing", "other", "filetransfering"}
	gamingLow := []string{"calling", "work", "surfing", "other", "filetransfering", "gaming", "streaming"}
	gamingTopStreamingLast := []string{"gaming", "calling", "work", "surfing", "other", "filetransfering", "streaming"} // owner: gaming to 1
	tests := []struct {
		name      string
		cur       map[string]int
		want      map[string]int
		lease     *store.QoSLease
		wantOrder []string // router order after the commands
		wantLease *store.QoSLease
	}{
		{"nothing", prios(factory...), nil, nil, factory, nil},
		{"no lines in running-config: factory order", map[string]int{}, nil, nil, factory, nil},
		{"streaming last, the others move up keeping their order", prios(factory...), map[string]int{"streaming": 7}, nil,
			streamingLast, &store.QoSLease{Set: streamingLast, Orig: factory, Placed: st}},
		{"held", prios(streamingLast...), map[string]int{"streaming": 7}, &store.QoSLease{Set: streamingLast, Orig: factory, Placed: st},
			streamingLast, &store.QoSLease{Set: streamingLast, Orig: factory, Placed: st}},
		{"window over: the owner's order back", prios(streamingLast...), nil, &store.QoSLease{Set: streamingLast, Orig: factory, Placed: st},
			factory, nil},
		{"owner's own order kept as original", prios(ownerOrder...), map[string]int{"streaming": 7}, nil,
			streamingLast, &store.QoSLease{Set: streamingLast, Orig: ownerOrder, Placed: st}},
		{"already as wanted: not taken", prios(streamingLast...), map[string]int{"streaming": 7}, nil, streamingLast, nil},
		{"owner changed the order meanwhile: left as is", prios(ownerOrder...), nil, &store.QoSLease{Set: streamingLast, Orig: factory, Placed: st},
			ownerOrder, nil},
		{"owner changed the order during the window: becomes the original", prios(ownerOrder...), map[string]int{"streaming": 7},
			&store.QoSLease{Set: streamingLast, Orig: factory, Placed: st}, streamingLast, &store.QoSLease{Set: streamingLast, Orig: ownerOrder, Placed: st}},
		{"pending lease: half-done reorder is finished back", prios(halfDone...), nil,
			&store.QoSLease{Set: streamingLast, Orig: factory, Placed: st, Pending: true}, factory, nil},
		{"pending lease: half-done reorder is finished", prios(halfDone...), map[string]int{"streaming": 7},
			&store.QoSLease{Set: streamingLast, Orig: factory, Placed: st, Pending: true}, streamingLast, &store.QoSLease{Set: streamingLast, Orig: factory, Placed: st}},
		{"two groupsets: gaming first, streaming last", prios(factory...), map[string]int{"gaming": 1, "streaming": 7}, nil,
			gamingFirst, &store.QoSLease{Set: gamingFirst, Orig: factory, Placed: []string{"gaming", "streaming"}}},
		{"two groupsets at the bottom: each on its own place", prios(factory...), map[string]int{"filetransfering": 6, "streaming": 7}, nil,
			[]string{"calling", "gaming", "work", "surfing", "other", "filetransfering", "streaming"},
			&store.QoSLease{Set: []string{"calling", "gaming", "work", "surfing", "other", "filetransfering", "streaming"}, Orig: factory, Placed: []string{"filetransfering", "streaming"}}},
		{"two groupsets moved over each other", prios(factory...), map[string]int{"gaming": 6, "streaming": 7}, nil,
			gamingLow, &store.QoSLease{Set: gamingLow, Orig: factory, Placed: []string{"gaming", "streaming"}}},
		{"one moved up past another", prios(factory...), map[string]int{"streaming": 2, "calling": 3}, nil,
			[]string{"gaming", "streaming", "calling", "work", "surfing", "other", "filetransfering"},
			&store.QoSLease{Set: []string{"gaming", "streaming", "calling", "work", "surfing", "other", "filetransfering"}, Orig: factory, Placed: []string{"calling", "streaming"}}},
		{"owner moved another groupset during the window: streaming still goes back", prios(gamingTopStreamingLast...), nil,
			&store.QoSLease{Set: streamingLast, Orig: factory, Placed: st},
			[]string{"gaming", "calling", "streaming", "work", "surfing", "other", "filetransfering"}, nil},
		{"owner moved another groupset, window goes on", prios(gamingTopStreamingLast...), map[string]int{"streaming": 7},
			&store.QoSLease{Set: streamingLast, Orig: factory, Placed: st}, gamingTopStreamingLast,
			&store.QoSLease{Set: gamingTopStreamingLast, Orig: []string{"gaming", "calling", "streaming", "work", "surfing", "other", "filetransfering"}, Placed: st}},
		{"broken lease in the state is ignored", prios(streamingLast...), nil, &store.QoSLease{Set: streamingLast, Orig: []string{"calling"}},
			streamingLast, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmds, next := PlanQoS(tt.cur, tt.want, tt.lease)
			if !reflect.DeepEqual(next, tt.wantLease) {
				t.Errorf("lease = %+v, want %+v", next, tt.wantLease)
			}
			after := maps.Clone(tt.cur)
			for _, c := range cmds {
				if err := router.ApplyQoSCommand(after, c); err != nil {
					t.Fatalf("apply %q: %v", c, err)
				}
			}
			if got := router.QoSOrder(after); !slices.Equal(got, tt.wantOrder) {
				t.Errorf("order after %q = %v, want %v", cmds, got, tt.wantOrder)
			}
			if len(cmds) > len(factory)-1 {
				t.Errorf("%d commands", len(cmds))
			}
			if again, _ := PlanQoS(after, tt.want, next); len(again) != 0 {
				t.Errorf("not converged: %q", again)
			}
		})
	}
}

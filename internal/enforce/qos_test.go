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
	halfDone := []string{"calling", "gaming", "work", "streaming", "surfing", "other", "filetransfering"}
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
			streamingLast, &store.QoSLease{Set: streamingLast, Orig: factory}},
		{"held", prios(streamingLast...), map[string]int{"streaming": 7}, &store.QoSLease{Set: streamingLast, Orig: factory},
			streamingLast, &store.QoSLease{Set: streamingLast, Orig: factory}},
		{"window over: the owner's order back", prios(streamingLast...), nil, &store.QoSLease{Set: streamingLast, Orig: factory},
			factory, nil},
		{"owner's own order kept as original", prios(ownerOrder...), map[string]int{"streaming": 7}, nil,
			streamingLast, &store.QoSLease{Set: streamingLast, Orig: ownerOrder}},
		{"already as wanted: not taken", prios(streamingLast...), map[string]int{"streaming": 7}, nil, streamingLast, nil},
		{"owner changed the order meanwhile: left as is", prios(ownerOrder...), nil, &store.QoSLease{Set: streamingLast, Orig: factory},
			ownerOrder, nil},
		{"owner changed the order during the window: becomes the original", prios(ownerOrder...), map[string]int{"streaming": 7},
			&store.QoSLease{Set: streamingLast, Orig: factory}, streamingLast, &store.QoSLease{Set: streamingLast, Orig: ownerOrder}},
		{"pending lease: half-done reorder is finished back", prios(halfDone...), nil,
			&store.QoSLease{Set: streamingLast, Orig: factory, Pending: true}, factory, nil},
		{"pending lease: half-done reorder is finished", prios(halfDone...), map[string]int{"streaming": 7},
			&store.QoSLease{Set: streamingLast, Orig: factory, Pending: true}, streamingLast, &store.QoSLease{Set: streamingLast, Orig: factory}},
		{"two groupsets: gaming first, streaming last", prios(factory...), map[string]int{"gaming": 1, "streaming": 7}, nil,
			gamingFirst, &store.QoSLease{Set: gamingFirst, Orig: factory}},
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

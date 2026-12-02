package enforce

import (
	"reflect"
	"testing"

	"github.com/diaskooo/app-quota-keenetic/internal/router"
	"github.com/diaskooo/app-quota-keenetic/internal/store"
)

const (
	hostA = "02:00:00:00:0a:01"
	hostB = "02:00:00:00:0a:02"
)

func shp(rate, up int) router.Shape    { return router.Shape{Rate: rate, Upstream: up} }
func ptr(s router.Shape) *router.Shape { return &s }

func TestPlanShapes(t *testing.T) {
	type (
		shapes = map[string]router.Shape
		leases = map[string]store.ShapeLease
	)
	tests := []struct {
		name      string
		cur       shapes
		want      shapes
		leases    leases
		wantCmds  []string
		wantLease leases
	}{
		{"nothing", nil, nil, nil, nil, leases{}},
		{"slow down a host without own limit", nil, shapes{hostA: shp(1024, 0)}, nil,
			[]string{"ip traffic-shape host " + hostA + " rate 1024"},
			leases{hostA: {Set: shp(1024, 0)}}},
		{"already set", shapes{hostA: shp(1024, 0)}, shapes{hostA: shp(1024, 0)}, leases{hostA: {Set: shp(1024, 0)}},
			nil, leases{hostA: {Set: shp(1024, 0)}}},
		{"lift: no own limit", shapes{hostA: shp(1024, 0)}, nil, leases{hostA: {Set: shp(1024, 0)}},
			[]string{"no ip traffic-shape host " + hostA}, leases{}},
		{"lift: own limit put back", shapes{hostA: shp(1024, 0)}, nil, leases{hostA: {Set: shp(1024, 0), Orig: ptr(shp(20000, 5000))}},
			[]string{"ip traffic-shape host " + hostA + " rate 20000 asymmetric 5000"}, leases{}},
		{"own limit stricter: untouched", shapes{hostA: shp(512, 0)}, shapes{hostA: shp(1024, 0)}, nil, nil, leases{}},
		{"own limit stricter only upstream: mixed", shapes{hostA: shp(20000, 256)}, shapes{hostA: shp(1024, 0)}, nil,
			[]string{"ip traffic-shape host " + hostA + " rate 1024 asymmetric 256"},
			leases{hostA: {Set: shp(1024, 256), Orig: ptr(shp(20000, 256))}}},
		{"own scheduled limit stricter: its value held all day, the schedule put back later", shapes{hostA: {Rate: 256, Schedule: "night"}}, shapes{hostA: shp(1024, 0)}, nil,
			[]string{"no ip traffic-shape host " + hostA, "ip traffic-shape host " + hostA + " rate 256"},
			leases{hostA: {Set: shp(256, 0), Orig: &router.Shape{Rate: 256, Schedule: "night"}}}},
		{"own scheduled limit looser: the rule's value", shapes{hostA: {Rate: 20000, Schedule: "night"}}, shapes{hostA: shp(1024, 0)}, nil,
			[]string{"no ip traffic-shape host " + hostA, "ip traffic-shape host " + hostA + " rate 1024"},
			leases{hostA: {Set: shp(1024, 0), Orig: &router.Shape{Rate: 20000, Schedule: "night"}}}},
		{"scheduled limit put back: the plain one removed first", shapes{hostA: shp(256, 0)}, nil,
			leases{hostA: {Set: shp(256, 0), Orig: &router.Shape{Rate: 256, Schedule: "night"}}},
			[]string{"no ip traffic-shape host " + hostA, "ip traffic-shape host " + hostA + " rate 256 schedule night"}, leases{}},
		{"owner changed the limit meanwhile: their value is put back", shapes{hostA: shp(3000, 0)}, nil,
			leases{hostA: {Set: shp(1024, 0), Orig: ptr(shp(20000, 0))}}, nil, leases{}},
		{"owner changed the limit while still needed", shapes{hostA: shp(3000, 0)}, shapes{hostA: shp(1024, 0)},
			leases{hostA: {Set: shp(1024, 0), Orig: ptr(shp(20000, 0))}},
			[]string{"ip traffic-shape host " + hostA + " rate 1024"},
			leases{hostA: {Set: shp(1024, 0), Orig: ptr(shp(3000, 0))}}},
		{"owner removed the limit meanwhile", nil, nil, leases{hostA: {Set: shp(1024, 0), Orig: ptr(shp(20000, 0))}}, nil, leases{}},
		{"new speed for a held lease keeps the original", shapes{hostA: shp(1024, 0)}, shapes{hostA: shp(512, 0)},
			leases{hostA: {Set: shp(1024, 0), Orig: ptr(shp(20000, 0))}},
			[]string{"ip traffic-shape host " + hostA + " rate 512"},
			leases{hostA: {Set: shp(512, 0), Orig: ptr(shp(20000, 0))}}},
		{"other hosts' limits are not ours", shapes{hostB: shp(128, 0)}, shapes{hostA: shp(1024, 0)}, nil,
			[]string{"ip traffic-shape host " + hostA + " rate 1024"}, leases{hostA: {Set: shp(1024, 0)}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmds, next := PlanShapes(tt.cur, tt.want, tt.leases)
			if !reflect.DeepEqual(cmds, tt.wantCmds) {
				t.Errorf("cmds = %q, want %q", cmds, tt.wantCmds)
			}
			if !reflect.DeepEqual(next, tt.wantLease) {
				t.Errorf("leases = %+v, want %+v", next, tt.wantLease)
			}
			// applying the commands and planning again changes nothing
			after := router.CloneShapes(tt.cur)
			for _, c := range cmds {
				if err := router.ApplyShapeCommand(after, c); err != nil {
					t.Fatalf("apply %q: %v", c, err)
				}
			}
			if again, _ := PlanShapes(after, tt.want, next); len(again) != 0 {
				t.Errorf("not converged, second plan: %q", again)
			}
		})
	}
}

func TestPlanShapesPendingLeaseKeepsOriginal(t *testing.T) {
	own := shp(20000, 0)
	// "no ip traffic-shape host" went through, setting the new limit failed: the host has no limit now
	pending := map[string]store.ShapeLease{hostA: {Set: shp(1024, 0), Orig: &own, Pending: true}}
	cmds, next := PlanShapes(nil, map[string]router.Shape{hostA: shp(1024, 0)}, pending)
	if !reflect.DeepEqual(cmds, []string{"ip traffic-shape host " + hostA + " rate 1024"}) || next[hostA].Orig == nil || *next[hostA].Orig != own || next[hostA].Pending {
		t.Errorf("retry: cmds %q, leases %+v", cmds, next)
	}
	// lifting while the earlier attempt left the router half-way puts the owner's limit back
	cmds, next = PlanShapes(nil, nil, pending)
	if !reflect.DeepEqual(cmds, []string{own.Command(hostA)}) || len(next) != 0 {
		t.Errorf("lift: cmds %q, leases %+v", cmds, next)
	}
}

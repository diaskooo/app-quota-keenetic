package enforce

import (
	"maps"
	"reflect"
	"testing"

	"github.com/diaskooo/app-quota-keenetic/internal/router"
	"github.com/diaskooo/app-quota-keenetic/internal/store"
)

func TestPlanQoS(t *testing.T) {
	type (
		prios  = map[string]int
		leases = map[string]store.QoSLease
	)
	tests := []struct {
		name      string
		cur       prios
		want      prios
		leases    leases
		wantCmds  []string
		wantLease leases
	}{
		{"nothing", nil, nil, nil, nil, leases{}},
		{"lower streaming from its default", nil, prios{"streaming": 7}, nil,
			[]string{"ntce qos category streaming priority 7"}, leases{"streaming": {Set: 7, Orig: 3}}},
		{"owner's configured value kept as original", prios{"streaming": 4}, prios{"streaming": 7}, nil,
			[]string{"ntce qos category streaming priority 7"}, leases{"streaming": {Set: 7, Orig: 4}}},
		{"already as wanted by the owner: not taken", prios{"streaming": 7}, prios{"streaming": 7}, nil, nil, leases{}},
		{"default already as wanted: not taken", nil, prios{"filetransfering": 7}, nil, nil, leases{}},
		{"held", prios{"streaming": 7}, prios{"streaming": 7}, leases{"streaming": {Set: 7, Orig: 3}}, nil, leases{"streaming": {Set: 7, Orig: 3}}},
		{"put back after the window", prios{"streaming": 7}, nil, leases{"streaming": {Set: 7, Orig: 3}},
			[]string{"ntce qos category streaming priority 3"}, leases{}},
		{"owner changed it meanwhile: left as is", prios{"streaming": 5}, nil, leases{"streaming": {Set: 7, Orig: 3}}, nil, leases{}},
		{"owner changed it while held: their value comes back later", prios{"streaming": 5}, prios{"streaming": 7}, leases{"streaming": {Set: 7, Orig: 3}},
			[]string{"ntce qos category streaming priority 7"}, leases{"streaming": {Set: 7, Orig: 5}}},
		{"pending lease keeps the original", prios{"streaming": 3}, nil, leases{"streaming": {Set: 7, Orig: 4, Pending: true}},
			[]string{"ntce qos category streaming priority 4"}, leases{}},
		{"several groups in factory order", nil, prios{"streaming": 7, "work": 1}, nil,
			[]string{"ntce qos category streaming priority 7", "ntce qos category work priority 1"},
			leases{"streaming": {Set: 7, Orig: 3}, "work": {Set: 1, Orig: 4}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmds, next := PlanQoS(tt.cur, tt.want, tt.leases)
			if !reflect.DeepEqual(cmds, tt.wantCmds) {
				t.Errorf("cmds = %q, want %q", cmds, tt.wantCmds)
			}
			if !reflect.DeepEqual(next, tt.wantLease) {
				t.Errorf("leases = %+v, want %+v", next, tt.wantLease)
			}
			after := maps.Clone(tt.cur)
			if after == nil {
				after = prios{}
			}
			for _, c := range cmds {
				if err := router.ApplyQoSCommand(after, c); err != nil {
					t.Fatalf("apply %q: %v", c, err)
				}
			}
			if again, _ := PlanQoS(after, tt.want, next); len(again) != 0 {
				t.Errorf("not converged: %q", again)
			}
		})
	}
}

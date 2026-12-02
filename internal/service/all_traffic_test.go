package service

import (
	"testing"
	"time"

	"github.com/diaskooo/app-quota-keenetic/internal/policy"
	"github.com/diaskooo/app-quota-keenetic/internal/router"
	"github.com/diaskooo/app-quota-keenetic/internal/store"
)

// allTrafficConfig: 60 MB of all traffic a day for the group, then its devices are slowed down to 128 kbit/s.
func allTrafficConfig(t *testing.T, hosts ...string) *store.Config {
	t.Helper()
	c := testConfig(t, hosts...)
	r := &c.Rules[0]
	r.Targets = []store.Target{{Kind: router.KindHost}}
	r.LimitMin, r.LimitMB = nil, &store.Limits{Weekday: 60, Weekend: 60}
	r.Action, r.Throttle = store.ActionThrottle, &store.Throttle{Down: 128}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestAllTrafficThrottlesAfterLimit(t *testing.T) {
	// the simulated router sends 3 MB per active minute of the tablet; the phone stays idle
	own := map[string]router.Shape{phone: {Rate: 20000}}
	h := newHarnessMode(t, ModeRun, tue.Add(9*time.Hour+55*time.Minute), allTrafficConfig(t, tablet, phone),
		map[string]func(time.Time) bool{tablet: between(tue, [2]string{"10:00", "11:30"})})
	h.r.shapes = map[string]router.Shape{phone: own[phone]}

	h.runUntil(t, tue.Add(10*time.Hour+10*time.Minute), 5*time.Minute)
	if rs := onlyRule(t, h.svc); rs.Blocked || len(h.r.shapes) != 1 {
		t.Fatalf("after 10 min: status %+v, limits %+v", rs, h.r.shapes)
	}

	h.runUntil(t, tue.Add(10*time.Hour+40*time.Minute), 5*time.Minute)
	rs := onlyRule(t, h.svc)
	if !rs.Blocked || rs.Reason != policy.ReasonTraffic || rs.UsedBytes < 60*store.MiB {
		t.Fatalf("after 40 min: %+v", rs)
	}
	slow := router.Shape{Rate: 128}
	if h.r.shapes[tablet] != slow || h.r.shapes[phone] != slow {
		t.Fatalf("speed limits: %+v", h.r.shapes)
	}
	if hasManaged(h.r.filter) {
		t.Error("all traffic is slowed down, not blocked by a filter profile")
	}
	// the devices' own accounting is read for every device of the group, also one without NTCE activity;
	// no NTCE rrd is asked for
	asked := map[string]bool{}
	for _, batch := range h.r.queries {
		for _, q := range batch {
			if q.Target != (router.Target{Kind: router.KindHost}) {
				t.Fatalf("query %+v: want only all-traffic queries", q)
			}
			asked[q.MAC] = true
		}
	}
	if !asked[tablet] || !asked[phone] {
		t.Errorf("hosts asked: %v", asked)
	}

	// traffic while slowed down is not counted: the quota is traffic at full speed
	slowedAt := rs.UsedBytes
	h.runUntil(t, tue.Add(11*time.Hour+30*time.Minute), 5*time.Minute)
	if got := onlyRule(t, h.svc).UsedBytes; got != slowedAt {
		t.Errorf("traffic grew while slowed down: %d -> %d", slowedAt, got)
	}

	// next day: the limit is lifted and the phone's own limit is back
	h.runUntil(t, tue.Add(24*time.Hour+10*time.Minute), 30*time.Minute)
	if _, ok := h.r.shapes[tablet]; ok || h.r.shapes[phone] != own[phone] {
		t.Errorf("next day: %+v", h.r.shapes)
	}
}

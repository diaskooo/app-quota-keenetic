package service

import (
	"context"
	"testing"
	"time"

	"github.com/diaskooo/app-quota-keenetic/internal/policy"
	"github.com/diaskooo/app-quota-keenetic/internal/router"
	"github.com/diaskooo/app-quota-keenetic/internal/store"
)

// nightConfig slows the devices of the group down to 1 Mbit/s from 23:00 to 07:00.
func nightConfig(t *testing.T, hosts ...string) *store.Config {
	t.Helper()
	c := testConfig(t, hosts...)
	c.Rules = []store.Rule{{ID: "night", Name: "Ночь", Enabled: true, Group: c.Groups[0].ID,
		Targets: []store.Target{{Kind: router.KindHost}}, ActiveWindows: allDays("23:00", "07:00"),
		Action: store.ActionThrottle, Throttle: &store.Throttle{Down: 1024}}}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestNightSlowdownOfEveryDeviceOfTheGroup(t *testing.T) {
	own := router.Shape{Rate: 20000, Upstream: 5000}
	h := newHarnessMode(t, ModeRun, tue.Add(22*time.Hour+50*time.Minute), nightConfig(t, tablet, phone), nil)
	h.r.shapes = map[string]router.Shape{phone: own}
	h.step(t, 0)
	if h.r.shapes[phone] != own || len(h.r.shapes) != 1 {
		t.Fatalf("before the night: %+v", h.r.shapes)
	}
	slow := router.Shape{Rate: 1024}
	for _, at := range []time.Duration{23 * time.Hour, 24 * time.Hour, 30*time.Hour + 55*time.Minute} { // midnight included
		h.runUntil(t, tue.Add(at), 5*time.Minute)
		if h.r.shapes[tablet] != slow || h.r.shapes[phone] != slow {
			t.Fatalf("%v: %+v, want both devices slowed down", at, h.r.shapes)
		}
	}
	rs := ruleStatus(t, h.svc.Status(), "night")
	if !rs.Scheduled || !rs.InSchedule || rs.Reason != policy.ReasonSchedule || rs.ScheduleChange != tue.Add(31*time.Hour).Unix() {
		t.Errorf("status = %+v", rs)
	}
	h.runUntil(t, tue.Add(31*time.Hour), 5*time.Minute)
	if h.r.shapes[phone] != own || len(h.r.shapes) != 1 {
		t.Errorf("in the morning: %+v, want only the phone's own limit", h.r.shapes)
	}
	for _, b := range h.r.queries {
		if len(b) > 0 {
			t.Fatalf("traffic history read for a rule that has nothing to count: %+v", b)
		}
	}
	checkJournal(t, h.svc, "01 23:00 night on schedule", "02 07:00 night off schedule since 01 23:00")
}

func TestUnblockAtNightLastsUntilMorning(t *testing.T) {
	h := newHarnessMode(t, ModeRun, tue.Add(23*time.Hour+30*time.Minute), nightConfig(t, tablet), nil)
	h.step(t, 0)
	if err := h.svc.UnblockToday("night"); err != nil {
		t.Fatal(err)
	}
	if err := h.svc.Apply(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, at := range []time.Duration{23*time.Hour + 35*time.Minute, 24*time.Hour + 5*time.Minute, 30*time.Hour + 55*time.Minute, 46*time.Hour + 50*time.Minute} {
		h.runUntil(t, tue.Add(at), 5*time.Minute)
		if len(h.r.shapes) != 0 {
			t.Fatalf("%v: slowed down again: %+v", at, h.r.shapes)
		}
	}
	h.runUntil(t, tue.Add(47*time.Hour), 5*time.Minute) // the next night
	if h.r.shapes[tablet] != (router.Shape{Rate: 1024}) {
		t.Errorf("next night: %+v, want slowed down", h.r.shapes)
	}
}

func TestNextPollComesAtWindowEdge(t *testing.T) {
	ctx := context.Background()
	quota := testConfig(t, tablet)
	quota.Rules[0].Windows = allDays("07:00", "23:00")
	qos := testConfig(t, tablet)
	qos.QoS = []store.QoSEntry{{Category: "streaming", Priority: 7, Enabled: true, Windows: allDays("09:00", "23:00")}}
	off := nightConfig(t, tablet)
	off.Rules[0].Enabled = false
	tests := []struct {
		name string
		cfg  *store.Config
		now  time.Duration
		want time.Duration
	}{
		{"start of a schedule", nightConfig(t, tablet), 22*time.Hour + 58*time.Minute, 2*time.Minute + time.Second},
		{"end of a schedule", nightConfig(t, tablet), 6*time.Hour + 59*time.Minute, time.Minute + time.Second},
		{"end of allowed hours", quota, 22*time.Hour + 58*time.Minute, 2*time.Minute + time.Second},
		{"end of an IntelliQoS window", qos, 22*time.Hour + 58*time.Minute, 2*time.Minute + time.Second},
		{"edge after the regular poll", nightConfig(t, tablet), 22 * time.Hour, 5 * time.Minute},
		{"disabled rule", off, 22*time.Hour + 58*time.Minute, 5 * time.Minute},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarnessMode(t, ModeRun, tue.Add(tt.now), tt.cfg, nil)
			if d := h.svc.runCycle(ctx); d != tt.want {
				t.Errorf("next poll in %v, want %v", d, tt.want)
			}
		})
	}
}

func TestScheduledBlock(t *testing.T) {
	c := testConfig(t, tablet)
	c.Rules[0].LimitMin, c.Rules[0].ActiveWindows = nil, allDays("23:00", "07:00")
	h := newHarnessMode(t, ModeRun, tue.Add(22*time.Hour+55*time.Minute), c, nil)
	h.step(t, 0)
	if h.r.blocks(tablet) {
		t.Fatal("blocked before the interval")
	}
	h.step(t, 5*time.Minute)
	if !h.r.blocks(tablet) {
		t.Error("not blocked during the interval")
	}
	h.now = tue.Add(31 * time.Hour)
	h.step(t, 0)
	if h.r.blocks(tablet) {
		t.Error("blocked after the interval")
	}
}

package service

import (
	"context"
	"testing"
	"time"

	"github.com/diaskooo/app-quota-keenetic/internal/policy"
	"github.com/diaskooo/app-quota-keenetic/internal/store"
)

// alwaysConfig is a block rule without limits and windows: its targets are blocked all the time.
func alwaysConfig(t *testing.T, hosts ...string) *store.Config {
	t.Helper()
	c := testConfig(t, hosts...)
	c.Rules[0].LimitMin = nil
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestAlwaysRuleBlocksWithoutReadingHistory(t *testing.T) {
	h := newHarnessMode(t, ModeRun, tue.Add(12*time.Hour), alwaysConfig(t, tablet),
		map[string]func(time.Time) bool{tablet: func(time.Time) bool { return true }})
	h.step(t, 0)
	if !h.r.blocks(tablet) {
		t.Fatal("not blocked on the first poll")
	}
	h.runUntil(t, tue.Add(13*time.Hour), 5*time.Minute)
	rs := ruleStatus(t, h.svc.Status(), "youtube")
	if !rs.Blocked || rs.Reason != policy.ReasonAlways || !rs.Always || rs.HasTimeLimit || rs.HasTrafficLimit {
		t.Errorf("status = %+v, want blocked always without limits", rs)
	}
	for _, b := range h.r.queries {
		if len(b) > 0 {
			t.Fatalf("rrd read for a rule that has nothing to count: %+v", b)
		}
	}
	if j := h.svc.Journal().Entries; len(j) != 1 || j[0].Event != store.JournalOn || j[0].Reason != string(policy.ReasonAlways) {
		t.Errorf("journal = %+v, want one entry: on, always", j)
	}
	ownProfilesUntouched(t, h.r.filter)
}

func TestAllowForLiftsRuleUntilItEnds(t *testing.T) {
	noon := tue.Add(12 * time.Hour)
	h := newHarnessMode(t, ModeRun, noon, alwaysConfig(t, tablet), nil)
	h.step(t, 0)
	ctx := context.Background()

	if err := h.svc.AllowFor("youtube", 30); err != nil {
		t.Fatal(err)
	}
	if err := h.svc.Apply(ctx); err != nil {
		t.Fatal(err)
	}
	until := noon.Add(30 * time.Minute).Unix()
	if rs := ruleStatus(t, h.svc.Status(), "youtube"); h.r.blocks(tablet) || rs.Blocked || rs.AllowedUntil != until {
		t.Fatalf("after allow: blocked=%v status=%+v, want lifted until %d", h.r.blocks(tablet), rs, until)
	}
	// a second press extends the running allowance
	h.svc.AllowFor("youtube", 15)
	h.svc.Apply(ctx)
	if rs := ruleStatus(t, h.svc.Status(), "youtube"); rs.Overrides.AllowUntil != until+15*60 {
		t.Errorf("extended allowance ends at %d, want %d", rs.Overrides.AllowUntil, until+15*60)
	}
	h.step(t, 44*time.Minute)
	if h.r.blocks(tablet) {
		t.Fatal("blocked before the allowance ended")
	}
	h.step(t, time.Minute) // 12:45
	if rs := ruleStatus(t, h.svc.Status(), "youtube"); !h.r.blocks(tablet) || rs.Reason != policy.ReasonAlways || rs.AllowedUntil != 0 {
		t.Errorf("after the allowance: blocked=%v status=%+v, want blocked always", h.r.blocks(tablet), rs)
	}
	j := h.svc.Journal().Entries // newest first: on (always), off (allow), on (always)
	if len(j) != 3 || j[1].Event != store.JournalOff || j[1].Cause != store.CauseAllow || j[0].Reason != string(policy.ReasonAlways) {
		t.Errorf("journal = %+v, want on → off (allow) → on", j)
	}
}

func TestBlockNowCancelsAllowance(t *testing.T) {
	h := newHarnessMode(t, ModeRun, tue.Add(10*time.Hour), limitConfig(t, 120, tablet), nil)
	h.step(t, 0)
	h.svc.AllowFor("youtube", 60)
	h.svc.BlockNow("youtube")
	h.svc.Apply(context.Background())
	if rs := ruleStatus(t, h.svc.Status(), "youtube"); !h.r.blocks(tablet) || rs.Reason != policy.ReasonManual || rs.Overrides.AllowUntil != 0 {
		t.Errorf("block now after allow: blocked=%v status=%+v", h.r.blocks(tablet), rs)
	}
}

func TestNextPollComesWhenAllowanceEnds(t *testing.T) {
	noon := tue.Add(12 * time.Hour)
	h := newHarnessMode(t, ModeRun, noon, alwaysConfig(t, tablet), nil)
	ctx := context.Background()
	if d := h.svc.runCycle(ctx); d != 5*time.Minute {
		t.Fatalf("regular poll in %v, want the 5 min interval", d)
	}
	h.svc.AllowFor("youtube", 2)
	if d := h.svc.runCycle(ctx); d != 2*time.Minute+time.Second {
		t.Errorf("poll in %v, want right after the 2 min allowance", d)
	}
	h.svc.AllowFor("youtube", 10) // now ends in 12 min: the regular poll comes first
	if d := h.svc.runCycle(ctx); d != 5*time.Minute {
		t.Errorf("poll in %v, want the 5 min interval", d)
	}
}

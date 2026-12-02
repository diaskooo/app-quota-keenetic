package service

import (
	"context"
	"testing"
	"time"

	"github.com/diaskooo/app-quota-keenetic/internal/policy"
	"github.com/diaskooo/app-quota-keenetic/internal/store"
)

// trafficConfig is the test rule with a traffic limit (MB per day) instead of a time limit.
func trafficConfig(t *testing.T, mb int) *store.Config {
	t.Helper()
	c := testConfig(t, tablet)
	c.Rules[0].LimitMin = nil
	c.Rules[0].LimitMB = &store.Limits{Weekday: mb, Weekend: mb}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	return c
}

func onlyRule(t *testing.T, svc *Service) RuleStatus {
	t.Helper()
	st := svc.Status()
	if len(st.Rules) != 1 {
		t.Fatalf("rules in status: %+v", st.Rules)
	}
	return st.Rules[0]
}

func TestTrafficLimitBlocksAndKeepsHistory(t *testing.T) {
	// the simulated router sends 3 MB per watched minute; 60 MB last 20 minutes of YouTube
	evening := func(at time.Time) bool { l := at.In(zone); return l.Hour() == 21 && l.Minute() < 40 }
	// run mode: blocks are applied and recorded, so the traffic the router reports while blocked is not counted
	h := newHarnessMode(t, ModeRun, tue.Add(20*time.Hour), trafficConfig(t, 60), map[string]func(time.Time) bool{tablet: evening})

	h.runUntil(t, tue.Add(21*time.Hour+10*time.Minute), 5*time.Minute)
	if rs := onlyRule(t, h.svc); rs.Blocked || !rs.HasTrafficLimit || rs.HasTimeLimit || rs.LimitBytes != 60*store.MiB {
		t.Fatalf("after 10 min: %+v", rs)
	}

	h.runUntil(t, tue.Add(21*time.Hour+30*time.Minute), 5*time.Minute)
	rs := onlyRule(t, h.svc)
	if !rs.Blocked || rs.Reason != policy.ReasonTraffic || rs.RemainingBytes != 0 || rs.UsedBytes < 60*store.MiB {
		t.Fatalf("after 30 min: %+v", rs)
	}
	if len(rs.Hosts) != 1 || rs.Hosts[0].Bytes != rs.UsedBytes || rs.Hosts[0].Minutes == 0 {
		t.Errorf("host share: %+v (minutes are counted as well)", rs.Hosts)
	}
	blockedAt := rs.UsedBytes
	// blocked: the router still reports traffic (dropped retries), it is not counted
	h.runUntil(t, tue.Add(21*time.Hour+50*time.Minute), 5*time.Minute)
	if got := onlyRule(t, h.svc).UsedBytes; got != blockedAt {
		t.Errorf("traffic grew while blocked: %d -> %d", blockedAt, got)
	}

	// a bonus lifts the block for its size
	if err := h.svc.BonusMB("youtube", 100); err != nil {
		t.Fatal(err)
	}
	h.runUntil(t, tue.Add(21*time.Hour+55*time.Minute), 5*time.Minute)
	if rs := onlyRule(t, h.svc); rs.Blocked || rs.LimitBytes != 160*store.MiB {
		t.Errorf("after +100 MB: %+v", rs)
	}

	// the day closes into history with its traffic
	h.runUntil(t, tue.Add(24*time.Hour+10*time.Minute), 5*time.Minute)
	hist, err := h.svc.History(30)
	if err != nil {
		t.Fatal(err)
	}
	if len(hist.Days) != 1 || hist.Days[0].Rules["youtube"].Bytes != blockedAt || hist.Days[0].Rules["youtube"].HostBytes[tablet] != blockedAt {
		t.Errorf("history: %+v", hist.Days)
	}
	if hist.Today.Rules["youtube"].Bytes != 0 {
		t.Errorf("today starts from zero: %+v", hist.Today)
	}
}

func TestFastPollBeforeTrafficLimitRunsOut(t *testing.T) {
	start := tue.Add(12 * time.Hour)
	watching := func(at time.Time) bool { return !at.Before(start) } // 3 MB/min from the start on
	h := newHarnessMode(t, ModeRun, start, trafficConfig(t, 100), map[string]func(time.Time) bool{tablet: watching})
	ctx := context.Background()
	regular := time.Duration(h.svc.cfg.PollIntervalSec) * time.Second

	var delays []time.Duration
	for i := 0; i < 20; i++ {
		d := h.svc.runCycle(ctx)
		delays = append(delays, d)
		if onlyRule(t, h.svc).Blocked {
			break
		}
		h.now = h.now.Add(d)
	}
	rs := onlyRule(t, h.svc)
	if !rs.Blocked || rs.Reason != policy.ReasonTraffic {
		t.Fatalf("not blocked after %v: %+v", delays, rs)
	}
	if delays[0] != regular || delays[1] != regular {
		t.Errorf("far from the limit the poll is regular: %v", delays)
	}
	fast := 0
	for _, d := range delays {
		if d == FastPoll {
			fast++
		}
	}
	if fast == 0 {
		t.Errorf("no fast poll before the limit: %v", delays)
	}
	// overshoot stays within about two fast polls of traffic, not a whole regular interval
	if over := rs.UsedBytes - rs.LimitBytes; over > 2*3_000_000+3_000_000 {
		t.Errorf("overshoot %d bytes (delays %v)", over, delays)
	}
	t.Logf("poll delays %v, overshoot %d bytes", delays, rs.UsedBytes-rs.LimitBytes)
	if d := h.svc.runCycle(ctx); d != regular {
		t.Errorf("blocked rule needs no fast poll: %v", d)
	}
	// lifted for the rest of the day: the traffic goes on, but there is nothing to watch closely
	if err := h.svc.UnblockToday("youtube"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		h.now = h.now.Add(time.Minute)
		if d := h.svc.runCycle(ctx); d != regular {
			t.Errorf("unblocked for today, cycle %d: poll %v", i, d)
		}
	}
}

func TestNeedFastPoll(t *testing.T) {
	tests := []struct {
		remaining int64
		rate      float64
		want      bool
	}{
		{0, 0, false},
		{1 << 30, 50_000, false},   // 1 GiB left at 50 KB/s
		{18_000_000, 50_000, true}, // 6 min of traffic left, poll every 5 min (+1 min lag)
		{18_000_001, 50_000, false},
		{100_000_000, 12_500_000, true}, // 100 MB left, 100 Mbit/s download
	}
	for _, tt := range tests {
		if got := needFastPoll(tt.remaining, tt.rate, 5*time.Minute); got != tt.want {
			t.Errorf("needFastPoll(%d, %v) = %v, want %v", tt.remaining, tt.rate, got, tt.want)
		}
	}
}

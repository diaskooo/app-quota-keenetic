package policy

import (
	"testing"
	"time"

	"github.com/diaskooo/app-quota-keenetic/internal/store"
)

var zone = time.FixedZone("Asia/Almaty", 5*3600)

// at returns local time on 2026-12-0d (1 = Tuesday ... 5 = Saturday, 6 = Sunday) at hh:mm.
func at(day, hh, mm int) time.Time { return time.Date(2026, 12, day, hh, mm, 0, 0, zone) }

var allDays = []string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"}

func rule(windows ...store.Window) store.Rule {
	return store.Rule{ID: "yt", Name: "YouTube", Enabled: true, Group: "kids",
		LimitMin: &store.Limits{Weekday: 120, Weekend: 180}, Windows: windows}
}

func TestInWindows(t *testing.T) {
	day := store.Window{Days: allDays, From: "07:00", To: "22:00"}
	night := store.Window{Days: []string{"fri"}, From: "22:00", To: "02:00"} // Fri 22:00 -> Sat 02:00
	untilMidnight := store.Window{Days: []string{"tue"}, From: "20:00", To: "24:00"}
	tests := []struct {
		name string
		ws   []store.Window
		now  time.Time
		want bool
	}{
		{"no windows = all day", nil, at(1, 3, 0), true},
		{"inside", []store.Window{day}, at(1, 12, 0), true},
		{"start inclusive", []store.Window{day}, at(1, 7, 0), true},
		{"end exclusive", []store.Window{day}, at(1, 22, 0), false},
		{"before", []store.Window{day}, at(1, 6, 59), false},
		{"night window: friday evening", []store.Window{night}, at(4, 23, 0), true},
		{"night window: saturday after midnight belongs to friday", []store.Window{night}, at(5, 1, 30), true},
		{"night window: saturday 02:00 closed", []store.Window{night}, at(5, 2, 0), false},
		{"night window: saturday evening not listed", []store.Window{night}, at(5, 23, 0), false},
		{"night window: friday after midnight belongs to thursday (not listed)", []store.Window{night}, at(4, 1, 0), false},
		{"until 24:00", []store.Window{untilMidnight}, at(1, 23, 59), true},
		{"until 24:00 does not leak into wednesday", []store.Window{untilMidnight}, at(2, 0, 0), false},
		{"day not listed", []store.Window{{Days: []string{"mon"}, From: "07:00", To: "22:00"}}, at(1, 12, 0), false},
		{"second window matches", []store.Window{{Days: allDays, From: "07:00", To: "08:00"}, {Days: allDays, From: "18:00", To: "21:00"}}, at(1, 19, 0), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := InWindows(tt.ws, tt.now); got != tt.want {
				t.Errorf("InWindows = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestEvaluate(t *testing.T) {
	win := store.Window{Days: allDays, From: "07:00", To: "22:00"}
	tests := []struct {
		name       string
		r          store.Rule
		used       int
		ov         Overrides
		now        time.Time
		paused     bool
		wantBlock  bool
		wantReason Reason
		wantLimit  int
	}{
		{"under limit in window", rule(win), 60, Overrides{}, at(1, 12, 0), false, false, ReasonNone, 120},
		{"limit reached", rule(win), 120, Overrides{}, at(1, 12, 0), false, true, ReasonLimit, 120},
		{"weekend limit", rule(win), 150, Overrides{}, at(5, 12, 0), false, false, ReasonNone, 180},
		{"bonus extends limit", rule(win), 130, Overrides{BonusMin: 30}, at(1, 12, 0), false, false, ReasonNone, 150},
		{"outside window", rule(win), 0, Overrides{}, at(1, 23, 0), false, true, ReasonWindow, 120},
		{"bonus does not open window", rule(win), 0, Overrides{BonusMin: 60}, at(1, 23, 0), false, true, ReasonWindow, 180},
		{"limit wins over window when both apply", rule(win), 200, Overrides{}, at(1, 23, 0), false, true, ReasonLimit, 120},
		{"block now", rule(win), 0, Overrides{BlockNow: true}, at(1, 12, 0), false, true, ReasonManual, 120},
		{"unblock today lifts limit", rule(win), 500, Overrides{UnblockToday: true}, at(1, 12, 0), false, false, ReasonNone, 120},
		{"unblock today lifts window", rule(win), 0, Overrides{UnblockToday: true}, at(1, 23, 0), false, false, ReasonNone, 120},
		{"unblock today wins over block now", rule(win), 0, Overrides{UnblockToday: true, BlockNow: true}, at(1, 12, 0), false, false, ReasonNone, 120},
		{"paused service blocks nothing", rule(win), 500, Overrides{BlockNow: true}, at(1, 23, 0), true, false, ReasonNone, 120},
		{"disabled rule blocks nothing", func() store.Rule { r := rule(win); r.Enabled = false; return r }(), 500, Overrides{}, at(1, 12, 0), false, false, ReasonNone, 120},
		{"zero limit blocks all day", func() store.Rule { r := rule(); r.LimitMin.Weekday = 0; return r }(), 0, Overrides{}, at(1, 12, 0), false, true, ReasonLimit, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := Evaluate(tt.r, Usage{Minutes: tt.used}, tt.ov, tt.now, tt.paused)
			if d.Blocked != tt.wantBlock || d.Reason != tt.wantReason || d.Limit != tt.wantLimit {
				t.Errorf("got blocked=%v reason=%q limit=%d; want %v %q %d", d.Blocked, d.Reason, d.Limit, tt.wantBlock, tt.wantReason, tt.wantLimit)
			}
			if d.Remaining != max(0, d.Limit-tt.used) {
				t.Errorf("remaining = %d", d.Remaining)
			}
		})
	}
}

func TestEvaluateAllowFor(t *testing.T) {
	win := store.Window{Days: allDays, From: "07:00", To: "22:00"}
	always := rule()
	always.LimitMin = nil
	noon := at(1, 12, 0)
	until := noon.Add(30 * time.Minute).Unix()
	tests := []struct {
		name       string
		r          store.Rule
		used       int
		ov         Overrides
		now        time.Time
		paused     bool
		wantBlock  bool
		wantReason Reason
		wantUntil  int64
	}{
		{"always rule lifted while allowed", always, 0, Overrides{AllowUntil: until}, noon, false, false, ReasonNone, until},
		{"always rule back at the end", always, 0, Overrides{AllowUntil: until}, noon.Add(30 * time.Minute), false, true, ReasonAlways, 0},
		{"allow lifts a used-up limit", rule(win), 500, Overrides{AllowUntil: until}, noon, false, false, ReasonNone, until},
		{"allow lifts the window", rule(win), 0, Overrides{AllowUntil: at(1, 23, 30).Unix()}, at(1, 23, 0), false, false, ReasonNone, at(1, 23, 30).Unix()},
		{"allow wins over block now", rule(win), 0, Overrides{AllowUntil: until, BlockNow: true}, noon, false, false, ReasonNone, until},
		{"block now is back after the allowance", rule(win), 0, Overrides{AllowUntil: until, BlockNow: true}, noon.Add(time.Hour), false, true, ReasonManual, 0},
		{"paused: nothing in force, no allowance shown", always, 0, Overrides{AllowUntil: until}, noon, true, false, ReasonNone, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := Evaluate(tt.r, Usage{Minutes: tt.used}, tt.ov, tt.now, tt.paused)
			if d.Blocked != tt.wantBlock || d.Reason != tt.wantReason || d.AllowedUntil != tt.wantUntil {
				t.Errorf("got blocked=%v reason=%q until=%d; want %v %q %d", d.Blocked, d.Reason, d.AllowedUntil, tt.wantBlock, tt.wantReason, tt.wantUntil)
			}
		})
	}
}

func TestEvaluateTrafficLimit(t *testing.T) {
	const mb = store.MiB
	traffic := func(weekday, weekend int, withTime bool, windows ...store.Window) store.Rule {
		r := rule(windows...)
		r.LimitMB = &store.Limits{Weekday: weekday, Weekend: weekend}
		if !withTime {
			r.LimitMin = nil
		}
		return r
	}
	onlyWindows := func(windows ...store.Window) store.Rule {
		r := rule(windows...)
		r.LimitMin = nil
		return r
	}
	throttle := func(r store.Rule) store.Rule {
		r.Action, r.Throttle = store.ActionThrottle, &store.Throttle{Down: 1024}
		return r
	}
	win := store.Window{Days: allDays, From: "07:00", To: "22:00"}
	tests := []struct {
		name       string
		r          store.Rule
		u          Usage
		ov         Overrides
		now        time.Time
		wantBlock  bool
		wantReason Reason
		wantLimit  int64
	}{
		{"under traffic limit", traffic(1024, 2048, false), Usage{Minutes: 900, Bytes: 500 * mb}, Overrides{}, at(1, 12, 0), false, ReasonNone, 1024 * mb},
		{"traffic used up", traffic(1024, 2048, false), Usage{Bytes: 1024 * mb}, Overrides{}, at(1, 12, 0), true, ReasonTraffic, 1024 * mb},
		{"weekend traffic limit", traffic(1024, 2048, false), Usage{Bytes: 1500 * mb}, Overrides{}, at(5, 12, 0), false, ReasonNone, 2048 * mb},
		{"traffic bonus", traffic(1024, 2048, false), Usage{Bytes: 1100 * mb}, Overrides{BonusMB: 500}, at(1, 12, 0), false, ReasonNone, 1524 * mb},
		{"time used up first", traffic(1024, 2048, true), Usage{Minutes: 120, Bytes: 2000 * mb}, Overrides{}, at(1, 12, 0), true, ReasonLimit, 1024 * mb},
		{"time left, traffic used up", traffic(1024, 2048, true), Usage{Minutes: 10, Bytes: 2000 * mb}, Overrides{}, at(1, 12, 0), true, ReasonTraffic, 1024 * mb},
		{"traffic wins over window", traffic(1024, 2048, false, win), Usage{Bytes: 2000 * mb}, Overrides{}, at(1, 23, 0), true, ReasonTraffic, 1024 * mb},
		{"only windows, no limits", onlyWindows(win), Usage{Minutes: 1000}, Overrides{}, at(1, 12, 0), false, ReasonNone, 0},
		{"only windows, outside", onlyWindows(win), Usage{}, Overrides{}, at(1, 23, 0), true, ReasonWindow, 0},
		{"unblock today lifts traffic limit", traffic(1024, 2048, false), Usage{Bytes: 5000 * mb}, Overrides{UnblockToday: true}, at(1, 12, 0), false, ReasonNone, 1024 * mb},
		{"throttle without limits and windows: always", throttle(onlyWindows()), Usage{}, Overrides{}, at(1, 3, 0), true, ReasonAlways, 0},
		{"throttle always, unblock today", throttle(onlyWindows()), Usage{}, Overrides{UnblockToday: true}, at(1, 3, 0), false, ReasonNone, 0},
		{"throttle in window", throttle(onlyWindows(win)), Usage{}, Overrides{}, at(1, 12, 0), false, ReasonNone, 0},
		{"throttle outside window", throttle(onlyWindows(win)), Usage{}, Overrides{}, at(1, 23, 0), true, ReasonWindow, 0},
		{"throttle after traffic limit", throttle(traffic(1024, 2048, false)), Usage{Bytes: 1024 * mb}, Overrides{}, at(1, 12, 0), true, ReasonTraffic, 1024 * mb},
		{"block rule without limits and windows: always", onlyWindows(), Usage{}, Overrides{}, at(1, 12, 0), true, ReasonAlways, 0},
		{"block always, unblock today", onlyWindows(), Usage{}, Overrides{UnblockToday: true}, at(1, 12, 0), false, ReasonNone, 0},
		{"block always, block now is manual", onlyWindows(), Usage{}, Overrides{BlockNow: true}, at(1, 12, 0), true, ReasonManual, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := Evaluate(tt.r, tt.u, tt.ov, tt.now, false)
			if d.Blocked != tt.wantBlock || d.Reason != tt.wantReason || d.LimitBytes != tt.wantLimit {
				t.Errorf("got blocked=%v reason=%q limit=%d; want %v %q %d", d.Blocked, d.Reason, d.LimitBytes, tt.wantBlock, tt.wantReason, tt.wantLimit)
			}
			if d.HasTrafficLimit != (tt.r.LimitMB != nil) || d.HasTimeLimit != (tt.r.LimitMin != nil) {
				t.Errorf("has limits: time %v traffic %v", d.HasTimeLimit, d.HasTrafficLimit)
			}
			if d.HasTrafficLimit && d.RemainingBytes != max(0, d.LimitBytes-tt.u.Bytes) {
				t.Errorf("remaining bytes = %d", d.RemainingBytes)
			}
			if d.UsedBytes != tt.u.Bytes || d.Used != tt.u.Minutes {
				t.Errorf("used = %d min, %d bytes", d.Used, d.UsedBytes)
			}
		})
	}
}

func TestOverridesForOtherDayAreIgnored(t *testing.T) {
	ov := Overrides{Date: "2026-12-01", BonusMin: 30, BlockNow: true}
	if got := ov.For("2026-12-02"); got.BonusMin != 0 || got.BlockNow || got.Date != "2026-12-02" {
		t.Errorf("stale overrides leaked: %+v", got)
	}
	if got := ov.For("2026-12-01"); got.BonusMin != 30 {
		t.Errorf("same-day overrides lost: %+v", got)
	}
}

func nightRule(days ...string) store.Rule {
	return store.Rule{ID: "night", Name: "Ночь", Enabled: true, Group: "kids",
		ActiveWindows: []store.Window{{Days: days, From: "23:00", To: "07:00"}}}
}

func TestEvaluateScheduled(t *testing.T) {
	school := nightRule("sun", "mon", "tue", "wed", "thu") // nights before school days
	off := nightRule(allDays...)
	off.Enabled = false
	tests := []struct {
		name   string
		r      store.Rule
		ov     Overrides
		now    time.Time
		paused bool
		want   Reason
	}{
		{"day", school, Overrides{}, at(1, 12, 0), false, ReasonNone},
		{"before the start", school, Overrides{}, at(1, 22, 59), false, ReasonNone},
		{"start", school, Overrides{}, at(1, 23, 0), false, ReasonSchedule},
		{"after midnight", school, Overrides{}, at(2, 3, 0), false, ReasonSchedule},
		{"end", school, Overrides{}, at(2, 7, 0), false, ReasonNone},
		{"friday night is free", school, Overrides{}, at(4, 23, 30), false, ReasonNone},
		{"saturday before dawn is free", school, Overrides{}, at(5, 3, 0), false, ReasonNone},
		{"sunday night", school, Overrides{}, at(6, 23, 30), false, ReasonSchedule},
		{"use does not matter by day", school, Overrides{BonusMin: 5}, at(1, 12, 0), false, ReasonNone},
		{"block now by day", school, Overrides{BlockNow: true}, at(1, 12, 0), false, ReasonManual},
		{"allowed for a while", school, Overrides{AllowUntil: at(2, 1, 0).Unix()}, at(2, 0, 30), false, ReasonNone},
		{"paused", school, Overrides{}, at(1, 23, 30), true, ReasonNone},
		{"disabled", off, Overrides{}, at(1, 23, 30), false, ReasonNone},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := Evaluate(tt.r, Usage{Minutes: 1000}, tt.ov, tt.now, tt.paused)
			if d.Reason != tt.want || d.Blocked != (tt.want != ReasonNone) {
				t.Errorf("blocked=%v reason=%q, want %q", d.Blocked, d.Reason, tt.want)
			}
		})
	}
}

func TestNextChange(t *testing.T) {
	night := nightRule(allDays...).ActiveWindows
	tests := []struct {
		name string
		ws   []store.Window
		now  time.Time
		want time.Time
	}{
		{"no windows", nil, at(1, 12, 0), time.Time{}},
		{"start tonight", night, at(1, 12, 0), at(1, 23, 0)},
		{"end tomorrow", night, at(1, 23, 0), at(2, 7, 0)},
		{"end today", night, at(2, 3, 0), at(2, 7, 0)},
		{"next listed day", nightRule("sun").ActiveWindows, at(1, 12, 0), at(6, 23, 0)},
		{"a week away", []store.Window{{Days: []string{"tue"}, From: "10:00", To: "11:00"}}, at(1, 11, 0), at(8, 10, 0)},
		{"adjoining windows are one", []store.Window{{Days: allDays, From: "20:00", To: "24:00"}, {Days: allDays, From: "00:00", To: "06:00"}}, at(1, 21, 0), at(2, 6, 0)},
		{"always inside", []store.Window{{Days: allDays, From: "00:00", To: "24:00"}}, at(1, 12, 0), time.Time{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := NextChange(tt.ws, tt.now); !got.Equal(tt.want) {
				t.Errorf("NextChange = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestUnblock(t *testing.T) {
	roundTheClock := store.Rule{ActiveWindows: []store.Window{{Days: allDays, From: "00:00", To: "24:00"}}}
	tests := []struct {
		name string
		r    store.Rule
		now  time.Time
		want Overrides
	}{
		{"quota rule: end of the day", rule(), at(1, 23, 30), Overrides{BonusMin: 5, UnblockToday: true}},
		{"scheduled: end of the night, past midnight", nightRule(allDays...), at(1, 23, 30), Overrides{BonusMin: 5, AllowUntil: at(2, 7, 0).Unix()}},
		{"scheduled, by day: only the manual block goes", nightRule(allDays...), at(1, 12, 0), Overrides{BonusMin: 5}},
		{"scheduled round the clock: end of the day", roundTheClock, at(1, 12, 0), Overrides{BonusMin: 5, UnblockToday: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Unblock(tt.r, Overrides{BonusMin: 5, BlockNow: true}, tt.now); got != tt.want {
				t.Errorf("Unblock = %+v, want %+v", got, tt.want)
			}
		})
	}
}

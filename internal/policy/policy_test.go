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
		LimitMin: store.Limits{Weekday: 120, Weekend: 180}, Windows: windows}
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
			d := Evaluate(tt.r, tt.used, tt.ov, tt.now, tt.paused)
			if d.Blocked != tt.wantBlock || d.Reason != tt.wantReason || d.Limit != tt.wantLimit {
				t.Errorf("got blocked=%v reason=%q limit=%d; want %v %q %d", d.Blocked, d.Reason, d.Limit, tt.wantBlock, tt.wantReason, tt.wantLimit)
			}
			if d.Remaining != max(0, d.Limit-tt.used) {
				t.Errorf("remaining = %d", d.Remaining)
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

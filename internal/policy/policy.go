package policy

import (
	"strconv"
	"strings"
	"time"

	"github.com/diaskooo/app-quota-keenetic/internal/store"
)

// Reason explains why a rule is in force: its targets blocked or, for action "throttle", its devices slowed down.
type Reason string

const (
	ReasonNone    Reason = ""
	ReasonLimit   Reason = "limit"   // daily time quota used up
	ReasonTraffic Reason = "traffic" // daily traffic quota used up
	ReasonWindow  Reason = "window"  // outside allowed time windows
	ReasonManual  Reason = "manual"  // "block now" from the UI
	ReasonAlways  Reason = "always"  // rule without limits and windows: blocked (or slowed down) all the time
	// ReasonSchedule: a scheduled rule during its active windows.
	ReasonSchedule Reason = "schedule"
)

// Overrides are the parent's manual actions for one day (persisted by store).
type Overrides = store.Overrides

// Usage is a rule's consumption today.
type Usage struct {
	Minutes int
	Bytes   int64
}

// Decision is the evaluated state of a rule right now. Limits include today's bonus; the time or traffic
// fields are meaningful only when the rule has that limit (HasTimeLimit, HasTrafficLimit).
// Blocked means the rule is in force: for action "throttle" the devices are slowed down, not blocked.
type Decision struct {
	Blocked         bool   `json:"blocked"`
	Reason          Reason `json:"reason,omitempty"`
	HasTimeLimit    bool   `json:"has_time_limit"`
	Limit           int    `json:"limit_min"`
	Used            int    `json:"used_min"`
	Remaining       int    `json:"remaining_min"`
	HasTrafficLimit bool   `json:"has_traffic_limit"`
	LimitBytes      int64  `json:"limit_bytes"`
	UsedBytes       int64  `json:"used_bytes"`
	RemainingBytes  int64  `json:"remaining_bytes"`
	InWindow        bool   `json:"in_window"`
	// AllowedUntil is the end of "allow for N minutes" (unix seconds) while it lifts the rule; 0 otherwise.
	AllowedUntil int64 `json:"allowed_until,omitempty"`
}

func pick(l *store.Limits, day time.Weekday) (int, bool) {
	if l == nil {
		return 0, false
	}
	if day == time.Saturday || day == time.Sunday {
		return l.Weekend, true
	}
	return l.Weekday, true
}

// LimitFor returns the base time limit (minutes) for a local weekday; false if the rule has none.
func LimitFor(r store.Rule, day time.Weekday) (int, bool) { return pick(r.LimitMin, day) }

// TrafficLimitFor returns the base traffic limit (bytes) for a local weekday; false if the rule has none.
func TrafficLimitFor(r store.Rule, day time.Weekday) (int64, bool) {
	mb, ok := pick(r.LimitMB, day)
	return int64(mb) * store.MiB, ok
}

// Evaluate decides whether the rule's targets must be blocked at local time now.
// Precedence: service paused / rule disabled > unblock today > allow for N minutes > block now > time quota >
// traffic quota > always (rule without limits and windows) or schedule (active windows) > window.
func Evaluate(r store.Rule, u Usage, ov Overrides, now time.Time, paused bool) Decision {
	d := Decision{Used: u.Minutes, UsedBytes: u.Bytes, InWindow: InWindows(r.Windows, now)}
	if limit, ok := LimitFor(r, now.Weekday()); ok {
		d.HasTimeLimit, d.Limit = true, limit+ov.BonusMin
		d.Remaining = max(0, d.Limit-u.Minutes)
	}
	if limit, ok := TrafficLimitFor(r, now.Weekday()); ok {
		d.HasTrafficLimit, d.LimitBytes = true, limit+int64(ov.BonusMB)*store.MiB
		d.RemainingBytes = max(0, d.LimitBytes-u.Bytes)
	}
	switch {
	case paused || !r.Enabled:
		return d
	case ov.UnblockToday:
		return d
	case ov.Allowed(now.Unix()):
		d.AllowedUntil = ov.AllowUntil
		return d
	case ov.BlockNow:
		d.Blocked, d.Reason = true, ReasonManual
	case d.HasTimeLimit && u.Minutes >= d.Limit:
		d.Blocked, d.Reason = true, ReasonLimit
	case d.HasTrafficLimit && u.Bytes >= d.LimitBytes:
		d.Blocked, d.Reason = true, ReasonTraffic
	case r.Always():
		d.Blocked, d.Reason = true, ReasonAlways
	case r.Scheduled():
		if InWindows(r.ActiveWindows, now) {
			d.Blocked, d.Reason = true, ReasonSchedule
		}
	case !d.InWindow:
		d.Blocked, d.Reason = true, ReasonWindow
	}
	return d
}

// Unblock returns the overrides after "allow until the end": of the day, or, for a scheduled rule, of the active
// window running now, which may end after midnight. Outside its windows a scheduled rule can be in force only by
// "block now", so cancelling that is enough: the next window starts as usual.
func Unblock(r store.Rule, ov Overrides, now time.Time) Overrides {
	ov.BlockNow, ov.UnblockToday, ov.AllowUntil = false, false, 0
	if r.Scheduled() {
		if !InWindows(r.ActiveWindows, now) {
			return ov
		}
		if end := NextChange(r.ActiveWindows, now); !end.IsZero() {
			ov.AllowUntil = end.Unix()
			return ov
		}
	}
	ov.UnblockToday = true
	return ov
}

// NextChange returns the next moment after now when InWindows changes (adjoining and overlapping windows are one);
// zero if it never does.
func NextChange(ws []store.Window, now time.Time) time.Time {
	in := InWindows(ws, now)
	var next time.Time
	for _, w := range ws {
		for day := -1; day <= 8; day++ { // a window of yesterday may end today; a weekly edge is at most a week away
			for _, m := range []int{hhmm(w.From), hhmm(w.To)} {
				t := time.Date(now.Year(), now.Month(), now.Day()+day, 0, m, 0, 0, now.Location())
				if t.After(now) && (next.IsZero() || t.Before(next)) && InWindows(ws, t) != in {
					next = t
				}
			}
		}
	}
	return next
}

var dayIndex = map[string]time.Weekday{
	"sun": time.Sunday, "mon": time.Monday, "tue": time.Tuesday, "wed": time.Wednesday,
	"thu": time.Thursday, "fri": time.Friday, "sat": time.Saturday,
}

// InWindows reports whether local time now falls in any window. No windows means "allowed all day".
// A window with to <= from crosses midnight and belongs to the day it starts on.
func InWindows(ws []store.Window, now time.Time) bool {
	if len(ws) == 0 {
		return true
	}
	m := now.Hour()*60 + now.Minute()
	today := now.Weekday()
	yesterday := (today + 6) % 7
	for _, w := range ws {
		from, to := hhmm(w.From), hhmm(w.To)
		if to > from {
			if hasDay(w.Days, today) && m >= from && m < to {
				return true
			}
			continue
		}
		// crosses midnight: [from, 24:00) on a listed day, [00:00, to) on the day after a listed day
		if (hasDay(w.Days, today) && m >= from) || (hasDay(w.Days, yesterday) && m < to) {
			return true
		}
	}
	return false
}

func hasDay(days []string, d time.Weekday) bool {
	for _, s := range days {
		if dayIndex[s] == d {
			return true
		}
	}
	return false
}

// hhmm parses "HH:MM" (validated by store) into minutes since midnight; "24:00" = 1440.
func hhmm(s string) int {
	h, m, _ := strings.Cut(s, ":")
	hi, _ := strconv.Atoi(h)
	mi, _ := strconv.Atoi(m)
	return hi*60 + mi
}

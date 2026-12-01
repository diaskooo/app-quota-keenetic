package policy

import (
	"strconv"
	"strings"
	"time"

	"github.com/diaskooo/app-quota-keenetic/internal/store"
)

// Reason explains why a rule's targets are blocked.
type Reason string

const (
	ReasonNone   Reason = ""
	ReasonLimit  Reason = "limit"  // daily quota used up
	ReasonWindow Reason = "window" // outside allowed time windows
	ReasonManual Reason = "manual" // "block now" from the UI
)

// Overrides are the parent's manual actions for one day (persisted by store).
type Overrides = store.Overrides

// Decision is the evaluated state of a rule right now.
type Decision struct {
	Blocked   bool   `json:"blocked"`
	Reason    Reason `json:"reason,omitempty"`
	Limit     int    `json:"limit_min"` // today's limit including bonus
	Used      int    `json:"used_min"`
	Remaining int    `json:"remaining_min"`
	InWindow  bool   `json:"in_window"`
}

// LimitFor returns the base limit for a local weekday.
func LimitFor(r store.Rule, day time.Weekday) int {
	if day == time.Saturday || day == time.Sunday {
		return r.LimitMin.Weekend
	}
	return r.LimitMin.Weekday
}

// Evaluate decides whether the rule's targets must be blocked at local time now.
// Precedence: service paused / rule disabled > unblock today > block now > quota or window.
func Evaluate(r store.Rule, used int, ov Overrides, now time.Time, paused bool) Decision {
	limit := LimitFor(r, now.Weekday()) + ov.BonusMin
	d := Decision{Limit: limit, Used: used, Remaining: max(0, limit-used), InWindow: InWindows(r.Windows, now)}
	switch {
	case paused || !r.Enabled:
		return d
	case ov.UnblockToday:
		return d
	case ov.BlockNow:
		d.Blocked, d.Reason = true, ReasonManual
	case used >= limit:
		d.Blocked, d.Reason = true, ReasonLimit
	case !d.InWindow:
		d.Blocked, d.Reason = true, ReasonWindow
	}
	return d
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

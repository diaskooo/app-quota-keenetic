package service

import (
	"slices"
	"sort"
	"time"

	"github.com/diaskooo/app-quota-keenetic/internal/policy"
	"github.com/diaskooo/app-quota-keenetic/internal/store"
	"github.com/diaskooo/app-quota-keenetic/internal/usage"
)

// Journal is the log of rules and IntelliQoS schedule entries coming into force and lifted, for the UI.
type Journal struct {
	Days    int                  `json:"days"`
	Entries []store.JournalEntry `json:"entries"` // newest first
}

// Journal returns the entries of the last store.JournalDays, newest first.
func (s *Service) Journal() Journal {
	s.mu.Lock()
	defer s.mu.Unlock()
	cutoff := s.now().Unix() - store.JournalDays*24*3600
	out := make([]store.JournalEntry, 0, len(s.st.Journal))
	for _, e := range slices.Backward(s.st.Journal) {
		if e.At >= cutoff {
			out = append(out, e)
		}
	}
	return Journal{Days: store.JournalDays, Entries: out}
}

// journalLocked logs what changed since the last cycle: a rule in force (its targets blocked or devices slowed
// down) and the reason why, an IntelliQoS entry in its window and its priority. It follows the decisions, so in
// dry-run the entries are marked as not applied.
func (s *Service) journalLocked(now time.Time, decisions map[string]policy.Decision, qos map[string]int) {
	at := now.Unix()
	dry := s.modeLocked() != ModeRun
	add := func(e store.JournalEntry) {
		e.At, e.DryRun = at, dry
		s.st.AddJournal(e)
		s.dirty = true
	}

	for _, r := range s.cfg.Rules {
		d := decisions[r.ID]
		prev, was := s.st.FiredRules[r.ID]
		e := store.JournalEntry{Kind: store.JournalRule, Rule: r.ID, Name: r.Name, Group: r.Group, Action: store.ActionBlock}
		if r.Throttles() {
			e.Action, e.Throttle = store.ActionThrottle, r.Throttle
		}
		switch reason := string(d.Reason); {
		case d.Blocked && !was:
			e.Event, e.Reason = store.JournalOn, reason
			add(e)
			s.st.FiredRules[r.ID] = store.Firing{Reason: reason, Name: r.Name, Group: r.Group, Since: at}
		case d.Blocked && prev.Reason != reason:
			e.Event, e.Reason, e.Prev = store.JournalChange, reason, prev.Reason
			add(e)
			prev.Reason, prev.Name, prev.Group = reason, r.Name, r.Group
			s.st.FiredRules[r.ID] = prev
		case !d.Blocked && was:
			e.Event, e.Prev, e.Since = store.JournalOff, prev.Reason, prev.Since
			e.Cause = s.ruleOffCauseLocked(r, prev, now)
			add(e)
			delete(s.st.FiredRules, r.ID)
		}
	}
	for _, id := range sortedKeys(s.st.FiredRules) {
		if slices.ContainsFunc(s.cfg.Rules, func(r store.Rule) bool { return r.ID == id }) {
			continue
		}
		prev := s.st.FiredRules[id]
		add(store.JournalEntry{Kind: store.JournalRule, Event: store.JournalOff, Rule: id, Name: prev.Name, Group: prev.Group,
			Prev: prev.Reason, Since: prev.Since, Cause: store.CauseDeleted})
		delete(s.st.FiredRules, id)
	}

	cats := map[string]store.QoSEntry{}
	for _, q := range s.cfg.QoS {
		cats[q.Category] = q
	}
	for _, c := range sortedKeys(cats) {
		cur := qos[c]
		prev, was := s.st.FiredQoS[c]
		e := store.JournalEntry{Kind: store.JournalQoS, Category: c, Priority: cur}
		switch {
		case cur > 0 && !was:
			e.Event = store.JournalOn
			add(e)
			s.st.FiredQoS[c] = store.Firing{Priority: cur, Since: at}
		case cur > 0 && prev.Priority != cur:
			e.Event, e.PrevPrio = store.JournalChange, prev.Priority
			add(e)
			prev.Priority = cur
			s.st.FiredQoS[c] = prev
		}
	}
	for _, c := range sortedKeys(s.st.FiredQoS) {
		if qos[c] > 0 {
			continue
		}
		prev := s.st.FiredQoS[c]
		q, ok := cats[c]
		cause := store.CauseWindow
		switch {
		case !ok:
			cause = store.CauseDeleted
		case s.st.Paused || !s.cfg.Enabled || s.st.Uninstalled:
			cause = store.CausePaused
		case !q.Enabled:
			cause = store.CauseDisabled
		}
		add(store.JournalEntry{Kind: store.JournalQoS, Event: store.JournalOff, Category: c, PrevPrio: prev.Priority,
			Since: prev.Since, Cause: cause})
		delete(s.st.FiredQoS, c)
	}
}

// ruleOffCauseLocked tells why a rule that was in force (for prev.Reason) is no longer.
func (s *Service) ruleOffCauseLocked(r store.Rule, prev store.Firing, now time.Time) string {
	date, _, _ := usage.Day(now, s.zone)
	ov := s.st.Overrides[r.ID].For(date)
	switch {
	case s.st.Paused || !s.cfg.Enabled || s.st.Uninstalled:
		return store.CausePaused
	case !r.Enabled:
		return store.CauseDisabled
	case ov.UnblockToday:
		return store.CauseUnblock
	case ov.Allowed(now.Unix()):
		return store.CauseAllow
	}
	sinceDate, _, _ := usage.Day(time.Unix(prev.Since, 0), s.zone)
	newDay := sinceDate != date
	switch policy.Reason(prev.Reason) {
	case policy.ReasonWindow:
		return store.CauseWindow
	case policy.ReasonSchedule:
		if r.Scheduled() {
			return store.CauseSchedule
		}
		return store.CauseChanged
	case policy.ReasonLimit, policy.ReasonTraffic:
		if newDay {
			return store.CauseDay
		}
		return store.CauseLimit
	case policy.ReasonManual:
		if newDay {
			return store.CauseDay
		}
		return store.CauseCancel
	}
	return store.CauseChanged
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

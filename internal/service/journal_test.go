package service

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/diaskooo/app-quota-keenetic/internal/store"
)

// describe is an entry in short form: "01 22:00 youtube on window", "02 07:00 youtube off window since 01 22:00".
func describe(e store.JournalEntry) string {
	ts := func(u int64) string { return time.Unix(u, 0).In(zone).Format("02 15:04") }
	key := e.Rule
	if e.Kind == store.JournalQoS {
		key = "qos:" + e.Category
	}
	parts := []string{ts(e.At), key, e.Event}
	switch {
	case e.Kind == store.JournalQoS && e.Event != store.JournalOff:
		parts = append(parts, fmt.Sprint(e.Priority))
	case e.Event != store.JournalOff:
		parts = append(parts, e.Reason)
	}
	if e.Event == store.JournalChange {
		if e.Kind == store.JournalQoS {
			parts = append(parts, fmt.Sprintf("(was %d)", e.PrevPrio))
		} else {
			parts = append(parts, "(was "+e.Prev+")")
		}
	}
	if e.Event == store.JournalOff {
		parts = append(parts, e.Cause, "since", ts(e.Since))
	}
	if e.DryRun {
		parts = append(parts, "dry-run")
	}
	return strings.Join(parts, " ")
}

// journal is the service's journal, oldest first, in short form.
func journal(s *Service) []string {
	j := s.Journal()
	out := []string{}
	for _, e := range slices.Backward(j.Entries) {
		out = append(out, describe(e))
	}
	return out
}

func checkJournal(t *testing.T, s *Service, want ...string) {
	t.Helper()
	if got := journal(s); !slices.Equal(got, want) {
		t.Errorf("journal:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

func allDays(from, to string) []store.Window {
	return []store.Window{{Days: []string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"}, From: from, To: to}}
}

func TestJournalWindowOnceAcrossRestart(t *testing.T) {
	cfg := testConfig(t, tablet)
	cfg.Rules[0].Windows = allDays("07:00", "22:00")
	h := newHarnessMode(t, ModeRun, tue.Add(21*time.Hour+50*time.Minute), cfg, map[string]func(time.Time) bool{})
	h.runUntil(t, tue.Add(22*time.Hour+30*time.Minute), 5*time.Minute)
	if err := h.svc.Save(); err != nil {
		t.Fatal(err)
	}
	// a restart must not log the rule again: what is in force is kept in the state
	h.svc = h.newService(t, cfg, ModeRun)
	h.runUntil(t, tue.Add(23*time.Hour), 5*time.Minute)
	h.now = tue.Add(24*time.Hour + 6*time.Hour + 55*time.Minute)
	h.runUntil(t, tue.Add(24*time.Hour+7*time.Hour+10*time.Minute), 5*time.Minute)
	checkJournal(t, h.svc,
		"01 22:00 youtube on window",
		"02 07:00 youtube off window since 01 22:00")
}

func TestJournalLimitThenWindowThenMorning(t *testing.T) {
	cfg := limitConfig(t, 30, tablet)
	cfg.Rules[0].Windows = allDays("07:00", "23:30")
	h := newHarnessMode(t, ModeRun, tue.Add(21*time.Hour+55*time.Minute), cfg,
		map[string]func(time.Time) bool{tablet: between(tue, [2]string{"22:00", "23:00"})})
	h.runUntil(t, tue.Add(24*time.Hour+7*time.Hour+5*time.Minute), 5*time.Minute)
	// the used-up limit outranks the window; at midnight it is reset, but the night is outside the window
	checkJournal(t, h.svc,
		"01 22:30 youtube on limit",
		"02 00:00 youtube change window (was limit)",
		"02 07:00 youtube off window since 01 22:30")
}

func TestJournalCausesOfLifting(t *testing.T) {
	ctx := context.Background()
	h := newHarnessMode(t, ModeRun, tue.Add(9*time.Hour+55*time.Minute), limitConfig(t, 30, tablet),
		map[string]func(time.Time) bool{tablet: between(tue, [2]string{"10:00", "10:40"})})
	h.runUntil(t, tue.Add(10*time.Hour+40*time.Minute), 5*time.Minute)
	act := func(at string, f func() error) {
		t.Helper()
		d, _ := time.ParseDuration(at)
		h.now = tue.Add(d)
		if err := f(); err != nil {
			t.Fatal(err)
		}
		if err := h.svc.Apply(ctx); err != nil {
			t.Fatal(err)
		}
	}
	act("11h", func() error { return h.svc.Bonus("youtube", 30) })
	act("11h10m", func() error { return h.svc.BlockNow("youtube") })
	act("11h20m", func() error { return h.svc.UnblockToday("youtube") })
	act("11h30m", func() error { return h.svc.BlockNow("youtube") })
	act("11h40m", func() error { return h.svc.ResetOverrides("youtube") }) // the bonus goes too: limit again
	act("11h50m", func() error { h.svc.SetPaused(true); return nil })
	act("12h", func() error { h.svc.SetPaused(false); return nil })
	act("12h10m", func() error {
		cfg, rev := h.svc.Config()
		cfg.Rules[0].Enabled = false
		_, err := h.svc.UpdateConfig(marshal(t, cfg), rev)
		return err
	})
	act("12h20m", func() error {
		cfg, rev := h.svc.Config()
		cfg.Rules[0].Enabled = true
		_, err := h.svc.UpdateConfig(marshal(t, cfg), rev)
		return err
	})
	act("12h30m", func() error {
		cfg, rev := h.svc.Config()
		cfg.Rules = nil
		_, err := h.svc.UpdateConfig(marshal(t, cfg), rev)
		return err
	})
	checkJournal(t, h.svc,
		"01 10:30 youtube on limit",
		"01 11:00 youtube off limit since 01 10:30",
		"01 11:10 youtube on manual",
		"01 11:20 youtube off unblock since 01 11:10",
		"01 11:30 youtube on manual",
		"01 11:40 youtube change limit (was manual)",
		"01 11:50 youtube off paused since 01 11:30",
		"01 12:00 youtube on limit",
		"01 12:10 youtube off disabled since 01 12:00",
		"01 12:20 youtube on limit",
		"01 12:30 youtube off deleted since 01 12:20")
	if e := h.svc.Journal().Entries[0]; e.Name != "YouTube" || e.Group != "kids" {
		t.Errorf("a removed rule's entry keeps its name and group: %+v", e)
	}
}

func TestJournalNewDayLiftsLimit(t *testing.T) {
	h := newHarnessMode(t, ModeRun, tue.Add(22*time.Hour+55*time.Minute), limitConfig(t, 30, tablet),
		map[string]func(time.Time) bool{tablet: between(tue, [2]string{"23:00", "23:50"})})
	h.runUntil(t, tue.Add(24*time.Hour+5*time.Minute), 5*time.Minute)
	checkJournal(t, h.svc,
		"01 23:30 youtube on limit",
		"02 00:00 youtube off day since 01 23:30")
}

func TestJournalQoSWindowAndDryRun(t *testing.T) {
	for _, mode := range []string{ModeRun, ModeDryRun} {
		t.Run(mode, func(t *testing.T) {
			h := newQoSHarness(t, mode, tue.Add(8*time.Hour+55*time.Minute), ownerOrder)
			h.runUntil(t, tue.Add(18*time.Hour+5*time.Minute), 5*time.Minute)
			want := []string{"01 09:00 qos:streaming on 7", "01 18:00 qos:streaming off window since 01 09:00"}
			if mode == ModeDryRun {
				for i := range want {
					want[i] += " dry-run"
				}
			}
			checkJournal(t, h.svc, want...)
		})
	}
}

func TestJournalKeepsSevenDays(t *testing.T) {
	cfg := testConfig(t, tablet)
	cfg.Rules[0].Windows = allDays("07:00", "22:00")
	h := newHarnessMode(t, ModeRun, tue.Add(21*time.Hour+55*time.Minute), cfg, map[string]func(time.Time) bool{})
	for day := range 9 {
		base := tue.AddDate(0, 0, day)
		for _, at := range []time.Duration{7 * time.Hour, 22 * time.Hour} {
			h.now = base.Add(at)
			h.step(t, 0)
		}
	}
	// the last entry is at 22:00 on the 9th day (Dec 9); entries before 22:00 Dec 2 are gone
	got := journal(h.svc)
	if len(got) == 0 || got[0] != "02 22:00 youtube on window" || got[len(got)-1] != "09 22:00 youtube on window" {
		t.Errorf("journal: %q", got)
	}
	if err := h.svc.Save(); err != nil {
		t.Fatal(err)
	}
	st, err := store.LoadState(h.paths.State)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Journal) != len(got) {
		t.Errorf("state keeps %d entries, the API shows %d: old entries are not pruned", len(st.Journal), len(got))
	}
}

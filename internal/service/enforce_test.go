package service

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/diaskooo/app-quota-keenetic/internal/policy"
	"github.com/diaskooo/app-quota-keenetic/internal/router"
	"github.com/diaskooo/app-quota-keenetic/internal/store"
)

var tue = time.Date(2026, 12, 1, 0, 0, 0, 0, zone) // Tuesday

func limitConfig(t *testing.T, limit int, hosts ...string) *store.Config {
	t.Helper()
	c := testConfig(t, hosts...)
	c.Rules[0].LimitMin = &store.Limits{Weekday: limit, Weekend: limit}
	return c
}

func (h *harness) step(t *testing.T, d time.Duration) {
	t.Helper()
	h.now = h.now.Add(d)
	if err := h.svc.Cycle(context.Background()); err != nil {
		t.Fatalf("cycle at %s: %v", h.now, err)
	}
}

func hasManaged(fc router.FilterConfig) bool {
	for name := range fc.Profiles {
		if strings.HasPrefix(name, "aq_") {
			return true
		}
	}
	return false
}

func TestRunBlocksWhenLimitReachedAndStopsCounting(t *testing.T) {
	h := newHarnessMode(t, ModeRun, tue.Add(9*time.Hour+55*time.Minute), limitConfig(t, 30, tablet),
		map[string]func(time.Time) bool{tablet: between(tue, [2]string{"10:00", "11:30"})})
	if err := h.svc.Cycle(context.Background()); err != nil {
		t.Fatal(err)
	}
	var blockedAt time.Time
	for h.now.Before(tue.Add(12 * time.Hour)) {
		h.step(t, 5*time.Minute)
		if blockedAt.IsZero() && h.r.blocks(tablet) {
			blockedAt = h.now
		}
	}
	// limit is used up at 10:30; the 10:30 bucket closes at 10:31 -> first poll after that is 10:35
	if blockedAt.IsZero() || blockedAt.After(tue.Add(10*time.Hour+36*time.Minute)) {
		t.Fatalf("blocked at %v, want by 10:36 (poll + 1 min after the limit)", blockedAt)
	}
	rs := ruleStatus(t, h.svc.Status(), "youtube")
	// the simulated router keeps reporting traffic while blocked (dropped retries): it must not be counted
	if rs.Used < 30 || rs.Used > 32 || !rs.Blocked || rs.Reason != policy.ReasonLimit {
		t.Errorf("used=%d blocked=%v reason=%q; want ~30, blocked by limit", rs.Used, rs.Blocked, rs.Reason)
	}
	if p := h.r.filter.Profiles["aq_020000000a01"]; p == nil || !slices.Equal(p.Applications, []string{"youtube"}) {
		t.Errorf("managed profile = %+v, want only youtube", p)
	}
	ownProfilesUntouched(t, h.r.filter)
	if h.r.saves == 0 {
		t.Error("router configuration never saved")
	}
}

func TestMidnightLiftsLimitBlock(t *testing.T) {
	h := newHarnessMode(t, ModeRun, tue.Add(22*time.Hour+55*time.Minute), limitConfig(t, 30, tablet),
		map[string]func(time.Time) bool{tablet: between(tue, [2]string{"23:00", "23:50"})})
	h.runUntil(t, tue.Add(23*time.Hour+55*time.Minute), 5*time.Minute)
	if !h.r.blocks(tablet) {
		t.Fatal("not blocked before midnight")
	}
	h.runUntil(t, tue.Add(24*time.Hour+5*time.Minute), 5*time.Minute)
	if h.r.blocks(tablet) {
		t.Error("still blocked after midnight")
	}
	if got := ruleStatus(t, h.svc.Status(), "youtube"); got.Used != 0 || got.Blocked {
		t.Errorf("new day status = %+v", got)
	}
	ownProfilesUntouched(t, h.r.filter)
	if hasManaged(h.r.filter) {
		t.Error("managed profile kept although nothing is blocked")
	}
}

func TestWindowBlocksOutsideAllowedHours(t *testing.T) {
	cfg := testConfig(t, tablet)
	cfg.Rules[0].Windows = []store.Window{{Days: []string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"}, From: "07:00", To: "22:00"}}
	h := newHarnessMode(t, ModeRun, tue.Add(21*time.Hour+55*time.Minute), cfg, map[string]func(time.Time) bool{tablet: func(time.Time) bool { return false }})
	h.step(t, 0)
	if h.r.blocks(tablet) {
		t.Fatal("blocked inside the window")
	}
	h.step(t, 5*time.Minute) // 22:00
	if !h.r.blocks(tablet) || ruleStatus(t, h.svc.Status(), "youtube").Reason != policy.ReasonWindow {
		t.Fatal("not blocked at 22:00 by window")
	}
	h.now = tue.Add(24*time.Hour + 7*time.Hour) // Wednesday 07:00
	h.step(t, 0)
	if h.r.blocks(tablet) {
		t.Error("still blocked at 07:00 next day")
	}
}

func TestManualActionsApplyWithoutPolling(t *testing.T) {
	h := newHarnessMode(t, ModeRun, tue.Add(9*time.Hour+55*time.Minute), limitConfig(t, 30, tablet),
		map[string]func(time.Time) bool{tablet: between(tue, [2]string{"10:00", "10:40"})})
	h.runUntil(t, tue.Add(10*time.Hour+45*time.Minute), 5*time.Minute)
	if !h.r.blocks(tablet) {
		t.Fatal("precondition: blocked by limit")
	}
	ctx := context.Background()
	queriesBefore := len(h.r.queries)

	if err := h.svc.Bonus("youtube", 30); err != nil {
		t.Fatal(err)
	}
	if err := h.svc.Apply(ctx); err != nil {
		t.Fatal(err)
	}
	if h.r.blocks(tablet) {
		t.Error("bonus did not unblock")
	}
	if got := ruleStatus(t, h.svc.Status(), "youtube"); got.Limit != 60 || got.Overrides.BonusMin != 30 {
		t.Errorf("after bonus: %+v", got)
	}

	h.svc.BlockNow("youtube")
	h.svc.Apply(ctx)
	if !h.r.blocks(tablet) || ruleStatus(t, h.svc.Status(), "youtube").Reason != policy.ReasonManual {
		t.Error("block now did not block")
	}

	h.svc.UnblockToday("youtube")
	h.svc.Apply(ctx)
	if h.r.blocks(tablet) {
		t.Error("unblock today did not unblock")
	}
	if len(h.r.queries) != queriesBefore {
		t.Error("manual actions must not read rrd history")
	}
	if err := h.svc.Bonus("nope", 10); err != ErrUnknownRule {
		t.Errorf("unknown rule: err = %v", err)
	}

	// next day the overrides are gone
	h.now = tue.Add(24*time.Hour + 9*time.Hour)
	h.step(t, 0)
	if ov := ruleStatus(t, h.svc.Status(), "youtube").Overrides; ov.BonusMin != 0 || ov.UnblockToday {
		t.Errorf("overrides leaked into the next day: %+v", ov)
	}
}

// The page applies an action within its request; when the browser drops the request (page reloaded) the
// action is still enforced and no poll error is shown.
func TestApplyOutlivesCancelledRequest(t *testing.T) {
	h := newHarnessMode(t, ModeRun, tue.Add(9*time.Hour+55*time.Minute), limitConfig(t, 30, tablet),
		map[string]func(time.Time) bool{tablet: between(tue, [2]string{"10:00", "10:40"})})
	h.runUntil(t, tue.Add(10*time.Hour+45*time.Minute), 5*time.Minute)
	if !h.r.blocks(tablet) {
		t.Fatal("precondition: blocked by limit")
	}
	if err := h.svc.Bonus("youtube", 30); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := h.svc.Apply(ctx); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if h.r.blocks(tablet) {
		t.Error("bonus was not enforced")
	}
	if st := h.svc.Status(); st.LastError != "" {
		t.Errorf("LastError = %q, want empty", st.LastError)
	}
}

func TestPauseLiftsQuotaBlocksButKeepsBase(t *testing.T) {
	h := newHarnessMode(t, ModeRun, tue.Add(9*time.Hour+55*time.Minute), limitConfig(t, 10, tablet),
		map[string]func(time.Time) bool{tablet: between(tue, [2]string{"10:00", "11:00"})})
	h.runUntil(t, tue.Add(10*time.Hour+30*time.Minute), 5*time.Minute)
	if !h.r.blocks(tablet) {
		t.Fatal("precondition: blocked")
	}
	h.svc.SetPaused(true)
	h.svc.Apply(context.Background())
	if h.r.blocks(tablet) {
		t.Error("paused service still blocks")
	}
	ownProfilesUntouched(t, h.r.filter)
	st := h.svc.Status()
	if !st.Paused {
		t.Error("status does not show paused")
	}
	used := ruleStatus(t, st, "youtube").Used
	h.runUntil(t, tue.Add(10*time.Hour+50*time.Minute), 5*time.Minute)
	if ruleStatus(t, h.svc.Status(), "youtube").Used <= used {
		t.Error("accounting stopped while paused")
	}
}

func TestUninstallRestoresOriginalAndStopsEnrolling(t *testing.T) {
	h := newHarnessMode(t, ModeRun, tue.Add(9*time.Hour+55*time.Minute), limitConfig(t, 10, tablet, phone),
		map[string]func(time.Time) bool{tablet: between(tue, [2]string{"10:00", "11:00"}), phone: between(tue, [2]string{"10:00", "11:00"})})
	h.runUntil(t, tue.Add(10*time.Hour+30*time.Minute), 5*time.Minute)
	if !h.r.blocks(tablet) || !h.r.blocks(phone) {
		t.Fatal("precondition: both blocked")
	}
	if err := h.svc.Uninstall(context.Background()); err != nil {
		t.Fatal(err)
	}
	assertRestored(t, h.r.filter)

	execs := len(h.r.execs)
	h.runUntil(t, tue.Add(11*time.Hour), 5*time.Minute) // the loop keeps running: must not enroll again
	if len(h.r.execs) != execs || hasManaged(h.r.filter) {
		t.Error("service re-enrolled hosts after uninstall")
	}
	if err := h.svc.Uninstall(context.Background()); err != nil || len(h.r.execs) != execs {
		t.Errorf("second uninstall not idempotent: err=%v execs=%d", err, len(h.r.execs)-execs)
	}
	if !h.svc.Status().Uninstalled {
		t.Error("status does not show uninstalled")
	}
}

// A removal the router refused leaves the service enforcing: uninstall.sh and prerm suggest starting it again.
func TestFailedUninstallKeepsEnforcing(t *testing.T) {
	h := newHarnessMode(t, ModeRun, tue.Add(9*time.Hour+55*time.Minute), limitConfig(t, 10, tablet),
		map[string]func(time.Time) bool{tablet: between(tue, [2]string{"10:00", "11:00"})})
	h.runUntil(t, tue.Add(10*time.Hour+20*time.Minute), 5*time.Minute)
	if !h.r.blocks(tablet) {
		t.Fatal("precondition: blocked")
	}
	h.r.failExec["no ntce filter profile aq_020000000a01"] = true
	if err := h.svc.Uninstall(context.Background()); err == nil {
		t.Fatal("uninstall reported success although the router refused a command")
	}
	if h.svc.Status().Uninstalled {
		t.Error("status shows uninstalled after a failed removal")
	}
	// the init script stops the service before uninstall: the next start must block as before
	delete(h.r.failExec, "no ntce filter profile aq_020000000a01")
	h.svc = h.newService(t, limitConfig(t, 10, tablet), ModeRun)
	h.step(t, 5*time.Minute)
	if !h.r.blocks(tablet) {
		t.Error("service restarted after a failed removal does not block")
	}
}

func assertRestored(t *testing.T, fc router.FilterConfig) {
	t.Helper()
	if !slices.Equal(fc.Hosts[tablet], []string{"ntce-profile0"}) {
		t.Errorf("tablet profiles = %v, want [ntce-profile0]", fc.Hosts[tablet])
	}
	if p, ok := fc.Hosts[phone]; ok {
		t.Errorf("phone assigned to %v, want unassigned", p)
	}
	if hasManaged(fc) {
		t.Error("managed profiles left on the router")
	}
}

// ownProfilesUntouched: the user's TikTok profile and its assignments are never changed by appquota.
func ownProfilesUntouched(t *testing.T, fc router.FilterConfig) {
	t.Helper()
	want := homeFilter()
	if p := fc.Profiles["ntce-profile0"]; p == nil || !slices.Equal(p.Applications, want.Profiles["ntce-profile0"].Applications) || !p.Enabled {
		t.Errorf("ntce-profile0 changed: %+v", p)
	}
	if !fc.HasHostProfile(tablet, "ntce-profile0") || fc.Interfaces["Home"] != "ntce-profile0" {
		t.Errorf("own assignments changed: hosts=%v interfaces=%v", fc.Hosts, fc.Interfaces)
	}
}

func TestUninstallAfterStateLoss(t *testing.T) {
	h := newHarnessMode(t, ModeRun, tue.Add(9*time.Hour+55*time.Minute), limitConfig(t, 10, tablet),
		map[string]func(time.Time) bool{tablet: between(tue, [2]string{"10:00", "11:00"})})
	h.runUntil(t, tue.Add(10*time.Hour+20*time.Minute), 5*time.Minute)
	if !h.r.blocks(tablet) {
		t.Fatal("precondition: blocked")
	}
	// crash: no Save(), state lost; a new process starts the next day
	os.Remove(h.paths.State)
	h.now = tue.Add(24*time.Hour + 9*time.Hour)
	svc2 := h.newService(t, limitConfig(t, 10, tablet), ModeRun)
	if err := svc2.Uninstall(context.Background()); err != nil {
		t.Fatal(err)
	}
	assertRestored(t, h.r.filter)
}

func TestUninstallWithDifferentConfigRemovesAllManaged(t *testing.T) {
	h := newHarnessMode(t, ModeRun, tue.Add(9*time.Hour+55*time.Minute), limitConfig(t, 10, tablet, phone),
		map[string]func(time.Time) bool{tablet: between(tue, [2]string{"10:00", "11:00"}), phone: between(tue, [2]string{"10:00", "11:00"})})
	h.runUntil(t, tue.Add(10*time.Hour+30*time.Minute), 5*time.Minute)
	os.Remove(h.paths.State)
	// the config no longer mentions the phone: its managed profile must still be removed
	svc2 := h.newService(t, limitConfig(t, 10, tablet), ModeRun)
	if err := svc2.Uninstall(context.Background()); err != nil {
		t.Fatal(err)
	}
	assertRestored(t, h.r.filter)
}

func TestHostRemovedFromGroupIsRestored(t *testing.T) {
	h := newHarnessMode(t, ModeRun, tue.Add(9*time.Hour+55*time.Minute), limitConfig(t, 10, tablet, phone),
		map[string]func(time.Time) bool{tablet: between(tue, [2]string{"10:00", "11:00"}), phone: between(tue, [2]string{"10:00", "11:00"})})
	h.runUntil(t, tue.Add(10*time.Hour+30*time.Minute), 5*time.Minute)
	if err := h.svc.Save(); err != nil {
		t.Fatal(err)
	}
	// the parent removes the phone from the group
	h.svc = h.newService(t, limitConfig(t, 10, tablet), ModeRun)
	h.step(t, 5*time.Minute)
	if _, ok := h.r.filter.Hosts[phone]; ok {
		t.Errorf("removed phone still assigned to %q", h.r.filter.Hosts[phone])
	}
	if h.r.filter.Profiles["aq_020000000ae1"] != nil {
		t.Error("phone's managed profile not removed")
	}
	if !h.r.blocks(tablet) {
		t.Error("tablet must stay blocked")
	}
	ownProfilesUntouched(t, h.r.filter)
}

func TestDryRunNeverTouchesRouter(t *testing.T) {
	h := newHarness(t, tue.Add(9*time.Hour+55*time.Minute), limitConfig(t, 10, tablet),
		map[string]func(time.Time) bool{tablet: between(tue, [2]string{"10:00", "11:00"})})
	h.runUntil(t, tue.Add(10*time.Hour+30*time.Minute), 5*time.Minute)
	if len(h.r.execs) != 0 {
		t.Fatalf("dry-run executed commands: %v", h.r.execs)
	}
	st := h.svc.Status()
	if len(st.Pending) == 0 || !slices.ContainsFunc(st.Pending, func(c string) bool { return strings.HasSuffix(c, "application youtube") }) {
		t.Errorf("pending commands = %v, want the youtube block", st.Pending)
	}
	if !ruleStatus(t, st, "youtube").Blocked {
		t.Error("dry-run status must still show the decision")
	}
}

func TestFailedExecIsRetriedAndNotRecordedAsBlocked(t *testing.T) {
	h := newHarnessMode(t, ModeRun, tue.Add(9*time.Hour+55*time.Minute), limitConfig(t, 10, tablet),
		map[string]func(time.Time) bool{tablet: between(tue, [2]string{"10:00", "11:00"})})
	h.r.failExec["ntce filter assign host "+tablet+" aq_020000000a01"] = true
	h.runUntil(t, tue.Add(10*time.Hour+20*time.Minute), 5*time.Minute)
	if h.r.blocks(tablet) {
		t.Fatal("assignment failed, yet blocked")
	}
	if h.svc.Status().EnforceError == "" {
		t.Error("enforce error not reported")
	}
	usedWhileFailing := ruleStatus(t, h.svc.Status(), "youtube").Used
	delete(h.r.failExec, "ntce filter assign host "+tablet+" aq_020000000a01")
	h.step(t, 5*time.Minute)
	if !h.r.blocks(tablet) || h.svc.Status().EnforceError != "" {
		t.Error("not recovered on the next cycle")
	}
	if usedWhileFailing < 15 {
		t.Errorf("minutes while the block was not in effect must count: used=%d", usedWhileFailing)
	}
}

// A command the router keeps refusing for one rule (its application left the NTCE database) must not stop the
// accounting of another rule on the same host, nor save the router configuration every cycle.
func TestFailingRuleDoesNotBreakOthers(t *testing.T) {
	cfg := limitConfig(t, 30, tablet)
	cfg.Rules = append(cfg.Rules, store.Rule{ID: "gone", Name: "Gone", Enabled: true, Group: "kids",
		Targets: []store.Target{{Kind: router.KindApplication, ID: 9999, Short: "goneapp"}},
		Windows: []store.Window{{Days: []string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"}, From: "03:00", To: "04:00"}}})
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	h := newHarnessMode(t, ModeRun, tue.Add(9*time.Hour+55*time.Minute), cfg,
		map[string]func(time.Time) bool{tablet: between(tue, [2]string{"10:00", "11:30"})})
	h.r.failExec["ntce filter profile aq_020000000a01 application goneapp"] = true
	h.runUntil(t, tue.Add(11*time.Hour), 5*time.Minute)

	if !h.r.blocks(tablet) {
		t.Fatal("youtube not blocked")
	}
	if h.svc.Status().EnforceError == "" {
		t.Error("the failing command is not reported")
	}
	saves := h.r.saves
	h.runUntil(t, tue.Add(12*time.Hour), 5*time.Minute)
	// the router keeps reporting traffic while blocked (dropped retries): it must not be counted
	if used := ruleStatus(t, h.svc.Status(), "youtube").Used; used < 30 || used > 32 {
		t.Errorf("youtube used = %d, want ~30: minutes while blocked were counted", used)
	}
	if h.r.saves != saves {
		t.Errorf("configuration saved %d times while only the failing command was retried", h.r.saves-saves)
	}
	if last := h.r.execs[len(h.r.execs)-1]; !slices.Equal(last, []string{"ntce filter profile aq_020000000a01 application goneapp"}) {
		t.Errorf("last batch = %q, want only the failing command retried", last)
	}
}

func TestNTCEAutorecoverAtMostHourly(t *testing.T) {
	cfg := testConfig(t, tablet)
	cfg.NTCEAutorecover = true
	h := newHarnessMode(t, ModeRun, tue.Add(10*time.Hour), cfg, map[string]func(time.Time) bool{tablet: func(time.Time) bool { return false }})
	count := func() int {
		n := 0
		for _, b := range h.r.execs {
			if slices.Contains(b, "service ntce") {
				n++
			}
		}
		return n
	}
	h.r.ntceOff = true
	h.step(t, 0)
	if count() != 1 || h.r.ntceOff {
		t.Fatalf("first recovery: count=%d off=%v", count(), h.r.ntceOff)
	}
	h.r.ntceOff = true // the memory watcher switches it off again
	h.step(t, 10*time.Minute)
	if count() != 1 {
		t.Error("recovered again within an hour")
	}
	h.step(t, 55*time.Minute)
	if count() != 2 {
		t.Errorf("no recovery after an hour: count=%d", count())
	}
	if len(h.svc.Status().Events) == 0 {
		t.Error("recovery not reported as an event")
	}

	cfg.NTCEAutorecover = false
	h2 := newHarnessMode(t, ModeRun, tue.Add(10*time.Hour), cfg, nil)
	h2.r.ntceOff = true
	h2.step(t, 0)
	if !h2.r.ntceOff {
		t.Error("recovered although ntce_autorecover=false")
	}
	if len(h2.svc.Status().Warnings) == 0 {
		t.Error("no warning while NTCE is off")
	}
}

// The router removed the profiles but refused to save its configuration: the removal is not reported done until a
// retry (by the same or a new process) saves it, or a reboot would bring the blocks back.
func TestUninstallRetriesUnsavedRemoval(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(map[bool]string{false: "same process", true: "new process"}[restart], func(t *testing.T) {
			h := newHarnessMode(t, ModeRun, tue.Add(9*time.Hour+55*time.Minute), limitConfig(t, 10, tablet),
				map[string]func(time.Time) bool{tablet: between(tue, [2]string{"10:00", "11:00"})})
			h.runUntil(t, tue.Add(10*time.Hour+20*time.Minute), 5*time.Minute)
			if !h.r.blocks(tablet) {
				t.Fatal("precondition: blocked")
			}
			h.r.failExec["system configuration save"] = true
			if err := h.svc.Uninstall(context.Background()); err == nil {
				t.Fatal("uninstall reported success although the configuration was not saved")
			}
			if hasManaged(h.r.filter) {
				t.Fatal("precondition: the profiles are gone from the running configuration")
			}
			delete(h.r.failExec, "system configuration save")
			if restart {
				h.svc = h.newService(t, limitConfig(t, 10, tablet), ModeRun)
			}
			saves := h.r.saves
			if err := h.svc.Uninstall(context.Background()); err != nil {
				t.Fatal(err)
			}
			if h.r.saves != saves+1 {
				t.Errorf("configuration saves on retry = %d, want 1", h.r.saves-saves)
			}
			if !h.svc.st.Uninstalled {
				t.Error("not marked uninstalled")
			}
		})
	}
}

// A configuration save the router refused is retried by the next cycle, even with nothing else to send.
func TestFailedConfigurationSaveIsRetried(t *testing.T) {
	h := newHarnessMode(t, ModeRun, tue.Add(9*time.Hour+55*time.Minute), limitConfig(t, 10, tablet),
		map[string]func(time.Time) bool{tablet: between(tue, [2]string{"10:00", "11:00"})})
	h.r.failExec["system configuration save"] = true
	h.runUntil(t, tue.Add(10*time.Hour+20*time.Minute), 5*time.Minute)
	if !h.r.blocks(tablet) || h.svc.Status().EnforceError == "" {
		t.Fatalf("precondition: blocked=%v error=%q", h.r.blocks(tablet), h.svc.Status().EnforceError)
	}
	delete(h.r.failExec, "system configuration save")
	saves := h.r.saves
	h.step(t, 5*time.Minute)
	if h.r.saves != saves+1 || h.svc.Status().EnforceError != "" {
		t.Errorf("saves = %d, error = %q", h.r.saves-saves, h.svc.Status().EnforceError)
	}
	h.step(t, 5*time.Minute)
	if h.r.saves != saves+1 {
		t.Errorf("saved again with nothing to save: %d", h.r.saves-saves)
	}
}

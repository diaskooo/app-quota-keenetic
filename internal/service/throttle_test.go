package service

import (
	"context"
	"maps"
	"os"
	"testing"
	"time"

	"github.com/diaskooo/app-quota-keenetic/internal/policy"
	"github.com/diaskooo/app-quota-keenetic/internal/router"
	"github.com/diaskooo/app-quota-keenetic/internal/store"
)

// stranger is a device in no group: its own speed limit must never change.
const stranger = "02:00:00:00:00:07"

// throttleConfig: 30 minutes of YouTube a day, then the devices are slowed down to 1 Mbit/s.
func throttleConfig(t *testing.T, hosts ...string) *store.Config {
	t.Helper()
	c := limitConfig(t, 30, hosts...)
	c.Rules[0].Action, c.Rules[0].Throttle = store.ActionThrottle, &store.Throttle{Down: 1024}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	return c
}

func newThrottleHarness(t *testing.T, own map[string]router.Shape) *harness {
	t.Helper()
	both := between(tue, [2]string{"10:00", "11:30"})
	h := newHarnessMode(t, ModeRun, tue.Add(9*time.Hour+55*time.Minute), throttleConfig(t, tablet, phone),
		map[string]func(time.Time) bool{tablet: both, phone: both})
	h.r.shapes = maps.Clone(own)
	return h
}

func TestThrottleAfterLimitAndOwnLimitPutBack(t *testing.T) {
	own := map[string]router.Shape{phone: {Rate: 20000, Upstream: 5000}, stranger: {Rate: 128}}
	h := newThrottleHarness(t, own)
	h.runUntil(t, tue.Add(12*time.Hour), 5*time.Minute)

	rs := ruleStatus(t, h.svc.Status(), "youtube")
	if !rs.Blocked || rs.Reason != policy.ReasonLimit || rs.Action != store.ActionThrottle || rs.Throttle.Down != 1024 {
		t.Fatalf("status: %+v", rs)
	}
	// traffic while slowed down is not counted: a bonus then really adds time
	if rs.Used < 30 || rs.Used > 32 {
		t.Errorf("used %d min, want ~30", rs.Used)
	}
	if h.r.blocks(tablet) || hasManaged(h.r.filter) {
		t.Error("a throttle rule must not block the applications")
	}
	slow := router.Shape{Rate: 1024}
	if h.r.shapes[tablet] != slow || h.r.shapes[phone] != slow || h.r.shapes[stranger] != own[stranger] {
		t.Fatalf("speed limits: %+v", h.r.shapes)
	}
	// the lease is on disk as soon as the limit is set, not at the next snapshot
	st, err := store.LoadState(h.paths.State)
	if err != nil {
		t.Fatal(err)
	}
	if l := st.Shapes[phone]; l.Pending || l.Set != slow || l.Orig == nil || *l.Orig != own[phone] {
		t.Errorf("saved lease of the phone: %+v", l)
	}

	// a bonus lifts the limit; the owner's limit of the phone comes back
	if err := h.svc.Bonus("youtube", 30); err != nil {
		t.Fatal(err)
	}
	h.step(t, time.Minute)
	if _, ok := h.r.shapes[tablet]; ok || h.r.shapes[phone] != own[phone] || h.r.shapes[stranger] != own[stranger] {
		t.Errorf("after bonus: %+v", h.r.shapes)
	}
	if len(h.svc.st.Shapes) != 0 {
		t.Errorf("leases left: %+v", h.svc.st.Shapes)
	}
}

func TestThrottleKeepsStricterOwnLimit(t *testing.T) {
	own := map[string]router.Shape{phone: {Rate: 512}}
	h := newThrottleHarness(t, own)
	h.runUntil(t, tue.Add(12*time.Hour), 5*time.Minute)
	if h.r.shapes[phone] != own[phone] || h.r.shapes[tablet] != (router.Shape{Rate: 1024}) {
		t.Fatalf("speed limits: %+v", h.r.shapes)
	}
	if _, ok := h.svc.st.Shapes[phone]; ok {
		t.Error("lease taken on a host whose own limit is stricter")
	}
	h.runUntil(t, tue.Add(24*time.Hour+10*time.Minute), 30*time.Minute) // new day: limit lifted
	if h.r.shapes[phone] != own[phone] || len(h.r.shapes) != 1 {
		t.Errorf("next day: %+v", h.r.shapes)
	}
}

func TestThrottleOwnerEditWhileSlowedIsPutBack(t *testing.T) {
	h := newThrottleHarness(t, nil)
	h.runUntil(t, tue.Add(12*time.Hour), 5*time.Minute)
	// the owner sets their own limit on the tablet in the router's web interface meanwhile
	edited := router.Shape{Rate: 30000}
	h.r.shapes[tablet] = edited
	h.step(t, 5*time.Minute) // still over the limit: appquota slows down again and remembers the edit
	if h.r.shapes[tablet] != (router.Shape{Rate: 1024}) {
		t.Fatalf("tablet: %+v", h.r.shapes[tablet])
	}
	h.runUntil(t, tue.Add(24*time.Hour+10*time.Minute), 30*time.Minute)
	if h.r.shapes[tablet] != edited {
		t.Errorf("next day tablet = %+v, want the owner's edit %+v", h.r.shapes[tablet], edited)
	}
}

func TestThrottleLeaseSurvivesCrash(t *testing.T) {
	own := map[string]router.Shape{phone: {Rate: 20000}}
	h := newThrottleHarness(t, own)
	h.runUntil(t, tue.Add(11*time.Hour), 5*time.Minute)
	if h.r.shapes[phone] != (router.Shape{Rate: 1024}) {
		t.Fatalf("precondition: %+v", h.r.shapes)
	}
	// crash without Save(): the next process starts the next day from the state on disk
	h.now = tue.Add(24*time.Hour + 9*time.Hour)
	h.svc = h.newService(t, throttleConfig(t, tablet, phone), ModeRun)
	h.step(t, time.Minute)
	if h.r.shapes[phone] != own[phone] {
		t.Errorf("phone = %+v, want own %+v", h.r.shapes[phone], own[phone])
	}
	if _, ok := h.r.shapes[tablet]; ok {
		t.Errorf("tablet still limited: %+v", h.r.shapes[tablet])
	}
}

func TestThrottleOwnerStricterEditSurvivesCrash(t *testing.T) {
	own := map[string]router.Shape{phone: {Rate: 20000}}
	h := newThrottleHarness(t, own)
	for h.r.shapes[phone] == own[phone] && h.now.Before(tue.Add(12*time.Hour)) {
		h.step(t, time.Minute) // up to the cycle that sets the limit: its lease was saved as pending
	}
	// right after, the owner sets a stricter limit than appquota's: it wins, the lease is dropped
	stricter := router.Shape{Rate: 512}
	h.r.shapes[phone] = stricter
	h.step(t, time.Minute)
	// crash without Save() right after: the state on disk must not hold the old lease any more
	h.svc = h.newService(t, throttleConfig(t, tablet, phone), ModeRun)
	h.step(t, time.Minute)
	h.runUntil(t, tue.Add(24*time.Hour+10*time.Minute), 30*time.Minute)
	if h.r.shapes[phone] != stricter {
		t.Errorf("phone = %+v, want the owner's edit %+v", h.r.shapes[phone], stricter)
	}
}

func TestThrottleFailedCommandIsRetried(t *testing.T) {
	own := map[string]router.Shape{phone: {Rate: 20000}}
	h := newThrottleHarness(t, own)
	set := (router.Shape{Rate: 1024}).Command(phone)
	h.r.failExec[set] = true // setting the new limit fails
	h.runUntil(t, tue.Add(11*time.Hour), 5*time.Minute)
	st := h.svc.Status()
	if st.EnforceError == "" {
		t.Fatal("failure not reported")
	}
	if h.r.shapes[phone] != own[phone] {
		t.Fatalf("a failed change must leave the old limit, never none: %+v", h.r.shapes[phone])
	}
	if l := h.svc.st.Shapes[phone]; !l.Pending || l.Orig == nil || *l.Orig != own[phone] {
		t.Fatalf("lease: %+v", l)
	}
	delete(h.r.failExec, set)
	h.step(t, 5*time.Minute)
	if h.r.shapes[phone] != (router.Shape{Rate: 1024}) || h.svc.st.Shapes[phone].Pending {
		t.Fatalf("retry: %+v, lease %+v", h.r.shapes, h.svc.st.Shapes[phone])
	}
	h.runUntil(t, tue.Add(24*time.Hour+10*time.Minute), 30*time.Minute)
	if h.r.shapes[phone] != own[phone] {
		t.Errorf("own limit not put back: %+v", h.r.shapes)
	}
}

func TestUninstallPutsSpeedLimitsBack(t *testing.T) {
	own := map[string]router.Shape{phone: {Rate: 20000, Schedule: "night"}, stranger: {Rate: 128}}
	h := newThrottleHarness(t, own)
	h.runUntil(t, tue.Add(11*time.Hour), 5*time.Minute)
	if err := h.svc.Uninstall(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(h.r.shapes, own) {
		t.Errorf("after uninstall: %+v, want %+v", h.r.shapes, own)
	}
	execs := len(h.r.execs)
	h.runUntil(t, tue.Add(12*time.Hour), 5*time.Minute)
	if len(h.r.execs) != execs {
		t.Errorf("commands after uninstall: %q", h.r.execs[execs:])
	}
}

func TestThrottleDryRunOnlyReports(t *testing.T) {
	both := between(tue, [2]string{"10:00", "11:30"})
	h := newHarnessMode(t, ModeDryRun, tue.Add(9*time.Hour+55*time.Minute), throttleConfig(t, tablet),
		map[string]func(time.Time) bool{tablet: both})
	h.runUntil(t, tue.Add(11*time.Hour), 5*time.Minute)
	st := h.svc.Status()
	if len(h.r.shapes) != 0 || len(h.r.execs) != 0 {
		t.Errorf("dry-run changed the router: %+v %q", h.r.shapes, h.r.execs)
	}
	if len(st.Pending) != 1 || st.Pending[0] != (router.Shape{Rate: 1024}).Command(tablet) {
		t.Errorf("pending = %q", st.Pending)
	}
}

func TestShaperMissingDoesNotBreakBlockingRules(t *testing.T) {
	// the router has no "Traffic shaper" component: every speed-limit command fails
	c := limitConfig(t, 30, tablet)
	c.Groups = append(c.Groups, store.Group{ID: "teens", Name: "Подростки", Hosts: []string{phone}})
	slow := c.Rules[0]
	slow.ID, slow.Name, slow.Group = "slow", "Медленно", "teens"
	slow.Action, slow.Throttle = store.ActionThrottle, &store.Throttle{Down: 1024}
	c.Rules = append(c.Rules, slow)
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	both := between(tue, [2]string{"10:00", "11:30"})
	h := newHarnessMode(t, ModeRun, tue.Add(9*time.Hour+55*time.Minute), c, map[string]func(time.Time) bool{tablet: both, phone: both})
	h.r.failExec[(router.Shape{Rate: 1024}).Command(phone)] = true
	h.runUntil(t, tue.Add(12*time.Hour), 5*time.Minute)

	st := h.svc.Status()
	if st.EnforceError == "" {
		t.Error("speed-limit failure not reported")
	}
	if !h.r.blocks(tablet) {
		t.Fatal("blocking rule not applied")
	}
	// the blocked tablet's retries are still not counted
	if rs := ruleStatus(t, st, "youtube"); rs.Used > 32 {
		t.Errorf("blocking rule counted %d min, want ~30", rs.Used)
	}
	// the throttle rule never took effect, so its usage keeps counting
	if rs := ruleStatus(t, st, "slow"); rs.Used < 80 {
		t.Errorf("throttle rule counted %d min, want the whole 90 min session", rs.Used)
	}
}

// While state.json cannot be written no cycle changes a speed limit: the lease that would remember the owner's
// own limit is not on disk, and the in-memory one must not be taken for saved by the next cycle.
func TestThrottleNotChangedWhileStateUnsaved(t *testing.T) {
	own := map[string]router.Shape{phone: {Rate: 20000}}
	h := newThrottleHarness(t, own)
	h.runUntil(t, tue.Add(10*time.Hour+25*time.Minute), 5*time.Minute) // under the limit yet
	if !maps.Equal(h.r.shapes, own) {
		t.Fatalf("precondition: %+v", h.r.shapes)
	}
	os.Remove(h.paths.State)
	if err := os.Mkdir(h.paths.State, 0o755); err != nil { // the state file cannot be replaced
		t.Fatal(err)
	}
	h.runUntil(t, tue.Add(11*time.Hour), 5*time.Minute)
	if !maps.Equal(h.r.shapes, own) {
		t.Errorf("speed limits changed without a saved lease: %+v", h.r.shapes)
	}
	if h.svc.Status().EnforceError == "" {
		t.Error("failure not reported")
	}
	if err := os.Remove(h.paths.State); err != nil {
		t.Fatal(err)
	}
	h.step(t, 5*time.Minute)
	if h.r.shapes[phone] != (router.Shape{Rate: 1024}) {
		t.Fatalf("after the state is writable again: %+v", h.r.shapes)
	}
	st, err := store.LoadState(h.paths.State)
	if err != nil {
		t.Fatal(err)
	}
	if l := st.Shapes[phone]; l.Orig == nil || *l.Orig != own[phone] {
		t.Errorf("lease on disk: %+v", l)
	}
}

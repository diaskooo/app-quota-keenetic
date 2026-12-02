package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/diaskooo/app-quota-keenetic/internal/router"
	"github.com/diaskooo/app-quota-keenetic/internal/store"
	"github.com/diaskooo/app-quota-keenetic/internal/usage"
)

var zone = time.FixedZone("Asia/Almaty", 5*3600)

const (
	tablet = "02:00:00:00:0a:01"
	phone  = "02:00:00:00:0a:e1"
)

var youtube = router.Target{Kind: router.KindApplication, ID: 28}

// simRouter emulates the router: rrd detail 0..3 buckets built from a per-minute "watching" schedule,
// and "show ntce hosts" listing YouTube only while it is being watched.
type simRouter struct {
	boot     time.Time
	now      *time.Time
	watching map[string]func(time.Time) bool // mac -> is the device streaming YouTube at this moment
	synced   bool
	zone     *time.Location // the router's time zone; nil = zone
	ntceOff  bool
	queries  [][]router.Query
	filter   router.FilterConfig
	shapes   map[string]router.Shape // host speed limits
	qos      map[string]int          // IntelliQoS priorities configured (absent = default)
	execs    [][]string
	saves    int
	failExec map[string]bool

	hosts        []router.Host
	catalog      []router.CatalogItem
	catalogErr   error
	catalogCalls int
	authErr      error
	tags         map[string][]string // nil = "parent" has web access
}

func (r *simRouter) UserTags(ctx context.Context, login string) ([]string, error) {
	if r.tags == nil {
		return []string{"cli", "http"}, nil
	}
	return r.tags[login], nil
}

func (r *simRouter) Authenticate(ctx context.Context, login, password string) error {
	if r.authErr != nil {
		return r.authErr
	}
	if login != "parent" || password != "s3cret" {
		return router.ErrBadCredentials
	}
	return nil
}

func (r *simRouter) SetProxy(ctx context.Context, name string, p *router.Proxy) error {
	return errors.New("simRouter: no proxies")
}

func (r *simRouter) Access() router.Access { return router.Access{Mode: router.AccessToken} }

func (r *simRouter) SetAccessToken(ctx context.Context, token string) error {
	return errors.New("simRouter: no tokens")
}

func (r *simRouter) RevokeAccessToken(ctx context.Context) error { return nil }

func (r *simRouter) Hosts(ctx context.Context) ([]router.Host, error) { return r.hosts, nil }

func (r *simRouter) Catalog(ctx context.Context) ([]router.CatalogItem, error) {
	r.catalogCalls++
	if r.catalogErr != nil {
		return nil, r.catalogErr
	}
	return r.catalog, nil
}

// homeFilter is the real starting point: TikTok profile on the Home segment and directly on the tablet.
func homeFilter() router.FilterConfig {
	return router.FilterConfig{
		Profiles: map[string]*router.Profile{
			"ntce-profile0": {Name: "ntce-profile0", Description: "tiktok", Type: "deny", Enabled: true, Applications: []string{"tikkie", "tiktok", "tiktok-tv"}},
		},
		Hosts:      map[string][]string{tablet: {"ntce-profile0"}},
		Interfaces: map[string]string{"Home": "ntce-profile0"},
	}
}

func (r *simRouter) uptime() float64 { return r.now.Sub(r.boot).Seconds() }

func (r *simRouter) State(ctx context.Context) (router.State, error) {
	if err := ctx.Err(); err != nil { // like RCI: a done context fails the request
		return router.State{}, fmt.Errorf("rci: %w", err)
	}
	z := zone
	if r.zone != nil {
		z = r.zone
	}
	st := router.State{Uptime: r.uptime(), Synced: r.synced, Zone: z,
		NTCE: router.NTCEHealth{ServiceEnabled: !r.ntceOff, StatsEnabled: true, DatabaseHosts: 2}, Present: map[string]map[router.Target]bool{},
		Filter: r.filter.Clone(), Shapes: router.CloneShapes(r.shapes), QoS: maps.Clone(r.qos)}
	for mac, w := range r.watching {
		if w(*r.now) {
			st.Present[mac] = map[router.Target]bool{youtube: true}
		}
	}
	return st, nil
}

func (r *simRouter) Exec(ctx context.Context, cmds []string) ([]router.ExecResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("rci: %w", err)
	}
	r.execs = append(r.execs, cmds)
	out := make([]router.ExecResult, len(cmds))
	for i, c := range cmds {
		out[i].Cmd = c
		switch {
		case r.failExec[c]:
			out[i].Err = errors.New("simulated failure")
		case c == "system configuration save":
			r.saves++
		case c == "service ntce":
			r.ntceOff = false
		case router.IsQoSCommand(c):
			if r.qos == nil {
				r.qos = map[string]int{}
			}
			out[i].Err = router.ApplyQoSCommand(r.qos, c)
		case router.IsShapeCommand(c):
			if r.shapes == nil {
				r.shapes = map[string]router.Shape{}
			}
			out[i].Err = router.ApplyShapeCommand(r.shapes, c)
		default:
			out[i].Err = router.ApplyFilterCommand(&r.filter, c)
		}
	}
	return out, nil
}

// blocks reports whether any profile assigned to the host blocks YouTube.
func (r *simRouter) blocks(mac string) bool {
	for _, name := range r.filter.Hosts[mac] {
		if p := r.filter.Profiles[name]; p != nil && p.Enabled {
			for _, a := range p.Applications {
				if a == "youtube" {
					return true
				}
			}
		}
	}
	return false
}

func (r *simRouter) Series(ctx context.Context, qs []router.Query) ([]router.Series, error) {
	r.queries = append(r.queries, qs)
	out := make([]router.Series, len(qs))
	up := r.uptime()
	for i, q := range qs {
		out[i].Query = q
		step := router.StepSeconds(q.Detail)
		newest := float64(int64(up/step)) * step
		for k := 0; k < 64; k++ {
			t := newest - float64(k)*step
			if t <= 0 {
				break
			}
			var bytes int64
			// bucket (t-step, t]: 3 MB per watched minute
			for s := t - step + 60; s <= t; s += 60 {
				if r.watching[q.MAC] != nil && r.watching[q.MAC](r.boot.Add(time.Duration(s)*time.Second)) {
					bytes += 3_000_000
				}
			}
			out[i].Points = append(out[i].Points, router.Point{Uptime: t, Bytes: bytes})
		}
	}
	return out, nil
}

// between returns a schedule that is true in [from, to) local time on the given day.
func between(day time.Time, sessions ...[2]string) func(time.Time) bool {
	type span struct{ a, b time.Time }
	var spans []span
	for _, s := range sessions {
		a, _ := time.ParseInLocation("2006-01-02 15:04", day.Format("2006-01-02")+" "+s[0], zone)
		b, _ := time.ParseInLocation("2006-01-02 15:04", day.Format("2006-01-02")+" "+s[1], zone)
		spans = append(spans, span{a, b})
	}
	return func(t time.Time) bool {
		for _, s := range spans {
			if !t.Before(s.a) && t.Before(s.b) {
				return true
			}
		}
		return false
	}
}

func testConfig(t *testing.T, hosts ...string) *store.Config {
	t.Helper()
	c := &store.Config{
		Enabled: true,
		Groups:  []store.Group{{ID: "kids", Name: "Дети", Hosts: hosts}},
		Rules: []store.Rule{{ID: "youtube", Name: "YouTube", Enabled: true, Group: "kids",
			Targets:  []store.Target{{Kind: router.KindApplication, ID: 28, Short: "youtube"}},
			LimitMin: &store.Limits{Weekday: 120, Weekend: 180}}},
	}
	c.ApplyDefaults()
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	return c
}

type harness struct {
	svc   *Service
	r     *simRouter
	now   time.Time
	paths Paths
}

func newHarness(t *testing.T, start time.Time, cfg *store.Config, watching map[string]func(time.Time) bool) *harness {
	return newHarnessMode(t, ModeDryRun, start, cfg, watching)
}

func newHarnessMode(t *testing.T, mode string, start time.Time, cfg *store.Config, watching map[string]func(time.Time) bool) *harness {
	t.Helper()
	h := &harness{now: start}
	dir := t.TempDir()
	h.paths = Paths{Config: filepath.Join(dir, "config.json"), State: filepath.Join(dir, "state.json"), History: filepath.Join(dir, "history.json")}
	h.r = &simRouter{boot: start.Add(-2 * time.Hour), now: &h.now, watching: watching, synced: true, filter: homeFilter(), failExec: map[string]bool{}}
	h.svc = h.newService(t, cfg, mode)
	return h
}

// newService starts a (new) service process on the harness files and router.
func (h *harness) newService(t *testing.T, cfg *store.Config, mode string) *Service {
	t.Helper()
	svc, err := New(Options{Router: h.r, Config: cfg, Paths: h.paths, Now: func() time.Time { return h.now }, Log: log.New(io.Discard, "", 0), Mode: mode})
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

// runUntil advances the clock in poll steps, running a cycle at each step.
func (h *harness) runUntil(t *testing.T, end time.Time, step time.Duration) {
	t.Helper()
	for !h.now.After(end) {
		if err := h.svc.Cycle(context.Background()); err != nil {
			t.Fatalf("cycle at %s: %v", h.now, err)
		}
		h.now = h.now.Add(step)
	}
}

func ruleStatus(t *testing.T, s Status, id string) RuleStatus {
	t.Helper()
	for _, r := range s.Rules {
		if r.ID == id {
			return r
		}
	}
	t.Fatalf("rule %s not in status", id)
	return RuleStatus{}
}

func TestStatusRulesNeverNull(t *testing.T) {
	// router unreachable at start: no poll has succeeded, the page still gets a list
	h := newHarness(t, time.Date(2026, 12, 1, 8, 0, 0, 0, zone), testConfig(t, tablet), nil)
	b, err := json.Marshal(h.svc.Status())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"rules":[]`) {
		t.Errorf("status before the first poll: %s", b)
	}
}

func TestDayOfWatchingCountsExactly(t *testing.T) {
	day := time.Date(2026, 12, 1, 0, 0, 0, 0, zone) // Tuesday
	watch := between(day, [2]string{"10:00", "10:40"}, [2]string{"15:00", "15:40"}, [2]string{"20:00", "20:40"})
	h := newHarness(t, day.Add(8*time.Hour), testConfig(t, tablet), map[string]func(time.Time) bool{tablet: watch})
	h.runUntil(t, day.Add(23*time.Hour), 5*time.Minute)

	rs := ruleStatus(t, h.svc.Status(), "youtube")
	if rs.Used != 120 || rs.Limit != 120 || rs.Remaining != 0 {
		t.Errorf("used/limit/remaining = %d/%d/%d, want 120/120/0", rs.Used, rs.Limit, rs.Remaining)
	}
	if len(rs.Hosts) != 1 || rs.Hosts[0].Minutes != 120 {
		t.Errorf("hosts = %+v", rs.Hosts)
	}
}

func TestClosedAppStillCountedAfterItLeavesHostList(t *testing.T) {
	// YouTube is open 10:00-10:30 only; polls every 15 min: the 10:30 poll is the first one after the app
	// disappeared from "show ntce hosts", yet its last minutes must still be read from rrd.
	day := time.Date(2026, 12, 1, 0, 0, 0, 0, zone)
	h := newHarness(t, day.Add(9*time.Hour+50*time.Minute), testConfig(t, tablet),
		map[string]func(time.Time) bool{tablet: between(day, [2]string{"10:00", "10:30"})})
	h.runUntil(t, day.Add(12*time.Hour), 15*time.Minute)
	if got := ruleStatus(t, h.svc.Status(), "youtube").Used; got != 30 {
		t.Errorf("used = %d, want 30", got)
	}
}

func TestGroupSharesQuotaAcrossDevices(t *testing.T) {
	day := time.Date(2026, 12, 1, 0, 0, 0, 0, zone)
	h := newHarness(t, day.Add(9*time.Hour), testConfig(t, tablet, phone), map[string]func(time.Time) bool{
		tablet: between(day, [2]string{"10:00", "11:00"}),
		phone:  between(day, [2]string{"10:30", "11:30"}), // overlaps 30 min
	})
	h.runUntil(t, day.Add(13*time.Hour), 5*time.Minute)
	rs := ruleStatus(t, h.svc.Status(), "youtube")
	if rs.Used != 90 {
		t.Errorf("group used = %d, want 90 (overlap counted once)", rs.Used)
	}
}

func TestOutageLongerThanAnHourUsesCoarseHistory(t *testing.T) {
	day := time.Date(2026, 12, 1, 0, 0, 0, 0, zone)
	h := newHarness(t, day.Add(9*time.Hour), testConfig(t, tablet),
		map[string]func(time.Time) bool{tablet: between(day, [2]string{"10:00", "11:00"})})
	h.runUntil(t, day.Add(9*time.Hour+30*time.Minute), 5*time.Minute)
	// service down 09:35 .. 11:45 (130 min), YouTube watched 10:00-11:00 meanwhile
	h.now = day.Add(11*time.Hour + 45*time.Minute)
	h.runUntil(t, day.Add(12*time.Hour), 5*time.Minute)

	used := ruleStatus(t, h.svc.Status(), "youtube").Used
	if used < 57 || used > 63 {
		t.Errorf("used = %d, want ~60 from 3-minute buckets", used)
	}
	var sawCoarse bool
	for _, b := range h.r.queries {
		for _, q := range b {
			if q.Detail == 2 {
				sawCoarse = true
			}
		}
	}
	if !sawCoarse {
		t.Error("no detail-2 query after a 130-minute outage")
	}
}

func TestUnsyncedClockPausesAccounting(t *testing.T) {
	day := time.Date(2026, 12, 1, 0, 0, 0, 0, zone)
	h := newHarness(t, day.Add(10*time.Hour), testConfig(t, tablet),
		map[string]func(time.Time) bool{tablet: between(day, [2]string{"10:00", "10:20"})})
	h.r.synced = false
	h.runUntil(t, day.Add(10*time.Hour+30*time.Minute), 5*time.Minute)
	st := h.svc.Status()
	if ruleStatus(t, st, "youtube").Used != 0 || len(h.r.queries) != 0 {
		t.Fatalf("accounted while clock unsynced: used=%d queries=%d", ruleStatus(t, st, "youtube").Used, len(h.r.queries))
	}
	if len(st.Warnings) == 0 {
		t.Error("no warning about unsynced clock")
	}
	// clock syncs at 10:35: the first poll has no watermark, probes all targets and reads the last hour back,
	// even though the app was closed at 10:20 and never seen in the host list.
	h.r.synced = true
	h.runUntil(t, day.Add(10*time.Hour+40*time.Minute), 5*time.Minute)
	if got := ruleStatus(t, h.svc.Status(), "youtube").Used; got != 20 {
		t.Errorf("used after sync = %d, want 20 (read back from rrd)", got)
	}
}

func TestMidnightRolloverWritesHistoryAndResetsToday(t *testing.T) {
	day := time.Date(2026, 12, 1, 0, 0, 0, 0, zone)
	next := day.AddDate(0, 0, 1)
	watch := func(t time.Time) bool {
		return between(day, [2]string{"23:00", "23:30"})(t) || between(next, [2]string{"00:10", "00:20"})(t)
	}
	h := newHarness(t, day.Add(22*time.Hour+50*time.Minute), testConfig(t, tablet), map[string]func(time.Time) bool{tablet: watch})
	h.runUntil(t, next.Add(1*time.Hour), 5*time.Minute)

	st := h.svc.Status()
	if st.Today != "2026-12-02" {
		t.Errorf("today = %s", st.Today)
	}
	if got := ruleStatus(t, st, "youtube").Used; got != 10 {
		t.Errorf("used today = %d, want 10", got)
	}
	hist, err := store.LoadHistory(h.paths.History)
	if err != nil || len(hist) != 1 {
		t.Fatalf("history = %+v, err = %v", hist, err)
	}
	if hist[0].Date != "2026-12-01" || hist[0].Rules["youtube"].Minutes != 30 || hist[0].Rules["youtube"].Hosts[tablet] != 30 {
		t.Errorf("history record = %+v", hist[0])
	}
}

// The owner sets a zone ten hours to the west by mistake and puts it back: the date goes back over midnight and
// returns. Today's minutes must survive and the previous day must be closed once.
func TestDateGoingBackKeepsToday(t *testing.T) {
	day := time.Date(2026, 12, 1, 0, 0, 0, 0, zone)
	next := day.AddDate(0, 0, 1)
	watch := func(t time.Time) bool {
		return between(day, [2]string{"23:00", "23:30"})(t) || between(next, [2]string{"00:10", "00:20"})(t)
	}
	h := newHarness(t, day.Add(22*time.Hour+50*time.Minute), testConfig(t, tablet), map[string]func(time.Time) bool{tablet: watch})
	h.runUntil(t, next.Add(30*time.Minute), 5*time.Minute)
	if got := ruleStatus(t, h.svc.Status(), "youtube").Used; got != 10 {
		t.Fatalf("precondition: used today = %d, want 10", got)
	}

	h.r.zone = time.FixedZone("UTC-5", -5*3600)
	h.runUntil(t, next.Add(40*time.Minute), 5*time.Minute)
	h.r.zone = nil
	h.runUntil(t, next.Add(50*time.Minute), 5*time.Minute)

	st := h.svc.Status()
	if st.Today != "2026-12-02" {
		t.Errorf("today = %s", st.Today)
	}
	if got := ruleStatus(t, st, "youtube").Used; got != 10 {
		t.Errorf("used today = %d after the zone went back and forth, want 10", got)
	}
	hist, err := store.LoadHistory(h.paths.History)
	if err != nil || len(hist) != 1 || hist[0].Date != "2026-12-01" || hist[0].Rules["youtube"].Minutes != 30 {
		t.Errorf("history = %+v, err = %v; want one record for 2026-12-01 with 30 minutes", hist, err)
	}
}

func TestStatePersistsAcrossRestart(t *testing.T) {
	day := time.Date(2026, 12, 1, 0, 0, 0, 0, zone)
	cfg := testConfig(t, tablet)
	watch := map[string]func(time.Time) bool{tablet: between(day, [2]string{"10:00", "10:30"})}
	h := newHarness(t, day.Add(9*time.Hour+55*time.Minute), cfg, watch)
	h.runUntil(t, day.Add(10*time.Hour+40*time.Minute), 5*time.Minute)
	if err := h.svc.Save(); err != nil {
		t.Fatal(err)
	}
	// new process, same files, same router
	svc2 := h.newService(t, cfg, ModeDryRun)
	if err := svc2.Cycle(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := ruleStatus(t, svc2.Status(), "youtube").Used; got != 30 {
		t.Errorf("used after restart = %d, want 30 (no loss, no double count)", got)
	}
}

func TestWeekendLimit(t *testing.T) {
	sat := time.Date(2026, 12, 5, 12, 0, 0, 0, zone)
	h := newHarness(t, sat, testConfig(t, tablet), map[string]func(time.Time) bool{tablet: func(time.Time) bool { return false }})
	h.runUntil(t, sat, time.Minute)
	if got := ruleStatus(t, h.svc.Status(), "youtube").Limit; got != 180 {
		t.Errorf("saturday limit = %d, want 180", got)
	}
}

// bootRouter plays a router that has just booted: RCI is down on the first poll, the clock is not
// synced on the second, everything is fine afterwards. Each State call is reported on polled.
type bootRouter struct {
	*simRouter
	calls  int
	polled chan int
}

func (r *bootRouter) State(ctx context.Context) (router.State, error) {
	r.calls++
	defer func() { r.polled <- r.calls }()
	switch r.calls {
	case 1:
		return router.State{}, errors.New("connection refused")
	case 2:
		st, err := r.simRouter.State(ctx)
		st.Synced = false
		return st, err
	}
	return r.simRouter.State(ctx)
}

func TestRunRetriesSoonAfterRouterBoot(t *testing.T) {
	h := newHarness(t, time.Date(2026, 12, 1, 8, 0, 0, 0, zone), testConfig(t, tablet), nil)
	cfg := testConfig(t, tablet)
	cfg.PollIntervalSec = 300
	br := &bootRouter{simRouter: h.r, polled: make(chan int, 8)}
	svc, err := New(Options{Router: br, Config: cfg, Paths: h.paths, Now: func() time.Time { return h.now },
		Log: log.New(io.Discard, "", 0), Retry: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- svc.Run(ctx) }()

	deadline := time.After(10 * time.Second) // guard only: with the retry the 3rd poll comes in milliseconds
	for n := 0; n < 3; {
		select {
		case n = <-br.polled:
		case <-deadline:
			cancel()
			t.Fatalf("only %d polls: no quick retry while the router is down / clock unsynced", n)
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if st := svc.Status(); !st.ClockSynced || st.LastError != "" {
		t.Errorf("after recovery: synced=%v error=%q", st.ClockSynced, st.LastError)
	}
}

// The history file cannot be written at midnight: the closed day is not lost, the next cycles write it.
func TestClosedDayWrittenAfterFailedHistoryWrite(t *testing.T) {
	day := time.Date(2026, 12, 1, 0, 0, 0, 0, zone)
	next := day.AddDate(0, 0, 1)
	watch := between(day, [2]string{"23:00", "23:30"})
	h := newHarness(t, day.Add(22*time.Hour+50*time.Minute), testConfig(t, tablet), map[string]func(time.Time) bool{tablet: watch})
	if err := os.Mkdir(h.paths.History, 0o755); err != nil { // history.json cannot be replaced
		t.Fatal(err)
	}
	h.runUntil(t, next.Add(10*time.Minute), 5*time.Minute)
	if err := os.Remove(h.paths.History); err != nil {
		t.Fatal(err)
	}
	h.runUntil(t, next.Add(20*time.Minute), 5*time.Minute)
	hist, err := store.LoadHistory(h.paths.History)
	if err != nil || len(hist) != 1 || hist[0].Date != "2026-12-01" || hist[0].Rules["youtube"].Minutes != 30 {
		t.Errorf("history = %+v, err = %v; want the record for 2026-12-01 with 30 minutes", hist, err)
	}
}

// rrd buckets of the closed day that arrive after midnight update its history record.
func TestLateBucketsUpdateClosedDay(t *testing.T) {
	day := time.Date(2026, 12, 1, 0, 0, 0, 0, zone)
	next := day.AddDate(0, 0, 1)
	h := newHarness(t, day.Add(22*time.Hour+50*time.Minute), testConfig(t, tablet),
		map[string]func(time.Time) bool{tablet: between(day, [2]string{"23:00", "23:30"})})
	h.runUntil(t, next.Add(10*time.Minute), 5*time.Minute)
	// a bucket of 23:50 of a device without a watermark yet (everything is new for it) comes only now
	const other = "02:00:00:00:0a:02"
	late := day.Add(23*time.Hour + 50*time.Minute)
	h.svc.mu.Lock()
	h.svc.st.Ledger.Ingest(usage.Input{Rule: "youtube", MAC: other, Threshold: h.svc.cfg.Threshold(h.svc.cfg.Rules[0]),
		Detail: 1, UptimeNow: h.now.Sub(h.r.boot).Seconds(), NowEpoch: h.now.Unix(),
		Series: []router.Series{{Points: []router.Point{{Uptime: late.Sub(h.r.boot).Seconds(), Bytes: 3_000_000}}}}})
	h.svc.mu.Unlock()
	h.step(t, 5*time.Minute)
	hist, err := store.LoadHistory(h.paths.History)
	if err != nil || len(hist) != 1 || hist[0].Rules["youtube"].Minutes != 31 || hist[0].Rules["youtube"].Hosts[other] != 1 {
		t.Errorf("history = %+v, err = %v; want 2026-12-01 updated to 31 minutes", hist, err)
	}
}

// A restart during the day after a close does not write the closed day's record again (flash budget).
func TestRestartDoesNotRewriteClosedDay(t *testing.T) {
	day := time.Date(2026, 12, 1, 0, 0, 0, 0, zone)
	next := day.AddDate(0, 0, 1)
	cfg := testConfig(t, tablet)
	h := newHarness(t, day.Add(22*time.Hour+50*time.Minute), cfg, map[string]func(time.Time) bool{tablet: between(day, [2]string{"23:00", "23:30"})})
	h.runUntil(t, next.Add(10*time.Minute), 5*time.Minute)
	if err := h.svc.Save(); err != nil {
		t.Fatal(err)
	}
	old := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(h.paths.History, old, old); err != nil {
		t.Fatal(err)
	}
	h.svc = h.newService(t, cfg, ModeDryRun)
	h.runUntil(t, next.Add(30*time.Minute), 5*time.Minute)
	if fi, err := os.Stat(h.paths.History); err != nil || !fi.ModTime().Equal(old) {
		t.Errorf("history.json written again after the restart: %v %v", fi.ModTime(), err)
	}
}

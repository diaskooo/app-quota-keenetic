// Package service runs the cycle: poll the router, fold rrd history into the ledger, evaluate quota rules,
// enforce blocks through managed NTCE filter profiles, roll days over into history and expose a status snapshot.
package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/diaskooo/app-quota-keenetic/internal/enforce"
	"github.com/diaskooo/app-quota-keenetic/internal/policy"
	"github.com/diaskooo/app-quota-keenetic/internal/router"
	"github.com/diaskooo/app-quota-keenetic/internal/store"
	"github.com/diaskooo/app-quota-keenetic/internal/usage"
)

// Tunables.
const (
	SnapshotEvery = 10 * time.Minute // flash write budget for state.json
	HistoryDays   = 90
	RecoverEvery  = time.Hour // minimum gap between automatic "service ntce" re-enables
	cycleTimeout  = 30 * time.Second
	// RetryEvery is the poll delay while the router is unreachable or its clock is not synced yet
	// (right after a boot: RCI comes up later than Entware, NTP later still).
	RetryEvery = 15 * time.Second
	// FastPoll is the poll interval while a traffic limit is about to run out (rrd minute buckets).
	FastPoll = time.Minute
)

// Modes.
const (
	ModeDryRun = "dry-run" // account and evaluate, never change the router
	ModeRun    = "run"     // account, evaluate and enforce
)

// Paths are the files the service persists.
type Paths struct {
	Config  string // written when the config is changed through the API
	State   string
	History string
}

// Service is the long-running loop. Safe for concurrent use by the HTTP API.
type Service struct {
	r       router.Router
	cfg     *store.Config
	paths   Paths
	now     func() time.Time
	log     *log.Logger
	version string
	mode    string
	retry   time.Duration

	mu       sync.Mutex
	st       *store.State
	status   Status
	zone     *time.Location
	lastSave time.Time
	dirty    bool

	wake chan struct{}
	cat  catalogCache

	// traffic of rules with a traffic limit at the previous cycle, for the rate estimate of adaptive polling
	trafficPrev map[string]trafficSample
	fastPoll    bool // a traffic limit may run out before the next regular poll

	bindLAN  func(addr string) error
	lanAddrs func() ([]LANAddr, error)
}

// Options configure a Service.
type Options struct {
	Router  router.Router
	Config  *store.Config
	Paths   Paths
	Now     func() time.Time // defaults to time.Now
	Log     *log.Logger      // defaults to stderr
	Version string
	Mode    string        // ModeDryRun (default) or ModeRun
	Retry   time.Duration // delay after an incomplete cycle; defaults to RetryEvery

	// BindLAN starts serving the page on the home-network address ("" = stop); nil means "lan_listen" can be
	// changed only in the file. LANAddrs lists the router's own addresses for that setting.
	BindLAN  func(addr string) error
	LANAddrs func() ([]LANAddr, error)
}

// New loads persisted state and returns a ready service. A corrupt state file is moved aside
// (state.json.broken) and accounting starts over, so one bad write cannot stop the service.
func New(o Options) (*Service, error) {
	if o.Router == nil || o.Config == nil {
		return nil, errors.New("service: router and config are required")
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = log.New(os.Stderr, "", log.LstdFlags)
	}
	if o.Mode == "" {
		o.Mode = ModeDryRun
	}
	if o.Retry <= 0 {
		o.Retry = RetryEvery
	}
	st, err := store.LoadState(o.Paths.State)
	if err != nil {
		broken := o.Paths.State + ".broken"
		o.Log.Printf("состояние повреждено (%v), сохраняю копию в %s и начинаю заново", err, broken)
		if rerr := os.Rename(o.Paths.State, broken); rerr != nil {
			return nil, fmt.Errorf("move broken state aside: %w", rerr)
		}
		st = store.NewState()
	}
	s := &Service{
		r: o.Router, cfg: o.Config, paths: o.Paths, now: o.Now, log: o.Log,
		version: o.Version, mode: o.Mode, retry: o.Retry, st: st, zone: time.Local, wake: make(chan struct{}, 1),
		bindLAN: o.BindLAN, lanAddrs: o.LANAddrs,
	}
	s.status = Status{Version: o.Version, Mode: o.Mode, StartedAt: o.Now()}
	return s, nil
}

// Wake requests an immediate full cycle (non-blocking).
func (s *Service) Wake() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Run executes cycles every poll interval until ctx is done, then persists state. While the router is
// unreachable or its clock is not synced, the next cycle comes after the (shorter) retry delay.
func (s *Service) Run(ctx context.Context) error {
	t := time.NewTimer(s.runCycle(ctx))
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return s.Save()
		case <-t.C:
		case <-s.wake:
		}
		t.Reset(s.runCycle(ctx)) // Go >= 1.23: Reset needs no drain of t.C
	}
}

// runCycle runs one cycle and returns the delay until the next one.
func (s *Service) runCycle(ctx context.Context) time.Duration {
	err := s.Cycle(ctx)
	if err != nil {
		s.log.Printf("цикл: %v", err)
	}
	if err == nil {
		s.refreshCatalog(ctx)
	}
	interval := s.pollInterval() // the config can change through the API
	s.mu.Lock()
	synced := s.status.ClockSynced
	fast := s.fastPoll
	s.mu.Unlock()
	if fast && FastPoll < interval {
		interval = FastPoll
	}
	if (err != nil || !synced) && s.retry < interval {
		return s.retry
	}
	return interval
}

// Save persists state if it changed.
func (s *Service) Save() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saveLocked()
}

func (s *Service) saveLocked() error {
	if !s.dirty {
		return nil
	}
	if err := store.SaveState(s.paths.State, s.st); err != nil {
		return err
	}
	s.dirty = false
	s.lastSave = s.now()
	return nil
}

// Cycle performs one full poll: router state, rrd history, accounting, enforcement.
// It returns an error only when the router could not be read.
func (s *Service) Cycle(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, cycleTimeout)
	defer cancel()

	rs, err := s.r.State(ctx)
	now := s.now()
	if err != nil {
		s.setError(now, fmt.Errorf("состояние роутера: %w", err))
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.observeLocked(now, rs)
	s.recoverNTCELocked(ctx, now, rs)

	if !rs.Synced {
		// Unknown wall time: minutes, days and windows cannot be placed. Blocks stay as they are (fail-static);
		// rrd keeps 64 buckets per detail, so once NTP syncs the gap is read back.
		s.updateStatusLocked(now)
		return nil
	}
	if s.st.Ledger.ObserveBoot(now.Unix(), rs.Uptime) {
		s.log.Printf("роутер перезагружался (аптайм %.0f с): отметки обработки сброшены", rs.Uptime)
	}
	s.markSeenLocked(now, rs.Present)

	qs, plan := s.buildQueriesLocked(now, rs)
	var series []router.Series
	if len(qs) > 0 {
		series, err = s.r.Series(ctx, qs)
		if err != nil {
			s.status.LastError = fmt.Sprintf("история трафика: %v", err)
			s.enforceLocked(ctx, now, rs)
			s.updateStatusLocked(now)
			return nil // keep watermarks; retry next cycle
		}
	}
	for _, p := range plan {
		rule := p.rule.ID
		in := usage.Input{
			Rule: rule, MAC: p.mac, Threshold: s.cfg.Threshold(p.rule), Detail: p.detail,
			UptimeNow: rs.Uptime, NowEpoch: now.Unix(),
			Blocked: func(m usage.Minute) bool { return s.blockedAtLocked(rule, m) },
		}
		for _, i := range p.idx {
			in.Series = append(in.Series, series[i])
			if series[i].Err != nil {
				s.status.LastError = series[i].Err.Error()
			}
		}
		s.st.Ledger.Ingest(in)
	}
	s.dirty = true

	dayChanged := s.rolloverLocked(now)
	s.updateFastPollLocked(now)
	s.enforceLocked(ctx, now, rs)
	s.updateStatusLocked(now)
	if dayChanged || now.Sub(s.lastSave) >= SnapshotEvery {
		if err := s.saveLocked(); err != nil {
			s.status.LastError = fmt.Sprintf("сохранение состояния: %v", err)
		}
	}
	return nil
}

// Apply re-evaluates rules and enforces them without reading rrd history: used after manual actions,
// so they take effect within seconds.
func (s *Service) Apply(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, cycleTimeout)
	defer cancel()
	rs, err := s.r.State(ctx)
	now := s.now()
	if err != nil {
		s.setError(now, fmt.Errorf("состояние роутера: %w", err))
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.observeLocked(now, rs)
	if rs.Synced {
		s.enforceLocked(ctx, now, rs)
	}
	s.updateStatusLocked(now)
	return s.saveLocked()
}

func (s *Service) observeLocked(now time.Time, rs router.State) {
	s.status.Polls++
	s.status.LastPoll = now
	s.status.Uptime = rs.Uptime
	s.status.ClockSynced = rs.Synced
	s.status.NTCE = rs.NTCE
	s.status.LastError = ""
	if rs.Zone != nil {
		s.zone = rs.Zone
	}
}

func (s *Service) setError(now time.Time, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status.LastPoll = now
	s.status.LastError = err.Error()
}

// recoverNTCELocked re-enables the classifier if the router switched it off (memory watcher), at most once per
// RecoverEvery, when allowed by config and in run mode (R24).
func (s *Service) recoverNTCELocked(ctx context.Context, now time.Time, rs router.State) {
	if rs.NTCE.ServiceEnabled || s.mode != ModeRun || !s.cfg.NTCEAutorecover || s.st.Uninstalled {
		return
	}
	if now.Unix()-s.st.LastRecover < int64(RecoverEvery/time.Second) {
		return
	}
	s.st.LastRecover = now.Unix()
	s.dirty = true
	res, err := s.r.Exec(ctx, []string{"service ntce", "system configuration save"})
	if err == nil {
		err = firstExecError(res)
	}
	if err != nil {
		s.log.Printf("не удалось включить службу NTCE: %v", err)
		return
	}
	s.log.Printf("служба NTCE была выключена роутером — включена снова")
	s.status.Events = appendEvent(s.status.Events, now, "Служба NTCE была выключена роутером и включена снова.")
}

func targetKey(t router.Target) string { return fmt.Sprintf("%s/%d", t.Kind, t.ID) }

func (s *Service) markSeenLocked(now time.Time, present map[string]map[router.Target]bool) {
	for mac, targets := range present {
		m := s.st.Seen[mac]
		if m == nil {
			m = map[string]int64{}
			s.st.Seen[mac] = m
		}
		for t := range targets {
			m[targetKey(t)] = now.Unix()
		}
	}
	// forget entries older than the coarsest history (1 day)
	cutoff := now.Unix() - int64(64*router.StepSeconds(3))
	for mac, m := range s.st.Seen {
		for k, ts := range m {
			if ts < cutoff {
				delete(m, k)
			}
		}
		if len(m) == 0 {
			delete(s.st.Seen, mac)
		}
	}
}

type planItem struct {
	rule   store.Rule
	mac    string
	detail int
	idx    []int
}

// buildQueriesLocked queries, per enabled rule and host, only the targets that the router has seen on the
// host within the history window of the chosen detail (queries for unseen targets only produce router log errors).
func (s *Service) buildQueriesLocked(now time.Time, rs router.State) ([]router.Query, []planItem) {
	var qs []router.Query
	var plan []planItem
	for _, rule := range s.cfg.Rules {
		if !rule.Enabled {
			continue
		}
		g, ok := s.cfg.GroupByID(rule.Group)
		if !ok {
			continue
		}
		for _, mac := range g.Hosts {
			wm := s.st.Ledger.Watermark(rule.ID, mac)
			detail := usage.DetailFor(wm, rs.Uptime)
			window := int64(64 * router.StepSeconds(detail))
			// After a gap (no watermark: first poll, reboot) or an outage (coarse detail) an app may have been
			// opened and closed while nobody looked: ask for every target once, accepting a few router log errors.
			probeAll := wm == 0 || detail > 1
			p := planItem{rule: rule, mac: mac, detail: detail}
			for _, t := range rule.Targets {
				rt := t.RouterTarget()
				if seen, ok := s.st.Seen[mac][targetKey(rt)]; probeAll || (ok && now.Unix()-seen <= window) {
					qs = append(qs, router.Query{MAC: mac, Target: rt, Detail: detail})
					p.idx = append(p.idx, len(qs)-1)
				}
			}
			plan = append(plan, p)
		}
	}
	return qs, plan
}

// rolloverLocked closes the previous day into history when the local date changes.
func (s *Service) rolloverLocked(now time.Time) bool {
	date, _, _ := usage.Day(now, s.zone)
	if s.st.Day == "" {
		s.st.Day = date
		return false
	}
	if s.st.Day == date {
		return false
	}
	prev, err := time.ParseInLocation("2006-01-02", s.st.Day, s.zone)
	if err != nil {
		s.log.Printf("некорректная дата в состоянии %q: %v", s.st.Day, err)
		s.st.Day = date
		return true
	}
	prevDate, ps, pe := usage.Day(prev, s.zone)
	rec := store.DayRecord{Date: prevDate, Rules: map[string]store.RuleDay{}}
	for _, r := range s.cfg.Rules {
		rec.Rules[r.ID] = s.ruleDayLocked(r.ID, ps, pe)
	}
	if err := store.AppendHistory(s.paths.History, rec, HistoryDays); err != nil {
		s.log.Printf("история за %s не записана: %v", prevDate, err)
	}
	// keep the previous day's minutes one more day (late buckets around midnight), drop older
	s.st.Ledger.Prune(ps)
	for rule, ivs := range s.st.Blocks {
		kept := ivs[:0]
		for _, iv := range ivs {
			if iv.To == 0 || iv.To >= ps {
				kept = append(kept, iv)
			}
		}
		s.st.Blocks[rule] = kept
	}
	s.st.Day = date
	s.log.Printf("новые сутки %s; итог за %s записан в историю", date, prevDate)
	return true
}

func (s *Service) blockedAtLocked(rule string, m usage.Minute) bool {
	for _, iv := range s.st.Blocks[rule] {
		if iv.Contains(m) {
			return true
		}
	}
	return false
}

// decisionsLocked evaluates every rule for local time now.
func (s *Service) decisionsLocked(now time.Time) map[string]policy.Decision {
	date, start, end := usage.Day(now, s.zone)
	out := map[string]policy.Decision{}
	for _, r := range s.cfg.Rules {
		ov := s.st.Overrides[r.ID].For(date)
		used := policy.Usage{Minutes: s.st.Ledger.Used(r.ID, start, end), Bytes: s.st.Ledger.UsedBytes(r.ID, start, end)}
		out[r.ID] = policy.Evaluate(r, used, ov, now.In(s.zone), s.st.Paused || !s.cfg.Enabled || s.st.Uninstalled)
	}
	return out
}

// ruleDayLocked is a rule's usage in [from, to) as kept in history.
func (s *Service) ruleDayLocked(rule string, from, to usage.Minute) store.RuleDay {
	d := store.RuleDay{
		Minutes: s.st.Ledger.Used(rule, from, to),
		Hosts:   s.st.Ledger.UsedByHost(rule, from, to),
		Bytes:   s.st.Ledger.UsedBytes(rule, from, to),
	}
	if hb := s.st.Ledger.UsedBytesByHost(rule, from, to); len(hb) > 0 {
		d.HostBytes = hb
	}
	return d
}

type trafficSample struct {
	at    time.Time
	bytes int64
}

// updateFastPollLocked estimates, per rule with a traffic limit, how fast its traffic grows and switches to
// FastPoll while the rest of the limit could be used up before the next regular poll (plus the ~1 min the
// router needs to close an rrd bucket): a fast download would otherwise overshoot the limit by gigabytes.
func (s *Service) updateFastPollLocked(now time.Time) {
	interval := time.Duration(s.cfg.PollIntervalSec) * time.Second
	prev := s.trafficPrev
	s.trafficPrev = map[string]trafficSample{}
	s.fastPoll = false
	for id, d := range s.decisionsLocked(now) {
		if !d.HasTrafficLimit {
			continue
		}
		s.trafficPrev[id] = trafficSample{at: now, bytes: d.UsedBytes}
		p, ok := prev[id]
		if !ok || d.Blocked || !now.After(p.at) || d.UsedBytes < p.bytes {
			continue // no rate yet, nothing to watch, or a new day started
		}
		rate := float64(d.UsedBytes-p.bytes) / now.Sub(p.at).Seconds()
		if needFastPoll(d.RemainingBytes, rate, interval) {
			s.fastPoll = true
		}
	}
}

// needFastPoll reports whether `remaining` bytes may run out within the next poll at `rate` bytes per second.
func needFastPoll(remaining int64, rate float64, interval time.Duration) bool {
	horizon := interval + time.Minute // the newest rrd bucket closes a minute late
	return rate > 0 && float64(remaining) <= rate*horizon.Seconds()
}

// managedHostsLocked are the hosts of groups referenced by enabled rules.
func (s *Service) managedHostsLocked() map[string]bool {
	hosts := map[string]bool{}
	if s.st.Uninstalled {
		return hosts
	}
	for _, r := range s.cfg.Rules {
		if !r.Enabled {
			continue
		}
		if g, ok := s.cfg.GroupByID(r.Group); ok {
			for _, mac := range g.Hosts {
				hosts[mac] = true
			}
		}
	}
	return hosts
}

// enforceLocked computes the desired blocks and applies the minimal router changes: each blocked host gets its
// managed profile aq_<mac> as an additional filter profile; the host's own profiles are never touched.
// In dry-run it only reports what it would do.
func (s *Service) enforceLocked(ctx context.Context, now time.Time, rs router.State) {
	decisions := s.decisionsLocked(now)
	desired := map[string]enforce.Want{}
	for mac := range s.managedHostsLocked() {
		desired[mac] = enforce.Want{}
	}
	for _, r := range s.cfg.Rules {
		if !decisions[r.ID].Blocked || !r.Enabled {
			continue
		}
		g, _ := s.cfg.GroupByID(r.Group)
		for _, mac := range g.Hosts {
			w := desired[mac]
			for _, t := range r.Targets {
				if t.Kind == router.KindGroup {
					w.Groups = append(w.Groups, t.Short)
				} else {
					w.Apps = append(w.Apps, t.Short)
				}
			}
			desired[mac] = w
		}
	}

	cmds := enforce.Plan(rs.Filter, desired)
	if s.mode != ModeRun {
		s.status.Pending = cmds
		s.recordBlocksLocked(now, decisions, false)
		return
	}
	s.status.Pending = nil
	s.status.EnforceError = ""
	ok := true
	if len(cmds) > 0 {
		res, err := s.r.Exec(ctx, append(cmds, "system configuration save"))
		if err == nil {
			err = firstExecError(res)
		}
		if err != nil {
			ok = false
			s.status.EnforceError = fmt.Sprintf("изменение профилей: %v", err)
			s.log.Printf("изменение профилей: %v", err)
		} else {
			s.log.Printf("профили обновлены: %d команд", len(cmds))
		}
	}
	s.recordBlocksLocked(now, decisions, ok)
}

// recordBlocksLocked tracks when each rule was actually blocked, so minutes during a block are not
// counted (the router keeps seeing dropped retries). In dry-run nothing is blocked.
func (s *Service) recordBlocksLocked(now time.Time, decisions map[string]policy.Decision, applied bool) {
	m := usage.Minute(now.Unix() / 60)
	for _, r := range s.cfg.Rules {
		ivs := s.st.Blocks[r.ID]
		open := len(ivs) > 0 && ivs[len(ivs)-1].To == 0
		blocked := decisions[r.ID].Blocked && applied && s.mode == ModeRun
		switch {
		case blocked && !open:
			s.st.Blocks[r.ID] = append(ivs, store.Interval{From: m})
			s.dirty = true
		case !blocked && open && (applied || s.mode != ModeRun):
			ivs[len(ivs)-1].To = m
			s.dirty = true
		}
	}
}

func firstExecError(res []router.ExecResult) error {
	for _, r := range res {
		if r.Err != nil {
			return fmt.Errorf("%s: %w", r.Cmd, r.Err)
		}
	}
	return nil
}

// --- manual actions -------------------------------------------------------------------------------------

// ErrUnknownRule is returned for actions on a rule that does not exist.
var ErrUnknownRule = errors.New("правило не найдено")

func (s *Service) withOverrides(rule string, f func(*store.Overrides)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	found := false
	for _, r := range s.cfg.Rules {
		if r.ID == rule {
			found = true
		}
	}
	if !found {
		return ErrUnknownRule
	}
	date, _, _ := usage.Day(s.now(), s.zone)
	ov := s.st.Overrides[rule].For(date)
	f(&ov)
	s.st.Overrides[rule] = ov
	s.dirty = true
	return nil
}

// Bonus adds minutes to today's limit of a rule (negative values reduce an earlier bonus, not below zero).
func (s *Service) Bonus(rule string, minutes int) error {
	return s.withOverrides(rule, func(o *store.Overrides) { o.BonusMin = max(0, o.BonusMin+minutes) })
}

// BonusMB adds megabytes to today's traffic limit of a rule (negative values reduce an earlier bonus, not below zero).
func (s *Service) BonusMB(rule string, mb int) error {
	return s.withOverrides(rule, func(o *store.Overrides) { o.BonusMB = max(0, o.BonusMB+mb) })
}

// BlockNow blocks a rule's targets until the end of the day (cancels "unblock today").
func (s *Service) BlockNow(rule string) error {
	return s.withOverrides(rule, func(o *store.Overrides) { o.BlockNow, o.UnblockToday = true, false })
}

// UnblockToday lifts limit and windows of a rule until the end of the day (cancels "block now").
func (s *Service) UnblockToday(rule string) error {
	return s.withOverrides(rule, func(o *store.Overrides) { o.UnblockToday, o.BlockNow = true, false })
}

// ResetOverrides clears today's manual actions of a rule.
func (s *Service) ResetOverrides(rule string) error {
	return s.withOverrides(rule, func(o *store.Overrides) { *o = store.Overrides{Date: o.Date} })
}

// SetPaused switches all blocks off (true) or back on (false); accounting continues.
func (s *Service) SetPaused(p bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.st.Paused = p
	s.dirty = true
}

// Uninstall removes every managed profile (also leftovers found on the router) and stops blocking. The hosts'
// own profiles were never changed, so nothing else needs restoring. Idempotent.
func (s *Service) Uninstall(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, cycleTimeout)
	defer cancel()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.st.Uninstalled = true
	s.dirty = true
	if err := s.saveLocked(); err != nil {
		return fmt.Errorf("сохранение состояния: %w", err)
	}
	rs, err := s.r.State(ctx)
	if err != nil {
		return fmt.Errorf("состояние роутера: %w", err)
	}
	cmds := enforce.Plan(rs.Filter, nil)
	if len(cmds) > 0 {
		res, err := s.r.Exec(ctx, append(cmds, "system configuration save"))
		if err == nil {
			err = firstExecError(res)
		}
		if err != nil {
			return fmt.Errorf("удаление профилей: %w", err)
		}
	}
	s.log.Printf("удаление: профили appquota удалены (%d команд)", len(cmds))
	return nil
}

// --- status ---------------------------------------------------------------------------------------------

// Status is the snapshot served by the API.
type Status struct {
	Version      string            `json:"version"`
	Mode         string            `json:"mode"`
	StartedAt    time.Time         `json:"started_at"`
	LastPoll     time.Time         `json:"last_poll"`
	Polls        int               `json:"polls"`
	LastError    string            `json:"last_error,omitempty"`
	EnforceError string            `json:"enforce_error,omitempty"`
	ClockSynced  bool              `json:"clock_synced"`
	Uptime       float64           `json:"router_uptime"`
	Today        string            `json:"today"`
	Paused       bool              `json:"paused"`
	Uninstalled  bool              `json:"uninstalled"`
	NTCE         router.NTCEHealth `json:"ntce"`
	Warnings     []string          `json:"warnings,omitempty"`
	Pending      []string          `json:"pending_commands,omitempty"` // dry-run: what run mode would execute
	Events       []Event           `json:"events,omitempty"`
	Rules        []RuleStatus      `json:"rules"`
	LAN          LANStatus         `json:"lan"`
}

// LANStatus is the state of the page on the home-network address (config "lan_listen").
type LANStatus struct {
	Addr  string `json:"addr,omitempty"`  // address being served
	Error string `json:"error,omitempty"` // why the configured address is not served
}

// Event is a notable thing that happened (shown in the UI).
type Event struct {
	At   time.Time `json:"at"`
	Text string    `json:"text"`
}

func appendEvent(ev []Event, at time.Time, text string) []Event {
	ev = append(ev, Event{At: at, Text: text})
	if len(ev) > 20 {
		ev = ev[len(ev)-20:]
	}
	return ev
}

// RuleStatus is today's state of one rule.
type RuleStatus struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Group     string `json:"group"`
	Enabled   bool   `json:"enabled"`
	Limit     int    `json:"limit_min"`
	Used      int    `json:"used_min"`
	Remaining int    `json:"remaining_min"`
	// HasTimeLimit / HasTrafficLimit tell which of the limits the rule has; usage is reported either way.
	HasTimeLimit    bool            `json:"has_time_limit"`
	HasTrafficLimit bool            `json:"has_traffic_limit"`
	LimitBytes      int64           `json:"limit_bytes"`
	UsedBytes       int64           `json:"used_bytes"`
	RemainingBytes  int64           `json:"remaining_bytes"`
	Blocked         bool            `json:"blocked"`
	Reason          policy.Reason   `json:"reason,omitempty"`
	InWindow        bool            `json:"in_window"`
	Overrides       store.Overrides `json:"overrides"`
	Hosts           []HostStatus    `json:"hosts"`
}

// HostStatus is one device's share of a rule's usage today.
type HostStatus struct {
	MAC     string `json:"mac"`
	Minutes int    `json:"minutes"`
	Bytes   int64  `json:"bytes"`
}

func (s *Service) updateStatusLocked(now time.Time) {
	date, start, end := usage.Day(now, s.zone)
	s.status.Today = date
	s.status.Paused = s.st.Paused
	s.status.Uninstalled = s.st.Uninstalled
	s.status.Warnings = nil
	if !s.status.ClockSynced {
		s.status.Warnings = append(s.status.Warnings, "Часы роутера не синхронизированы: учёт приостановлен, блокировки не меняются.")
	}
	if !s.status.NTCE.ServiceEnabled {
		s.status.Warnings = append(s.status.Warnings, "Служба классификации трафика (NTCE) выключена: учёт и блокировки не работают. Включите: service ntce.")
	}
	decisions := s.decisionsLocked(now)
	rules := make([]RuleStatus, 0, len(s.cfg.Rules))
	for _, r := range s.cfg.Rules {
		d := decisions[r.ID]
		rs := RuleStatus{ID: r.ID, Name: r.Name, Group: r.Group, Enabled: r.Enabled,
			Limit: d.Limit, Used: d.Used, Remaining: d.Remaining,
			HasTimeLimit: d.HasTimeLimit, HasTrafficLimit: d.HasTrafficLimit,
			LimitBytes: d.LimitBytes, UsedBytes: d.UsedBytes, RemainingBytes: d.RemainingBytes,
			Blocked: d.Blocked, Reason: d.Reason, InWindow: d.InWindow,
			Overrides: s.st.Overrides[r.ID].For(date)}
		if g, ok := s.cfg.GroupByID(r.Group); ok {
			by := s.st.Ledger.UsedByHost(r.ID, start, end)
			bytes := s.st.Ledger.UsedBytesByHost(r.ID, start, end)
			for _, mac := range g.Hosts {
				rs.Hosts = append(rs.Hosts, HostStatus{MAC: mac, Minutes: by[mac], Bytes: bytes[mac]})
			}
		}
		rules = append(rules, rs)
	}
	sort.SliceStable(rules, func(i, j int) bool { return rules[i].Name < rules[j].Name })
	s.status.Rules = rules
}

// Status returns a copy of the current status.
func (s *Service) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.status
	// [] rather than null before the first successful poll: the page iterates over it
	st.Rules = append([]RuleStatus{}, s.status.Rules...)
	st.Warnings = append([]string(nil), s.status.Warnings...)
	st.Pending = append([]string(nil), s.status.Pending...)
	st.Events = append([]Event(nil), s.status.Events...)
	return st
}

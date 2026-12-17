// Package service runs the cycle: poll the router, fold rrd history into the ledger, evaluate quota rules,
// enforce blocks through managed NTCE filter profiles, roll days over into history and expose a status snapshot.
package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"slices"
	"sort"
	"strings"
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

// Modes (config "mode"; the start mode applies while the config has none).
const (
	// ModeDryRun accounts and evaluates without blocking: the router is changed only to take back what an
	// earlier run mode set (profiles, speed limits, priorities).
	ModeDryRun = store.ModeDryRun
	ModeRun    = store.ModeRun // account, evaluate and enforce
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
	mode    string // start mode: used while the config has no "mode"
	retry   time.Duration

	mu       sync.Mutex
	st       *store.State
	status   Status
	zone     *time.Location
	lastSave time.Time
	dirty    bool
	// the router holds commands of appquota that are not in its saved configuration yet (the save failed, or a
	// removal must end with one): the save is retried even when there is nothing else to send
	configUnsaved bool
	backDate      string           // a date earlier than st.Day already reported in the log (clock or zone went back)
	archived      *store.DayRecord // the history record of st.Closed as written (nil = not known yet in this run)
	archiveErr    string           // the last failure to write it, logged once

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
	Mode    string        // start mode while the config has no "mode": ModeDryRun (default) or ModeRun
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
	// the mode in force from the start, not after the first poll: the startup log line reports it
	s.status = Status{Version: o.Version, Mode: s.modeLocked(), StartedAt: o.Now()}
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
	now := s.now()
	edge := s.nextEdgeLocked(now)
	s.mu.Unlock()
	if fast && FastPoll < interval {
		interval = FastPoll
	}
	if !edge.IsZero() && edge.Sub(now)+time.Second < interval {
		interval = edge.Sub(now) + time.Second // the second after it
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
	if !dayChanged {
		s.archiveLocked()
	}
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
// so they take effect within seconds. It is called with an HTTP request's context but does not stop when the
// client goes away (a reloaded page): the action is already stored, and a cancelled request must not show up
// as a poll error.
func (s *Service) Apply(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cycleTimeout)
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
	s.status.Publish = publishStatus(rs, s.cfg.Listen)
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
	if rs.NTCE.ServiceEnabled || s.modeLocked() != ModeRun || !s.cfg.NTCEAutorecover || s.st.Uninstalled {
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

// buildQueriesLocked queries, per enabled rule that counts use (store.Rule.Counts) and host, only the targets that the router has seen on the
// host within the history window of the chosen detail (queries for unseen targets only produce router log errors).
// All traffic of a host (KindHost) is always queried: the router does not log "no data" for it.
func (s *Service) buildQueriesLocked(now time.Time, rs router.State) ([]router.Query, []planItem) {
	var qs []router.Query
	var plan []planItem
	groupOf := s.groupOf()
	for _, rule := range s.cfg.Rules {
		if !rule.Enabled || !rule.Counts() {
			continue // in force all the time or by its schedule: nothing to count
		}
		g, ok := s.cfg.GroupByID(rule.Group)
		if !ok {
			continue
		}
		targets := countedTargets(rule.Targets, groupOf)
		for _, mac := range g.Hosts {
			wm := s.st.Ledger.Watermark(rule.ID, mac)
			detail := usage.DetailFor(wm, rs.Uptime)
			window := int64(64 * router.StepSeconds(detail))
			// After a gap (no watermark: first poll, reboot) or an outage (coarse detail) an app may have been
			// opened and closed while nobody looked: ask for every target once, accepting a few router log errors.
			probeAll := wm == 0 || detail > 1
			p := planItem{rule: rule, mac: mac, detail: detail}
			for _, t := range targets {
				rt := t.RouterTarget()
				if seen, ok := s.st.Seen[mac][targetKey(rt)]; rt.Kind == router.KindHost || probeAll || (ok && now.Unix()-seen <= window) {
					qs = append(qs, router.Query{MAC: mac, Target: rt, Detail: detail})
					p.idx = append(p.idx, len(qs)-1)
				}
			}
			plan = append(plan, p)
		}
	}
	return qs, plan
}

// countedTargets are the rule targets whose series are summed for accounting: an application whose category is
// a target of the same rule is left out, its traffic is already in the category's series (validation rejects
// such a pair only when the application's group is known, older configs may still hold one).
func countedTargets(ts []store.Target, groupOf func(app int) int) []store.Target {
	groups := map[int]bool{}
	for _, t := range ts {
		if t.Kind == router.KindGroup {
			groups[t.ID] = true
		}
	}
	if len(groups) == 0 {
		return ts
	}
	out := make([]store.Target, 0, len(ts))
	for _, t := range ts {
		g := t.Group
		if g == 0 && t.Kind == router.KindApplication {
			g = groupOf(t.ID)
		}
		if t.Kind == router.KindApplication && groups[g] {
			continue
		}
		out = append(out, t)
	}
	return out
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
	if date < s.st.Day {
		// The clock or the zone went back over midnight. Closing the later day now would write its history
		// early and prune today's minutes; the day closes when the date passes it again.
		if s.backDate != date {
			s.backDate = date
			s.log.Printf("дата %s раньше учётной %s (перевод часов или смена часового пояса): сутки не закрываются", date, s.st.Day)
		}
		return false
	}
	prev, err := time.ParseInLocation("2006-01-02", s.st.Day, s.zone)
	if err != nil {
		s.log.Printf("некорректная дата в состоянии %q: %v", s.st.Day, err)
		s.st.Day = date
		return true
	}
	prevDate, ps, _ := usage.Day(prev, s.zone)
	// the day closed before: last update of its record while its minutes are still in the ledger
	s.archiveLocked()
	s.st.Closed, s.archived, s.archiveErr = prevDate, nil, ""
	s.log.Printf("новые сутки %s", date)
	s.archiveLocked()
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
	s.st.PruneJournal(now.Unix())
	s.st.Day = date
	return true
}

// sameRecord compares day records as history.json holds them (empty maps are left out there).
func sameRecord(a, b store.DayRecord) bool {
	ja, err1 := json.Marshal(a)
	jb, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && bytes.Equal(ja, jb)
}

// archiveLocked writes the history record of the last closed day (st.Closed) when it differs from what this
// process last wrote: the first write at the day's close, a retry after a failed write, an update after late rrd
// buckets of that day. A failure is logged once and retried by the next cycles.
func (s *Service) archiveLocked() {
	if s.st.Closed == "" {
		return
	}
	day, err := time.ParseInLocation("2006-01-02", s.st.Closed, s.zone)
	if err != nil {
		s.log.Printf("некорректная дата закрытых суток %q: %v", s.st.Closed, err)
		s.st.Closed = ""
		return
	}
	date, ds, de := usage.Day(day, s.zone)
	rec := store.DayRecord{Date: date, Rules: map[string]store.RuleDay{}}
	for _, r := range s.cfg.Rules {
		rec.Rules[r.ID] = s.ruleDayLocked(r.ID, ds, de)
	}
	if s.archived == nil {
		// after a restart: the record already in history.json, so that a start does not write the flash again
		if h, err := store.LoadHistory(s.paths.History); err == nil {
			for i := range h {
				if h[i].Date == date {
					s.archived = &h[i]
				}
			}
		}
	}
	if s.archived != nil && sameRecord(*s.archived, rec) {
		return
	}
	if err := store.AppendHistory(s.paths.History, rec, HistoryDays); err != nil {
		if msg := err.Error(); msg != s.archiveErr {
			s.archiveErr = msg
			s.log.Printf("история за %s не записана (повтор при следующем опросе): %v", date, err)
		}
		return
	}
	switch {
	case s.archived == nil:
		s.log.Printf("итог за %s записан в историю", date)
	default:
		s.log.Printf("итог за %s обновлён: поздние данные роутера", date)
	}
	s.archived, s.archiveErr = &rec, ""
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
	date, _, _ := usage.Day(now, s.zone)
	lifted := s.st.Paused || !s.cfg.Enabled || s.st.Uninstalled
	for id, d := range s.decisionsLocked(now) {
		if !d.HasTrafficLimit || lifted || d.RemainingBytes == 0 || s.st.Overrides[id].For(date).UnblockToday {
			continue // nothing the limit could switch on today: no need to watch it closely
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

// enforceLocked computes the desired blocks and speed limits and applies the minimal router changes: each
// blocked host gets its managed profile aq_<mac> as an additional filter profile (the host's own profiles are
// never touched); each host of a throttle rule in force gets a speed limit under a lease (enforce.PlanShapes);
// each IntelliQoS entry in its windows gives its groupset a priority under a lease (enforce.PlanQoS).
// In dry-run it only reports what it would do.
func (s *Service) enforceLocked(ctx context.Context, now time.Time, rs router.State) {
	decisions := s.decisionsLocked(now)
	desired := map[string]enforce.Want{}
	for mac := range s.managedHostsLocked() {
		desired[mac] = enforce.Want{}
	}
	shapes := map[string]router.Shape{}
	for _, r := range s.cfg.Rules {
		if !decisions[r.ID].Blocked || !r.Enabled {
			continue
		}
		g, _ := s.cfg.GroupByID(r.Group)
		if r.Throttles() {
			for _, mac := range g.Hosts {
				shapes[mac] = slowest(shapes[mac], r.Throttle.Shape())
			}
			continue
		}
		rw := ruleWant(r)
		for _, mac := range g.Hosts {
			w := desired[mac]
			w.Apps = append(w.Apps, rw.Apps...)
			w.Groups = append(w.Groups, rw.Groups...)
			desired[mac] = w
		}
	}

	qos := s.qosWantLocked(now)
	s.journalLocked(now, decisions, qos)
	ch := changes{filter: rs.Filter, profiles: enforce.Plan(rs.Filter, desired)}
	ch.shapes, ch.shapeLeases = enforce.PlanShapes(rs.Shapes, shapes, s.st.Shapes)
	ch.qos, ch.qosLease = enforce.PlanQoS(rs.QoS, qos, s.st.QoS)
	if s.modeLocked() != ModeRun {
		s.status.Pending = slices.Concat(ch.profiles, ch.shapes, ch.qos)
		s.recordBlocksLocked(now, func(store.Rule) (bool, bool) { return false, true })
		s.releaseLocked(ctx, rs)
		return
	}
	s.status.Pending = nil
	s.status.EnforceError = ""
	ok := s.applyLocked(ctx, ch)
	s.recordBlocksLocked(now, func(r store.Rule) (blocked, known bool) {
		if r.Throttles() {
			// a failed speed-limit command leaves the limit as it was: unknown
			return decisions[r.ID].Blocked && r.Enabled, ok.shapes
		}
		// what the filter holds after the commands that went through: a command one rule keeps failing on
		// (say, an application gone from the NTCE database) must not stop the accounting of the others
		return s.blockedOnRouterLocked(r, ok.filter), true
	})
}

// ruleWant is what a blocking rule asks to block on each host of its group.
func ruleWant(r store.Rule) enforce.Want {
	var w enforce.Want
	for _, t := range r.Targets {
		if t.Kind == router.KindGroup {
			w.Groups = append(w.Groups, t.Short)
		} else {
			w.Apps = append(w.Apps, t.Short)
		}
	}
	return w
}

// blockedOnRouterLocked reports whether fc blocks the rule's targets on every host of its group.
func (s *Service) blockedOnRouterLocked(r store.Rule, fc router.FilterConfig) bool {
	g, ok := s.cfg.GroupByID(r.Group)
	if !ok || len(g.Hosts) == 0 {
		return false
	}
	w := ruleWant(r)
	for _, mac := range g.Hosts {
		if !enforce.Blocks(fc, mac, w) {
			return false
		}
	}
	return true
}

// modeLocked is the mode in force: the config's, else the start mode.
func (s *Service) modeLocked() string {
	if s.cfg.Mode != "" {
		return s.cfg.Mode
	}
	return s.mode
}

// releaseLocked takes back what run mode set on the router — managed profiles (also leftovers), speed limits and
// IntelliQoS priorities under a lease — when the mode is switched to dry-run: observation never blocks. Nothing
// is sent when appquota holds nothing.
func (s *Service) releaseLocked(ctx context.Context, rs router.State) {
	ch := changes{profiles: enforce.Plan(rs.Filter, nil)}
	ch.shapes, ch.shapeLeases = enforce.PlanShapes(rs.Shapes, nil, s.st.Shapes)
	ch.qos, ch.qosLease = enforce.PlanQoS(rs.QoS, nil, s.st.QoS)
	if len(ch.profiles)+len(ch.shapes)+len(ch.qos) == 0 && maps.Equal(ch.shapeLeases, s.st.Shapes) && ch.qosLease.Equal(s.st.QoS) {
		return
	}
	s.status.EnforceError = ""
	s.applyLocked(ctx, ch)
	s.log.Printf("режим наблюдения: блокировки, лимиты скорости и приоритеты appquota сняты")
}

// qosWantLocked are the IntelliQoS priorities the schedule asks for at local time now; none while paused,
// switched off or uninstalled.
func (s *Service) qosWantLocked(now time.Time) map[string]int {
	want := map[string]int{}
	if s.st.Paused || !s.cfg.Enabled || s.st.Uninstalled {
		return want
	}
	for _, q := range s.cfg.QoS {
		if q.Enabled && policy.InWindows(q.Windows, now.In(s.zone)) {
			want[q.Category] = q.Priority
		}
	}
	return want
}

// slowest is the stricter of two speed limits in each direction (zero Shape = none yet).
func slowest(a, b router.Shape) router.Shape {
	if a.Rate == 0 {
		return b
	}
	return router.Shape{Rate: min(a.Rate, b.Rate), Upstream: min(a.Up(), b.Up())}.Normalize()
}

// changes are the router commands of one cycle: filter profiles, and the owned settings (speed limits, IntelliQoS
// priorities) with the leases to hold once their commands succeed.
type changes struct {
	filter      router.FilterConfig // the router's filter the profile commands were planned against
	profiles    []string
	shapes      []string
	shapeLeases map[string]store.ShapeLease
	qos         []string
	qosLease    *store.QoSLease
}

// applied tells which parts of the changes the router now holds (and saved), and the filter it holds: the
// planned-against filter with the profile commands that went through (saved or not).
type applied struct {
	profiles, shapes, qos bool
	filter                router.FilterConfig
}

// applyLocked sends the changes in one batch, then saves the configuration if any command went through: a command
// the router keeps refusing is retried every cycle, but must not write the flash every cycle. Before commands for
// owned settings are sent the leases they touch are saved as pending: if the process dies right after the
// command, the next start still knows the setting is appquota's and what to put back. Each part is reported
// separately.
func (s *Service) applyLocked(ctx context.Context, ch changes) applied {
	var problems []string
	ok := applied{profiles: true, shapes: true, qos: true, filter: ch.filter.Clone()}
	if len(ch.shapes) > 0 || len(ch.qos) > 0 {
		preShapes := pendingShapes(s.st.Shapes, ch.shapeLeases, touchedHosts(ch.shapes))
		preQoS := s.st.QoS
		if len(ch.qos) > 0 {
			preQoS = pendingQoS(s.st.QoS, ch.qosLease)
		}
		if !maps.Equal(preShapes, s.st.Shapes) || !preQoS.Equal(s.st.QoS) {
			oldShapes, oldQoS := s.st.Shapes, s.st.QoS
			s.st.Shapes, s.st.QoS = preShapes, preQoS
			s.dirty = true
			if err := s.saveLocked(); err != nil {
				// without a saved lease a setting changed now could later be taken for the owner's own; the leases
				// in memory go back too, or the next cycle would take them for saved and send the commands
				s.st.Shapes, s.st.QoS = oldShapes, oldQoS
				problems = append(problems, fmt.Sprintf("лимиты скорости и приоритеты не изменены: состояние не сохранено: %v", err))
				ch.shapes, ch.qos = nil, nil
				ok.shapes, ok.qos = false, false
			}
		}
	}
	// leases dropped without commands (the owner changed the setting) need no write-ahead
	settled := false // a lease became final or was dropped: saved at once (see the end)
	if len(ch.shapes) == 0 && ok.shapes && !maps.Equal(ch.shapeLeases, s.st.Shapes) {
		s.st.Shapes = ch.shapeLeases
		s.dirty, settled = true, true
	}
	if len(ch.qos) == 0 && ok.qos && !ch.qosLease.Equal(s.st.QoS) {
		s.st.QoS = ch.qosLease
		s.dirty, settled = true, true
	}

	parts := [][]string{ch.profiles, ch.shapes, ch.qos}
	all := slices.Concat(parts...)
	if len(all) > 0 {
		res, err := s.r.Exec(ctx, all)
		if err == nil && len(res) != len(all) {
			err = fmt.Errorf("роутер ответил на %d команд из %d", len(res), len(all))
		}
		if err != nil {
			problems = append(problems, err.Error())
			ok = applied{filter: ok.filter}
		} else {
			for i, c := range ch.profiles {
				if res[i].Err == nil {
					router.ApplyFilterCommand(&ok.filter, c)
				}
			}
			var saveErr error
			if s.configUnsaved || slices.ContainsFunc(res, func(r router.ExecResult) bool { return r.Err == nil }) {
				saveErr = s.saveConfigLocked(ctx)
			}
			var partOK [3]bool
			from := 0
			for k, part := range parts {
				partOK[k] = saveErr == nil && firstExecError(res[from:from+len(part)]) == nil
				from += len(part)
			}
			ok.profiles = ok.profiles && partOK[0]
			ok.shapes = ok.shapes && partOK[1]
			ok.qos = ok.qos && partOK[2]
			for _, e := range []error{firstExecError(res), saveErr} {
				if e != nil {
					problems = append(problems, e.Error())
				}
			}
			if len(ch.shapes) > 0 && ok.shapes {
				s.st.Shapes = ch.shapeLeases
				s.dirty, settled = true, true
			}
			if len(ch.qos) > 0 && ok.qos {
				s.st.QoS = ch.qosLease
				s.dirty, settled = true, true
			}
			if len(problems) == 0 {
				s.log.Printf("настройки роутера обновлены: %d команд", len(all))
			}
		}
	} else if s.configUnsaved {
		if err := s.saveConfigLocked(ctx); err != nil {
			problems = append(problems, err.Error())
			ok.profiles, ok.shapes, ok.qos = false, false, false
		}
	}
	if settled {
		// A pending lease left on disk would make the next start take the owner's later edit for appquota's
		// unfinished change. Leases change only at window edges and on the owner's edits, so this is rare.
		if err := s.saveLocked(); err != nil {
			s.log.Printf("состояние не сохранено: %v", err)
		}
	}
	if len(problems) > 0 {
		s.status.EnforceError = "изменение настроек роутера: " + strings.Join(problems, "; ")
		s.log.Print(s.status.EnforceError)
	}
	return ok
}

// saveConfigLocked writes the router's running configuration to its flash. A failure is remembered: the save is
// retried by the next cycles even when they have no commands to send.
func (s *Service) saveConfigLocked(ctx context.Context) error {
	res, err := s.r.Exec(ctx, []string{"system configuration save"})
	if err == nil {
		err = firstExecError(res)
	}
	s.configUnsaved = err != nil
	return err
}

// pendingShapes are the speed limit leases to save before commands: leases of the touched hosts are marked
// pending (with the new limit when it changes); the rest are as the plan left them.
func pendingShapes(old, next map[string]store.ShapeLease, touched map[string]bool) map[string]store.ShapeLease {
	out := maps.Clone(next)
	if out == nil {
		out = map[string]store.ShapeLease{}
	}
	for mac := range touched {
		l, ok := next[mac]
		if !ok {
			if l, ok = old[mac]; !ok {
				continue
			}
		}
		l.Pending = true
		out[mac] = l
	}
	return out
}

// pendingQoS is the IntelliQoS lease to save before reorder commands: the new one, or the old one while the
// owner's order is being put back, marked pending.
func pendingQoS(old, next *store.QoSLease) *store.QoSLease {
	l := next
	if l == nil {
		l = old
	}
	l = l.Clone()
	if l != nil {
		l.Pending = true
	}
	return l
}

// touchedHosts are the MACs of "[no] ip traffic-shape host <mac> …" commands.
func touchedHosts(cmds []string) map[string]bool {
	out := map[string]bool{}
	for _, c := range cmds {
		f := strings.Fields(c)
		for i := 0; i+1 < len(f); i++ {
			if f[i] == "host" {
				out[f[i+1]] = true
			}
		}
	}
	return out
}

// recordBlocksLocked tracks when each rule was actually blocked, so minutes during a block are not
// counted (the router keeps seeing dropped retries). In dry-run nothing is blocked.
// inForce tells whether the router now holds the rule's block; known = false leaves the record as it is.
func (s *Service) recordBlocksLocked(now time.Time, inForce func(store.Rule) (blocked, known bool)) {
	m := usage.Minute(now.Unix() / 60)
	for _, r := range s.cfg.Rules {
		ivs := s.st.Blocks[r.ID]
		open := len(ivs) > 0 && ivs[len(ivs)-1].To == 0
		blocked, known := inForce(r)
		switch {
		case !known:
		case blocked && !open:
			s.st.Blocks[r.ID] = append(ivs, store.Interval{From: m})
			s.dirty = true
		case !blocked && open:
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
	return s.withRule(rule, func(_ store.Rule, o *store.Overrides) { f(o) })
}

func (s *Service) withRule(rule string, f func(store.Rule, *store.Overrides)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.cfg.Rules, func(r store.Rule) bool { return r.ID == rule })
	if i < 0 {
		return ErrUnknownRule
	}
	date, _, _ := usage.Day(s.now(), s.zone)
	ov := s.st.Overrides[rule].For(date)
	f(s.cfg.Rules[i], &ov)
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

// BlockNow blocks a rule's targets until the end of the day (cancels "unblock today" and "allow for N minutes").
func (s *Service) BlockNow(rule string) error {
	return s.withOverrides(rule, func(o *store.Overrides) { o.BlockNow, o.UnblockToday, o.AllowUntil = true, false, 0 })
}

// UnblockToday lifts limit and windows of a rule until the end of the day, a scheduled rule — until the end of
// its current window (cancels "block now"); see policy.Unblock.
func (s *Service) UnblockToday(rule string) error {
	now := s.now()
	return s.withRule(rule, func(r store.Rule, o *store.Overrides) { *o = policy.Unblock(r, *o, now.In(s.zone)) })
}

// AllowFor lifts a rule for the given minutes from now, or extends a running allowance. When it ends the rule
// is back as it was (a limit used up, outside the windows, "block now" or always in force).
func (s *Service) AllowFor(rule string, minutes int) error {
	now := s.now().Unix()
	return s.withOverrides(rule, func(o *store.Overrides) {
		o.AllowUntil = max(now, o.AllowUntil) + int64(minutes)*60
	})
}

// nextEdgeLocked is the nearest moment after now when time alone changes what is in force (zero time if none): the
// end of a running "allow for N minutes", the start or end of a window of a rule or of an IntelliQoS entry. The
// cycle that applies it runs then rather than at the next regular poll.
func (s *Service) nextEdgeLocked(now time.Time) time.Time {
	var next time.Time
	add := func(t time.Time) {
		if t.After(now) && (next.IsZero() || t.Before(next)) {
			next = t
		}
	}
	local := now.In(s.zone)
	for _, r := range s.cfg.Rules {
		if !r.Enabled {
			continue
		}
		if u := s.st.Overrides[r.ID].AllowUntil; u > 0 {
			add(time.Unix(u, 0))
		}
		add(policy.NextChange(r.Windows, local))
		add(policy.NextChange(r.ActiveWindows, local))
	}
	for _, q := range s.cfg.QoS {
		if q.Enabled {
			add(policy.NextChange(q.Windows, local))
		}
	}
	return next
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

// Uninstall removes every managed profile (also leftovers found on the router), puts back the hosts' own speed
// limits and the owner's IntelliQoS priorities where appquota set its own, and stops enforcing. The hosts' own profiles were never changed. Idempotent.
// The service is marked uninstalled only once the router holds none of appquota's settings: after a failure it
// keeps enforcing (a restarted service blocks as before) and the removal can be retried.
func (s *Service) Uninstall(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, cycleTimeout)
	defer cancel()
	s.mu.Lock()
	defer s.mu.Unlock()
	rs, err := s.r.State(ctx)
	if err != nil {
		return fmt.Errorf("состояние роутера: %w", err)
	}
	ch := changes{profiles: enforce.Plan(rs.Filter, nil)}
	ch.shapes, ch.shapeLeases = enforce.PlanShapes(rs.Shapes, nil, s.st.Shapes)
	ch.qos, ch.qosLease = enforce.PlanQoS(rs.QoS, nil, s.st.QoS)
	s.status.EnforceError = ""
	if !s.st.Uninstalled {
		// the removal ends with a saved configuration even when there is nothing to remove: an earlier attempt
		// (maybe of another process) may have removed the profiles but not saved them, and a reboot would bring
		// the blocks back
		s.configUnsaved = true
	}
	if ok := s.applyLocked(ctx, ch); !ok.profiles || !ok.shapes || !ok.qos {
		return fmt.Errorf("удаление профилей, лимитов скорости и приоритетов: %s", s.status.EnforceError)
	}
	s.st.Uninstalled = true
	s.dirty = true
	if err := s.saveLocked(); err != nil {
		return fmt.Errorf("сохранение состояния: %w", err)
	}
	s.log.Printf("удаление: профили appquota удалены, лимиты скорости и приоритеты возвращены (%d команд)", len(ch.profiles)+len(ch.shapes)+len(ch.qos))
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
	QoS          []QoSStatus       `json:"qos"` // IntelliQoS schedule entries
	LAN          LANStatus         `json:"lan"`
	Publish      PublishStatus     `json:"publish"` // the page on KeenDNS
	RCI          router.Access     `json:"rci"`     // how the router's RCI is reached (access token)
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
	// Action is "block" or "throttle"; for "throttle" Blocked means the devices are slowed down to Throttle.
	Action   string          `json:"action"`
	Throttle *store.Throttle `json:"throttle_kbps,omitempty"`
	// Always: the rule has neither limits nor windows and is in force all the time (store.Rule.Always).
	Always bool `json:"always,omitempty"`
	// AllowedUntil is the end of "allow for N minutes" (unix seconds) while it lifts the rule.
	AllowedUntil int64 `json:"allowed_until,omitempty"`
	// Scheduled: the rule is in force during its active windows (store.Rule.Scheduled). InSchedule tells whether
	// one is running now, ScheduleChange (unix seconds) when it ends or the next one starts (0 = never).
	Scheduled      bool  `json:"scheduled,omitempty"`
	InSchedule     bool  `json:"in_schedule,omitempty"`
	ScheduleChange int64 `json:"schedule_change,omitempty"`
}

// SetSchedule fills the schedule fields for local time now.
func (rs *RuleStatus) SetSchedule(r store.Rule, now time.Time) {
	if !r.Scheduled() {
		return
	}
	rs.Scheduled, rs.InSchedule = true, policy.InWindows(r.ActiveWindows, now)
	if t := policy.NextChange(r.ActiveWindows, now); !t.IsZero() {
		rs.ScheduleChange = t.Unix()
	}
}

// QoSStatus is an IntelliQoS schedule entry now: Active while in its windows (and not paused).
type QoSStatus struct {
	Category string `json:"category"`
	Priority int    `json:"priority"`
	Active   bool   `json:"active"`
	// Actual is the priority the groupset holds by appquota's order (0 = not set yet). It differs from Priority
	// when two entries of the same priority are in force at once: they take adjacent places.
	Actual int `json:"actual,omitempty"`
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
	s.status.Mode = s.modeLocked()
	s.status.Paused = s.st.Paused
	s.status.Uninstalled = s.st.Uninstalled
	s.status.Warnings = nil
	if !s.status.ClockSynced {
		s.status.Warnings = append(s.status.Warnings, "Часы роутера не синхронизированы: учёт приостановлен, блокировки не меняются.")
	}
	switch {
	case s.status.LastPoll.IsZero():
	case !s.status.NTCE.ServiceEnabled:
		s.status.Warnings = append(s.status.Warnings, "Служба классификации трафика (NTCE) выключена: учёт и блокировки не работают. Включите её кнопкой «Включить классификацию» в «Настройках».")
	case !s.status.NTCE.StatsEnabled:
		s.status.Warnings = append(s.status.Warnings, "Сбор статистики классификации трафика (NTCE) выключен: время не считается. Включите его кнопкой «Включить классификацию» в «Настройках».")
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
			Overrides: s.st.Overrides[r.ID].For(date), Action: store.ActionBlock,
			Always: r.Always(), AllowedUntil: d.AllowedUntil}
		rs.SetSchedule(r, now.In(s.zone))
		if r.Throttles() {
			rs.Action, rs.Throttle = store.ActionThrottle, r.Throttle
		}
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
	want := s.qosWantLocked(now)
	s.status.QoS = make([]QoSStatus, 0, len(s.cfg.QoS))
	for _, q := range s.cfg.QoS {
		_, active := want[q.Category]
		qs := QoSStatus{Category: q.Category, Priority: q.Priority, Active: active}
		if l := s.st.QoS; active && l != nil && slices.Contains(l.Placed, q.Category) {
			qs.Actual = slices.Index(l.Set, q.Category) + 1
		}
		s.status.QoS = append(s.status.QoS, qs)
	}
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
	st.QoS = append([]QoSStatus{}, s.status.QoS...)
	st.RCI = s.r.Access()
	return st
}

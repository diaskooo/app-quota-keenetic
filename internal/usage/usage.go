package usage

import (
	"encoding/json"
	"math"
	"sort"

	"github.com/diaskooo/app-quota-keenetic/internal/router"
)

// Minute is a unix minute: unix seconds / 60.
type Minute int64

// MinuteSet is a set of minutes, serialized as a sorted JSON array.
type MinuteSet map[Minute]struct{}

// Add inserts m and reports whether it was new.
func (s MinuteSet) Add(m Minute) bool {
	if _, ok := s[m]; ok {
		return false
	}
	s[m] = struct{}{}
	return true
}

// CountIn returns how many minutes fall in [from, to).
func (s MinuteSet) CountIn(from, to Minute) int {
	n := 0
	for m := range s {
		if m >= from && m < to {
			n++
		}
	}
	return n
}

// MarshalJSON implements json.Marshaler.
func (s MinuteSet) MarshalJSON() ([]byte, error) {
	out := make([]Minute, 0, len(s))
	for m := range s {
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return json.Marshal(out)
}

// UnmarshalJSON implements json.Unmarshaler.
func (s *MinuteSet) UnmarshalJSON(b []byte) error {
	var in []Minute
	if err := json.Unmarshal(b, &in); err != nil {
		return err
	}
	*s = make(MinuteSet, len(in))
	for _, m := range in {
		(*s)[m] = struct{}{}
	}
	return nil
}

// SlotMinutes is the granularity of traffic accounting. Local midnight is always on a 15-minute boundary
// (every time zone offset is a multiple of 15 minutes), so daily sums stay exact while the state stays small:
// at most 96 entries per day and series.
const SlotMinutes = 15

// ByteLog is traffic per 15-minute slot, keyed by the slot's first minute.
type ByteLog map[Minute]int64

// Add counts n bytes in the slot holding minute m.
func (b ByteLog) Add(m Minute, n int64) { b[m-((m%SlotMinutes)+SlotMinutes)%SlotMinutes] += n }

// SumIn returns the bytes of slots starting in [from, to).
func (b ByteLog) SumIn(from, to Minute) int64 {
	var n int64
	for m, v := range b {
		if m >= from && m < to {
			n += v
		}
	}
	return n
}

// RebootTolerance is how far the estimated boot time may drift before we assume a reboot.
const RebootTolerance = 120 // seconds

// Ledger is the persistent usage accounting: active minutes per rule (union over the rule's hosts) and per
// host, traffic per rule (sum over the hosts) and per host, plus per (rule, host) watermarks of the last
// processed rrd bucket.
type Ledger struct {
	BootEpoch int64 `json:"boot_epoch"`
	// Uptime and SeenEpoch are the router uptime and wall time of the last observation: they tell a reboot
	// from a step of the wall clock (NTP, manual setting), which moves the boot estimate as well.
	Uptime     float64                         `json:"uptime,omitempty"`
	SeenEpoch  int64                           `json:"seen_epoch,omitempty"`
	Watermarks map[string]float64              `json:"watermarks"` // key: rule + "|" + mac -> bucket uptime
	Rule       map[string]MinuteSet            `json:"rule_minutes"`
	Host       map[string]map[string]MinuteSet `json:"host_minutes"` // rule -> mac -> minutes
	RuleBytes  map[string]ByteLog              `json:"rule_bytes,omitempty"`
	HostBytes  map[string]map[string]ByteLog   `json:"host_bytes,omitempty"` // rule -> mac -> bytes
}

// NewLedger returns an empty ledger.
func NewLedger() *Ledger {
	l := &Ledger{}
	l.init()
	return l
}

func (l *Ledger) init() {
	if l.Watermarks == nil {
		l.Watermarks = map[string]float64{}
	}
	if l.Rule == nil {
		l.Rule = map[string]MinuteSet{}
	}
	if l.Host == nil {
		l.Host = map[string]map[string]MinuteSet{}
	}
	if l.RuleBytes == nil {
		l.RuleBytes = map[string]ByteLog{}
	}
	if l.HostBytes == nil {
		l.HostBytes = map[string]map[string]ByteLog{}
	}
}

func wmKey(rule, mac string) string { return rule + "|" + mac }

// ObserveBoot records the router boot time (now - uptime). If the router rebooted, rrd history and its uptime
// stamps start over, so all watermarks are dropped. A reboot is when the boot time moved by more than
// RebootTolerance and either the uptime went back or the router booted after the last observation; otherwise
// the wall clock was stepped, the uptime stamps stay valid and the watermarks are kept (dropping them would
// count the last hour's traffic once more).
func (l *Ledger) ObserveBoot(nowEpoch int64, uptime float64) (rebooted bool) {
	l.init()
	boot := nowEpoch - int64(uptime)
	defer func() { l.Uptime, l.SeenEpoch = uptime, nowEpoch }()
	if l.BootEpoch != 0 && abs64(boot-l.BootEpoch) <= RebootTolerance {
		return false
	}
	first := l.BootEpoch == 0
	l.BootEpoch = boot
	if !first && uptime >= l.Uptime && boot <= l.SeenEpoch {
		return false // clock step
	}
	l.Watermarks = map[string]float64{}
	return !first
}

// Watermark returns the last processed bucket uptime for (rule, mac), 0 if none.
func (l *Ledger) Watermark(rule, mac string) float64 {
	l.init()
	return l.Watermarks[wmKey(rule, mac)]
}

// DetailFor picks the rrd resolution that still covers the gap since the watermark (64 buckets each).
// With no watermark yet, the last hour (detail 1) is used.
func DetailFor(watermark, uptimeNow float64) int {
	if watermark <= 0 {
		return 1
	}
	gap := uptimeNow - watermark
	for _, d := range []int{1, 2} {
		// details 1 and 2 have the same step for every target kind
		if gap <= 62*router.StepSeconds(d) {
			return d
		}
	}
	return 3
}

// Input is one poll result for one host and one rule: the series of every rule target present on the host,
// all at the same detail.
type Input struct {
	Rule      string
	MAC       string
	Threshold int64 // bytes per minute for a minute to count as active
	Detail    int
	Series    []router.Series
	UptimeNow float64
	NowEpoch  int64
	// Blocked reports minutes during which the rule's targets were blocked for this host: traffic seen then is
	// the router dropping retries, not usage. May be nil.
	Blocked func(Minute) bool
}

// Ingest folds closed, not yet processed buckets into the ledger and returns how many minutes were newly
// added to the rule total. Traffic is counted too, except for the blocked share of a bucket (the router's
// dropped retries are not usage). If any series of the batch failed, nothing is ingested and the watermark
// stays, so the same buckets are retried with complete data on the next poll.
//
// A point is stamped with the end of its bucket (router.StepSeconds). When the detail gets coarser (the service
// was away for over an hour), the first bucket after the watermark starts before it: that part was already
// accounted from finer buckets, so only the rest of the bucket is new.
func (l *Ledger) Ingest(in Input) (added int) {
	l.init()
	for _, s := range in.Series {
		if s.Err != nil {
			return 0
		}
	}
	step := router.StepSeconds(in.Detail)
	// the router lists closed buckets only; the newest one is still taken a step later, as a margin
	closedLimit := in.UptimeNow - step
	key := wmKey(in.Rule, in.MAC)
	wm := l.Watermarks[key]

	sum := map[float64]int64{}
	for _, s := range in.Series {
		for _, p := range s.Points {
			if p.Uptime > wm && p.Uptime <= closedLimit {
				sum[p.Uptime] += p.Bytes
			}
		}
	}

	newWM := wm
	if len(sum) == 0 {
		// Nothing closed and unprocessed: either no traffic data at all (all Missing) or only open buckets.
		// Advance to the closed horizon only when the router has no points for any target; otherwise wait.
		if allMissing(in.Series) && closedLimit > wm {
			newWM = closedLimit
		}
		l.Watermarks[key] = newWM
		return 0
	}

	stepMin := int64(step / 60)
	if stepMin < 1 {
		stepMin = 1
	}
	for t, bytes := range sum {
		if t > newWM {
			newWM = t
		}
		n := activeMinutes(bytes, in.Threshold, stepMin)
		epoch := float64(in.NowEpoch) - (in.UptimeNow - t)
		last := Minute(math.Floor(epoch / 60))
		span := stepMin // the bucket's minutes not accounted yet: (last-span, last]
		if covered := int64(math.Floor((wm - (t - step)) / 60)); covered > 0 {
			// The bucket starts before the watermark (t > wm, so covered < stepMin): take the share of its bytes
			// for the rest, and the active minutes the finer buckets did not account, up to the rest's length.
			span = stepMin - covered
			bytes = bytes * span / stepMin
			n -= int64(l.hostMinutesIn(in.Rule, in.MAC, last-Minute(stepMin)+1, last-Minute(span)+1))
			n = min(max(n, 0), span)
		}
		l.spreadBytes(in.Rule, in.MAC, last, span, bytes, in.Blocked)
		for k := int64(0); k < n; k++ {
			m := last - Minute(k)
			if in.Blocked != nil && in.Blocked(m) {
				continue
			}
			if l.add(in.Rule, in.MAC, m) {
				added++
			}
		}
	}
	l.Watermarks[key] = newWM
	return added
}

// spreadBytes adds a bucket's bytes over its minutes (last-span, last], taken as spread evenly: a coarse bucket
// across midnight gives each day its share, not all to the day of its last minute. Minutes when the targets were
// blocked get nothing (the router's dropped retries are not usage); the sum of the rest is kept exactly.
func (l *Ledger) spreadBytes(rule, mac string, last Minute, span, bytes int64, blocked func(Minute) bool) {
	if bytes <= 0 || span <= 0 {
		return
	}
	free := make([]Minute, 0, span)
	for k := span - 1; k >= 0; k-- {
		if m := last - Minute(k); blocked == nil || !blocked(m) {
			free = append(free, m)
		}
	}
	if len(free) == 0 {
		return
	}
	n := int64(len(free))
	total := bytes * n / span
	for i, m := range free {
		share := total / n
		if int64(i) < total%n {
			share++
		}
		l.addBytes(rule, mac, m, share)
	}
}

// hostMinutesIn is how many active minutes of the host the rule has in [from, to).
func (l *Ledger) hostMinutesIn(rule, mac string, from, to Minute) int {
	return l.Host[rule][mac].CountIn(from, to)
}

func (l *Ledger) addBytes(rule, mac string, m Minute, n int64) {
	if n <= 0 {
		return
	}
	if l.RuleBytes[rule] == nil {
		l.RuleBytes[rule] = ByteLog{}
	}
	l.RuleBytes[rule].Add(m, n)
	hosts := l.HostBytes[rule]
	if hosts == nil {
		hosts = map[string]ByteLog{}
		l.HostBytes[rule] = hosts
	}
	if hosts[mac] == nil {
		hosts[mac] = ByteLog{}
	}
	hosts[mac].Add(m, n)
}

// activeMinutes estimates active minutes in a bucket: 1/0 for minute buckets, and for coarse buckets
// bytes/threshold capped by the bucket length.
func activeMinutes(bytes, threshold int64, stepMin int64) int64 {
	if threshold <= 0 || bytes < threshold {
		return 0
	}
	if stepMin == 1 {
		return 1
	}
	n := bytes / threshold
	if n > stepMin {
		n = stepMin
	}
	return n
}

func (l *Ledger) add(rule, mac string, m Minute) (newForRule bool) {
	hosts := l.Host[rule]
	if hosts == nil {
		hosts = map[string]MinuteSet{}
		l.Host[rule] = hosts
	}
	if hosts[mac] == nil {
		hosts[mac] = MinuteSet{}
	}
	hosts[mac].Add(m)
	if l.Rule[rule] == nil {
		l.Rule[rule] = MinuteSet{}
	}
	return l.Rule[rule].Add(m)
}

// Used returns the rule's active minutes in [from, to).
func (l *Ledger) Used(rule string, from, to Minute) int {
	l.init()
	return l.Rule[rule].CountIn(from, to)
}

// UsedByHost returns per-host active minutes of a rule in [from, to).
func (l *Ledger) UsedByHost(rule string, from, to Minute) map[string]int {
	l.init()
	out := map[string]int{}
	for mac, set := range l.Host[rule] {
		if n := set.CountIn(from, to); n > 0 {
			out[mac] = n
		}
	}
	return out
}

// UsedBytes returns the rule's traffic in [from, to) (both on slot boundaries, such as local days).
func (l *Ledger) UsedBytes(rule string, from, to Minute) int64 {
	l.init()
	return l.RuleBytes[rule].SumIn(from, to)
}

// UsedBytesByHost returns per-host traffic of a rule in [from, to).
func (l *Ledger) UsedBytesByHost(rule string, from, to Minute) map[string]int64 {
	l.init()
	out := map[string]int64{}
	for mac, b := range l.HostBytes[rule] {
		if n := b.SumIn(from, to); n > 0 {
			out[mac] = n
		}
	}
	return out
}

// Prune drops minutes and traffic before the given minute.
func (l *Ledger) Prune(before Minute) {
	l.init()
	prune := func(s MinuteSet) {
		for m := range s {
			if m < before {
				delete(s, m)
			}
		}
	}
	for _, s := range l.Rule {
		prune(s)
	}
	for _, hosts := range l.Host {
		for _, s := range hosts {
			prune(s)
		}
	}
	pruneBytes := func(b ByteLog) {
		for m := range b {
			if m < before {
				delete(b, m)
			}
		}
	}
	for _, b := range l.RuleBytes {
		pruneBytes(b)
	}
	for _, hosts := range l.HostBytes {
		for _, b := range hosts {
			pruneBytes(b)
		}
	}
}

func allMissing(ss []router.Series) bool {
	for _, s := range ss {
		if !s.Missing {
			return false
		}
	}
	return true
}

func abs64(x int64) int64 {
	if x < 0 {
		return -x
	}
	return x
}

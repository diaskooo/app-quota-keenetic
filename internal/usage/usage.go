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

// RebootTolerance is how far the estimated boot time may drift before we assume a reboot.
const RebootTolerance = 120 // seconds

// Ledger is the persistent usage accounting: active minutes per rule (union over the rule's hosts)
// and per host, plus per (rule, host) watermarks of the last processed rrd bucket.
type Ledger struct {
	BootEpoch  int64                           `json:"boot_epoch"`
	Watermarks map[string]float64              `json:"watermarks"` // key: rule + "|" + mac -> bucket uptime
	Rule       map[string]MinuteSet            `json:"rule_minutes"`
	Host       map[string]map[string]MinuteSet `json:"host_minutes"` // rule -> mac -> minutes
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
}

func wmKey(rule, mac string) string { return rule + "|" + mac }

// ObserveBoot records the router boot time (now - uptime). If it moved by more than RebootTolerance,
// the router rebooted: rrd history and its uptime stamps start over, so all watermarks are dropped.
func (l *Ledger) ObserveBoot(nowEpoch int64, uptime float64) (rebooted bool) {
	l.init()
	boot := nowEpoch - int64(uptime)
	if l.BootEpoch != 0 && abs64(boot-l.BootEpoch) <= RebootTolerance {
		return false
	}
	first := l.BootEpoch == 0
	l.BootEpoch = boot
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
// added to the rule total. If any series of the batch failed, nothing is ingested and the watermark stays,
// so the same buckets are retried with complete data on the next poll.
func (l *Ledger) Ingest(in Input) (added int) {
	l.init()
	for _, s := range in.Series {
		if s.Err != nil {
			return 0
		}
	}
	step := router.StepSeconds(in.Detail)
	closedLimit := in.UptimeNow - step // a bucket is complete once a full step has passed after its stamp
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
		if n == 0 {
			continue
		}
		epoch := float64(in.NowEpoch) - (in.UptimeNow - t)
		last := Minute(math.Floor(epoch / 60))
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

// Prune drops minutes before the given minute.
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

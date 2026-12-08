package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"sort"

	"github.com/diaskooo/app-quota-keenetic/internal/router"
	"github.com/diaskooo/app-quota-keenetic/internal/usage"
)

// State is the persisted runtime state (/opt/var/appquota/state.json).
type State struct {
	Version int    `json:"version"`
	Day     string `json:"day"` // local date the ledger's "today" refers to
	// Closed is the last closed day: during the next day its history record is written again when its late rrd
	// buckets change it, or when the write at the day's close failed ("" = nothing to update).
	Closed string        `json:"closed_day,omitempty"`
	Ledger *usage.Ledger `json:"ledger"`
	// Seen records when a target was last seen active on a host (mac -> "kind/id" -> unix seconds).
	// "show ntce hosts" lists only applications with open connections, but their rrd history stays
	// for an hour+, so recently seen targets keep being queried after the app is closed.
	Seen map[string]map[string]int64 `json:"seen"`

	Overrides   map[string]Overrides  `json:"overrides"`    // rule -> today's manual actions
	Blocks      map[string][]Interval `json:"blocks"`       // rule -> periods its targets were actually blocked
	Paused      bool                  `json:"paused"`       // global switch: no blocks, accounting continues
	Uninstalled bool                  `json:"uninstalled"`  // after uninstall: never enroll again
	LastRecover int64                 `json:"last_recover"` // unix time of the last "service ntce" auto-recovery
	// Shapes are the device speed limits appquota has set (MAC -> lease). Unlike filter profiles a host has one
	// speed limit, so ownership cannot be told from the router: it is recorded here before the command is sent.
	Shapes map[string]ShapeLease `json:"shapes,omitempty"`
	// QoS is the IntelliQoS order appquota has set, recorded like Shapes. The priorities are a permutation
	// (setting one swaps two groupsets), so the whole order is owned and put back at once.
	QoS *QoSLease `json:"qos_order,omitempty"`

	// Journal is what rules and IntelliQoS schedule entries did over the last JournalDays, oldest first.
	Journal []JournalEntry `json:"journal,omitempty"`
	// FiredRules (rule id) and FiredQoS (groupset) are what is in force as last journaled.
	FiredRules map[string]Firing `json:"fired_rules,omitempty"`
	FiredQoS   map[string]Firing `json:"fired_qos,omitempty"`
}

// QoSLease is the IntelliQoS order (groupsets, first served first) appquota set and the owner's order.
type QoSLease struct {
	Set  []string `json:"set"`
	Orig []string `json:"orig"`
	// Placed are the groupsets appquota moved (the schedule's); the others only shifted.
	Placed  []string `json:"placed,omitempty"`
	Pending bool     `json:"pending,omitempty"` // as in ShapeLease
}

// Clone returns a deep copy (nil stays nil).
func (l *QoSLease) Clone() *QoSLease {
	if l == nil {
		return nil
	}
	return &QoSLease{Set: slices.Clone(l.Set), Orig: slices.Clone(l.Orig), Placed: slices.Clone(l.Placed), Pending: l.Pending}
}

// Equal compares two leases (nil = none).
func (l *QoSLease) Equal(o *QoSLease) bool {
	if l == nil || o == nil {
		return l == o
	}
	return l.Pending == o.Pending && slices.Equal(l.Set, o.Set) && slices.Equal(l.Orig, o.Orig) && slices.Equal(l.Placed, o.Placed)
}

// ShapeLease is a speed limit appquota set on a host and what to put back when it is lifted.
type ShapeLease struct {
	Set  router.Shape  `json:"set"`            // the limit appquota set
	Orig *router.Shape `json:"orig,omitempty"` // the host's own limit before that; nil = none
	// Pending is set (and saved) before commands for this host are sent and cleared once they succeed: until
	// then whatever the router holds is appquota's unfinished change, not the owner's edit.
	Pending bool `json:"pending,omitempty"`
}

// Overrides are the parent's manual actions for one local day.
type Overrides struct {
	Date         string `json:"date"`
	BonusMin     int    `json:"bonus_min"`
	BonusMB      int    `json:"bonus_mb,omitempty"`
	BlockNow     bool   `json:"block_now"`
	UnblockToday bool   `json:"unblock_today"`
	// AllowUntil lifts the rule until this moment (unix seconds): "allow for N minutes". It is a moment, not
	// a part of the day, so it outlives midnight.
	AllowUntil int64 `json:"allow_until,omitempty"`
}

// For returns the overrides if they belong to date, otherwise empty overrides for date
// (an "allow for N minutes" carries over: it may end after midnight).
func (o Overrides) For(date string) Overrides {
	if o.Date != date {
		return Overrides{Date: date, AllowUntil: o.AllowUntil}
	}
	return o
}

// Allowed reports whether "allow for N minutes" lifts the rule at unix time now.
func (o Overrides) Allowed(now int64) bool { return now < o.AllowUntil }

// Interval is a half-open minute range [From, To); To == 0 means still open.
type Interval struct {
	From usage.Minute `json:"from"`
	To   usage.Minute `json:"to,omitempty"`
}

// Contains reports whether m falls in the interval.
func (i Interval) Contains(m usage.Minute) bool { return m >= i.From && (i.To == 0 || m < i.To) }

// NewState returns an empty state.
func NewState() *State {
	return &State{Version: 1, Ledger: usage.NewLedger(), Seen: map[string]map[string]int64{},
		Overrides: map[string]Overrides{}, Blocks: map[string][]Interval{}, Shapes: map[string]ShapeLease{},
		FiredRules: map[string]Firing{}, FiredQoS: map[string]Firing{}}
}

// LoadState reads the state; a missing file yields a fresh state. A corrupt file is an error:
// the caller decides whether to start over (and keeps the broken file for inspection).
func LoadState(path string) (*State, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return NewState(), nil
	}
	if err != nil {
		return nil, fmt.Errorf("read state: %w", err)
	}
	st := NewState()
	if err := json.Unmarshal(raw, st); err != nil {
		return nil, fmt.Errorf("decode state %s: %w", path, err)
	}
	if st.Ledger == nil {
		st.Ledger = usage.NewLedger()
	}
	if st.Seen == nil {
		st.Seen = map[string]map[string]int64{}
	}
	if st.Overrides == nil {
		st.Overrides = map[string]Overrides{}
	}
	if st.Blocks == nil {
		st.Blocks = map[string][]Interval{}
	}
	if st.Shapes == nil {
		st.Shapes = map[string]ShapeLease{}
	}
	if st.FiredRules == nil {
		st.FiredRules = map[string]Firing{}
	}
	if st.FiredQoS == nil {
		st.FiredQoS = map[string]Firing{}
	}
	return st, nil
}

// SaveState writes the state atomically.
func SaveState(path string, st *State) error {
	raw, err := json.Marshal(st)
	if err != nil {
		return fmt.Errorf("encode state: %w", err)
	}
	return WriteFileAtomic(path, raw, 0o644)
}

// DayRecord is the daily summary kept in history.json.
type DayRecord struct {
	Date  string             `json:"date"`
	Rules map[string]RuleDay `json:"rules"`
}

// RuleDay is a rule's usage on one day: active minutes and traffic of the rule's targets, in total and per device.
type RuleDay struct {
	Minutes   int              `json:"minutes"`
	Hosts     map[string]int   `json:"hosts,omitempty"`
	Bytes     int64            `json:"bytes,omitempty"`
	HostBytes map[string]int64 `json:"host_bytes,omitempty"`
}

// LoadHistory reads history.json (missing file = empty history), oldest first.
func LoadHistory(path string) ([]DayRecord, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read history: %w", err)
	}
	var h []DayRecord
	if err := json.Unmarshal(raw, &h); err != nil {
		return nil, fmt.Errorf("decode history %s: %w", path, err)
	}
	return h, nil
}

// AppendHistory adds or replaces the record for rec.Date, keeps the newest `keep` days and writes atomically.
func AppendHistory(path string, rec DayRecord, keep int) error {
	h, err := LoadHistory(path)
	if err != nil {
		return err
	}
	replaced := false
	for i := range h {
		if h[i].Date == rec.Date {
			h[i] = rec
			replaced = true
		}
	}
	if !replaced {
		h = append(h, rec)
	}
	sort.Slice(h, func(i, j int) bool { return h[i].Date < h[j].Date })
	if keep > 0 && len(h) > keep {
		h = h[len(h)-keep:]
	}
	raw, err := json.Marshal(h)
	if err != nil {
		return fmt.Errorf("encode history: %w", err)
	}
	return WriteFileAtomic(path, raw, 0o644)
}

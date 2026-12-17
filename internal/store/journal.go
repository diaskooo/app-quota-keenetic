package store

// JournalDays is how long the journal keeps its entries.
const JournalDays = 7

// journalMax caps the journal whatever its age: a flapping rule must not grow state.json without bound.
const journalMax = 2000

// Journal entry kinds: a quota rule or an IntelliQoS schedule entry.
const (
	JournalRule = "rule"
	JournalQoS  = "qos"
)

// Journal events: came into force, still in force for another reason (or priority), no longer in force.
const (
	JournalOn     = "on"
	JournalChange = "change"
	JournalOff    = "off"
)

// Causes of a JournalOff entry.
const (
	CausePaused   = "paused"   // pause, service switched off or uninstalled
	CauseDisabled = "disabled" // the rule or schedule entry was switched off
	CauseDeleted  = "deleted"  // the rule or schedule entry was removed
	CauseUnblock  = "unblock"  // "unblock today"
	CauseAllow    = "allow"    // "allow for N minutes"
	CauseDay      = "day"      // a new day reset the limits and the manual block
	CauseWindow   = "window"   // an allowed window began (rule) or the schedule window ended (qos)
	CauseSchedule = "schedule" // the active window of a scheduled rule ended
	CauseLimit    = "limit"    // the limit was raised: a bonus or a rule edit
	CauseCancel   = "cancel"   // the manual block was cancelled
	CauseChanged  = "changed"  // the rule's settings no longer ask for it
)

// JournalEntry is one change of what a rule or an IntelliQoS schedule entry does. Names are copied at the time,
// so the entry stays readable after the rule is renamed or removed.
type JournalEntry struct {
	At    int64  `json:"at"` // unix seconds
	Kind  string `json:"kind"`
	Event string `json:"event"`
	// rule
	Rule     string    `json:"rule,omitempty"`
	Name     string    `json:"name,omitempty"`
	Group    string    `json:"group,omitempty"`  // group id
	Action   string    `json:"action,omitempty"` // ActionBlock | ActionThrottle
	Throttle *Throttle `json:"throttle_kbps,omitempty"`
	Reason   string    `json:"reason,omitempty"` // policy reason in force (on, change)
	Prev     string    `json:"prev,omitempty"`   // the reason before (change, off)
	// qos
	Category string `json:"category,omitempty"`
	Priority int    `json:"priority,omitempty"` // priority in force (on, change)
	PrevPrio int    `json:"prev_priority,omitempty"`

	Cause  string `json:"cause,omitempty"` // off: why it ended
	Since  int64  `json:"since,omitempty"` // off: when it came into force, unix seconds
	DryRun bool   `json:"dry_run,omitempty"`
}

// Firing is a rule or schedule entry in force as last journaled, so a restart does not log it again.
type Firing struct {
	Reason   string `json:"reason,omitempty"`
	Priority int    `json:"priority,omitempty"`
	Name     string `json:"name,omitempty"`
	Group    string `json:"group,omitempty"`
	Since    int64  `json:"since"`
}

// AddJournal appends an entry and drops entries older than JournalDays before it (and the oldest over the cap).
func (st *State) AddJournal(e JournalEntry) {
	st.Journal = append(st.Journal, e)
	st.PruneJournal(e.At)
}

// PruneJournal drops entries older than JournalDays before now (unix seconds) and the oldest over the cap.
func (st *State) PruneJournal(now int64) {
	cutoff := now - JournalDays*24*3600
	i := 0
	for i < len(st.Journal) && st.Journal[i].At < cutoff {
		i++
	}
	if n := len(st.Journal) - i; n > journalMax {
		i += n - journalMax
	}
	if i > 0 {
		st.Journal = append(st.Journal[:0:0], st.Journal[i:]...)
	}
}

package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"regexp"
	"strings"

	"github.com/diaskooo/app-quota-keenetic/internal/router"
)

// Defaults.
const (
	DefaultPollIntervalSec = 300
	DefaultThresholdBytes  = 512 * 1024
	DefaultListen          = "127.0.0.1:8091"
	// LANAuto serves the page on the router's home-network address (bridge br0) at DefaultLANPort; LANOff
	// disables the home-network address. Any other value of lan_listen is an explicit "ip:port".
	LANAuto = "auto"
	LANOff  = "off"

	// Modes: "dry-run" accounts and shows what would be done, "run" also blocks. "" (an older config) means
	// the mode the service was started with.
	ModeDryRun     = "dry-run"
	ModeRun        = "run"
	DefaultLANPort = 8091
)

// Config is the user configuration (/opt/etc/appquota/config.json).
type Config struct {
	Version         int    `json:"version"`
	Enabled         bool   `json:"enabled"`
	Mode            string `json:"mode,omitempty"`
	PollIntervalSec int    `json:"poll_interval_sec"`
	ThresholdBytes  int64  `json:"active_threshold_bytes"`
	Listen          string `json:"listen"`
	// LANListen is the second address, on the router's home network, so the page opens at
	// http://<router IP>:<port> without KeenDNS: LANAuto (default), LANOff or "ip:port".
	LANListen       string  `json:"lan_listen"`
	NTCEAutorecover bool    `json:"ntce_autorecover"`
	Groups          []Group `json:"groups"`
	Rules           []Rule  `json:"rules"`
	// QoS changes IntelliQoS priorities of application groupsets for the whole network on a schedule.
	QoS []QoSEntry `json:"qos,omitempty"`
}

// QoSEntry gives an IntelliQoS groupset (router.QoSCategories) a priority during its windows; outside them the
// owner's priority is back. One entry per groupset.
type QoSEntry struct {
	Category string   `json:"category"`
	Priority int      `json:"priority"` // 1 = served first … 7 = served last
	Enabled  bool     `json:"enabled"`
	Windows  []Window `json:"windows"`
}

// Group is a set of devices sharing one quota per rule.
type Group struct {
	ID    string   `json:"id"`
	Name  string   `json:"name"`
	Hosts []string `json:"hosts"` // MAC addresses, lower case
}

// Target is an NTCE application or group, with its short name for filter profiles.
type Target struct {
	Kind  router.TargetKind `json:"kind"`
	ID    int               `json:"id"`
	Short string            `json:"short"`
	// Group is the catalog group (category) of an application target, 0 if unknown (older configs).
	// It lets validation reject an application whose category is already a target of the same rule.
	Group int `json:"group,omitempty"`
}

// FillGroups sets the missing Group of application targets from the catalog (groupOf: application id ->
// group id, 0 = unknown) and reports whether anything changed. Older configs and hand-edited files have no
// Group, so without this validation cannot see an application whose category is in the same rule.
func (c *Config) FillGroups(groupOf func(app int) int) bool {
	changed := false
	for i := range c.Rules {
		for j := range c.Rules[i].Targets {
			t := &c.Rules[i].Targets[j]
			if t.Kind == router.KindApplication && t.Group == 0 {
				if g := groupOf(t.ID); g > 0 {
					t.Group, changed = g, true
				}
			}
		}
	}
	return changed
}

// RouterTarget returns the router-level identity of the target.
func (t Target) RouterTarget() router.Target { return router.Target{Kind: t.Kind, ID: t.ID} }

// Limits are a daily amount on weekdays and on weekends: minutes (limit_min) or megabytes (limit_mb).
type Limits struct {
	Weekday int `json:"weekday"`
	Weekend int `json:"weekend"`
}

// MiB is one megabyte of limit_mb (the UI shows sizes in binary units).
const MiB = 1 << 20

// MaxLimitMB caps limit_mb at 1 TiB per day.
const MaxLimitMB = 1 << 20

// Window is an allowed time range on the listed days. A window whose To is not after From
// crosses midnight and belongs to the day it starts on.
type Window struct {
	Days []string `json:"days"`
	From string   `json:"from"` // HH:MM
	To   string   `json:"to"`   // HH:MM, "24:00" allowed
}

// Rule is a daily quota for a set of targets applied to a group: active minutes (LimitMin), traffic (LimitMB)
// or both — the targets are blocked once either is used up — and allowed time windows. A rule with neither
// limits nor windows is in force all the time (Always). A rule with ActiveWindows is the opposite of Windows: it is
// in force during them and at no other time (Scheduled), so it has no limits or Windows.
type Rule struct {
	ID             string   `json:"id"`
	Name           string   `json:"name"`
	Enabled        bool     `json:"enabled"`
	Group          string   `json:"group"`
	Targets        []Target `json:"targets"`
	ThresholdBytes int64    `json:"threshold_bytes,omitempty"` // 0 = config default
	LimitMin       *Limits  `json:"limit_min,omitempty"`       // nil = no time limit
	LimitMB        *Limits  `json:"limit_mb,omitempty"`        // nil = no traffic limit
	Windows        []Window `json:"windows,omitempty"`         // empty = allowed all day
	ActiveWindows  []Window `json:"active_windows,omitempty"`  // when a scheduled rule is in force
	// Action is what happens while the rule is in force (a limit used up, outside the windows, "block now"):
	// block the targets (default) or slow down the devices of the group as a whole.
	Action   string    `json:"action,omitempty"`
	Throttle *Throttle `json:"throttle_kbps,omitempty"` // speed of the devices for action "throttle"
}

// Rule actions.
const (
	ActionBlock    = "block"
	ActionThrottle = "throttle"
)

// Always reports whether the rule is in force all the time: it has no limits and no windows, so its targets
// are blocked (or, for action "throttle", its devices slowed down) until the parent lifts it.
func (r Rule) Always() bool { return !r.Scheduled() && !r.limited() }

// Scheduled reports whether the rule is in force exactly during its ActiveWindows.
func (r Rule) Scheduled() bool { return len(r.ActiveWindows) > 0 }

// Counts reports whether the rule depends on use: an always or a scheduled rule has nothing to count.
func (r Rule) Counts() bool { return !r.Scheduled() && r.limited() }

func (r Rule) limited() bool { return r.LimitMin != nil || r.LimitMB != nil || len(r.Windows) > 0 }

// Throttles reports whether the rule slows the devices down instead of blocking its targets.
func (r Rule) Throttles() bool { return r.Action == ActionThrottle }

// AllTraffic reports whether the rule counts all traffic of its devices (a router.KindHost target) rather than
// NTCE applications and categories.
func (r Rule) AllTraffic() bool {
	for _, t := range r.Targets {
		if t.Kind == router.KindHost {
			return true
		}
	}
	return false
}

// Throttle is a device speed limit, kbit/s (the router's "Traffic shaper": 64…100000).
type Throttle struct {
	Down int `json:"down"`         // to the device
	Up   int `json:"up,omitempty"` // from the device; 0 = same as down
}

// Shape is the router speed limit for this throttle.
func (t Throttle) Shape() router.Shape { return router.Shape{Rate: t.Down, Upstream: t.Up}.Normalize() }

// Threshold returns the effective "active minute" threshold of a rule.
func (c *Config) Threshold(r Rule) int64 {
	if r.ThresholdBytes > 0 {
		return r.ThresholdBytes
	}
	return c.ThresholdBytes
}

// GroupByID finds a group.
func (c *Config) GroupByID(id string) (Group, bool) {
	for _, g := range c.Groups {
		if g.ID == id {
			return g, true
		}
	}
	return Group{}, false
}

// ApplyDefaults fills zero values with defaults.
func (c *Config) ApplyDefaults() {
	if c.Version == 0 {
		c.Version = 1
	}
	if c.PollIntervalSec == 0 {
		c.PollIntervalSec = DefaultPollIntervalSec
	}
	if c.ThresholdBytes == 0 {
		c.ThresholdBytes = DefaultThresholdBytes
	}
	if c.Listen == "" {
		c.Listen = DefaultListen
	}
	if c.LANListen == "" {
		c.LANListen = LANAuto
	}
	// a hand-edited file may leave the lists out: the API serves [] (as docs/config.md says), not null
	if c.Groups == nil {
		c.Groups = []Group{}
	}
	if c.Rules == nil {
		c.Rules = []Rule{}
	}
	for gi := range c.Groups {
		if c.Groups[gi].Hosts == nil {
			c.Groups[gi].Hosts = []string{}
		}
		for hi, h := range c.Groups[gi].Hosts {
			c.Groups[gi].Hosts[hi] = strings.ToLower(strings.TrimSpace(h))
		}
	}
}

var (
	idRe    = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)
	macRe   = regexp.MustCompile(`^([0-9a-f]{2}:){5}[0-9a-f]{2}$`)
	shortRe = regexp.MustCompile(`^[A-Za-z0-9._+-]+$`)
	hhmmRe  = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$|^24:00$`)
	dayIDs  = map[string]bool{"mon": true, "tue": true, "wed": true, "thu": true, "fri": true, "sat": true, "sun": true}
)

// ValidShort reports whether an NTCE short name can be used in a filter profile command (no spaces or quotes;
// a few service entries of the catalog, such as "Keenetic Cloud", have them).
func ValidShort(s string) bool { return shortRe.MatchString(s) }

// Validate checks the config and returns all problems found, joined.
func (c *Config) Validate() error {
	var errs []error
	add := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }

	if c.Version != 1 {
		add("version: поддерживается только 1, получено %d", c.Version)
	}
	if c.Mode != "" && c.Mode != ModeDryRun && c.Mode != ModeRun {
		add("mode: %q или %q, получено %q", ModeDryRun, ModeRun, c.Mode)
	}
	if c.PollIntervalSec < 60 || c.PollIntervalSec > 3600 {
		add("poll_interval_sec: должно быть от 60 до 3600, получено %d", c.PollIntervalSec)
	}
	if c.ThresholdBytes < 1024 {
		add("active_threshold_bytes: минимум 1024, получено %d", c.ThresholdBytes)
	}
	if !strings.HasPrefix(c.Listen, "127.0.0.1:") {
		add("listen: сервис должен слушать только 127.0.0.1, получено %q", c.Listen)
	}
	if c.LANListen != "" && c.LANListen != LANAuto && c.LANListen != LANOff {
		if err := validateLANListen(c.LANListen); err != nil {
			add("lan_listen: %v", err)
		}
	}

	groups := map[string]bool{}
	for i, g := range c.Groups {
		where := fmt.Sprintf("groups[%d] (%s)", i, g.ID)
		if !idRe.MatchString(g.ID) {
			add("%s: id должен состоять из a-z, 0-9, _ и -", where)
		}
		if groups[g.ID] {
			add("%s: id повторяется", where)
		}
		groups[g.ID] = true
		if strings.TrimSpace(g.Name) == "" {
			add("%s: пустое имя", where)
		}
		seen := map[string]bool{}
		for _, h := range g.Hosts {
			if !macRe.MatchString(h) {
				add("%s: некорректный MAC %q", where, h)
			}
			if seen[h] {
				add("%s: MAC %s повторяется", where, h)
			}
			seen[h] = true
		}
	}

	rules := map[string]bool{}
	for i, r := range c.Rules {
		where := fmt.Sprintf("rules[%d] (%s)", i, r.ID)
		if !idRe.MatchString(r.ID) {
			add("%s: id должен состоять из a-z, 0-9, _ и -", where)
		}
		if rules[r.ID] {
			add("%s: id повторяется", where)
		}
		rules[r.ID] = true
		if strings.TrimSpace(r.Name) == "" {
			add("%s: пустое имя", where)
		}
		if !groups[r.Group] {
			add("%s: группа %q не существует", where, r.Group)
		}
		if len(r.Targets) == 0 {
			add("%s: нет ни одного приложения или категории", where)
		}
		if r.AllTraffic() {
			// all traffic of the devices: counted by the router itself, cannot be blocked by a filter profile
			if len(r.Targets) != 1 {
				add("%s: «весь трафик» считается без приложений и категорий — уберите их из правила", where)
			}
			if !r.Throttles() {
				add("%s: для «всего трафика» доступно только действие \"throttle\" (замедлить устройства)", where)
			}
		}
		tseen := map[router.Target]bool{}
		ruleGroups := map[int]string{}
		for _, t := range r.Targets {
			if t.Kind == router.KindGroup {
				ruleGroups[t.ID] = t.Short
			}
		}
		for _, t := range r.Targets {
			if t.Kind == router.KindHost {
				if t.ID != 0 || t.Short != "" || t.Group != 0 {
					add("%s: у цели «весь трафик» не бывает id, short и group", where)
				}
				continue
			}
			if t.Kind != router.KindApplication && t.Kind != router.KindGroup {
				add("%s: неизвестный тип цели %q", where, t.Kind)
			}
			if t.ID < 0 {
				add("%s: отрицательный id цели %d", where, t.ID)
			}
			if strings.TrimSpace(t.Short) == "" {
				add("%s: у цели %s/%d нет short-имени", where, t.Kind, t.ID)
			} else if !ValidShort(t.Short) {
				add("%s: цель %q нельзя использовать в профиле фильтра (пробелы или спецсимволы в имени)", where, t.Short)
			}
			if tseen[t.RouterTarget()] {
				add("%s: цель %s/%d повторяется", where, t.Kind, t.ID)
			}
			if t.Kind == router.KindApplication && t.Group != 0 {
				if g, ok := ruleGroups[t.Group]; ok {
					add("%s: приложение %q уже входит в выбранную категорию %q — уберите приложение или категорию", where, t.Short, g)
				}
			}
			if t.Kind != router.KindApplication && t.Group != 0 {
				add("%s: у категории %q не может быть поля group", where, t.Short)
			}
			if t.Group < 0 {
				add("%s: отрицательный group у цели %q", where, t.Short)
			}
			tseen[t.RouterTarget()] = true
		}
		if r.ThresholdBytes != 0 && r.ThresholdBytes < 1024 {
			add("%s: threshold_bytes минимум 1024, получено %d", where, r.ThresholdBytes)
		}
		switch r.Action {
		case "", ActionBlock:
			// without limits and windows the targets are blocked all the time
			if r.Throttle != nil {
				add("%s: throttle_kbps задаётся только для action \"throttle\"", where)
			}
		case ActionThrottle:
			// without limits and windows the devices are slowed down all the time
			if r.Throttle == nil {
				add("%s: для action \"throttle\" нужна скорость throttle_kbps", where)
			} else {
				if r.Throttle.Down < router.MinShapeKbps || r.Throttle.Down > router.MaxShapeKbps {
					add("%s: throttle_kbps.down должно быть от %d до %d кбит/с, получено %d", where, router.MinShapeKbps, router.MaxShapeKbps, r.Throttle.Down)
				}
				if r.Throttle.Up != 0 && (r.Throttle.Up < router.MinShapeKbps || r.Throttle.Up > router.MaxShapeKbps) {
					add("%s: throttle_kbps.up должно быть 0 (как down) или от %d до %d кбит/с, получено %d", where, router.MinShapeKbps, router.MaxShapeKbps, r.Throttle.Up)
				}
			}
		default:
			add("%s: неизвестное действие %q (block или throttle)", where, r.Action)
		}
		checkLimits := func(field string, l *Limits, maxV int) {
			if l == nil {
				return
			}
			for _, v := range []struct {
				name string
				val  int
			}{{"weekday", l.Weekday}, {"weekend", l.Weekend}} {
				if v.val < 0 || v.val > maxV {
					add("%s: %s.%s должно быть от 0 до %d, получено %d", where, field, v.name, maxV, v.val)
				}
			}
		}
		checkLimits("limit_min", r.LimitMin, 1440)
		checkLimits("limit_mb", r.LimitMB, MaxLimitMB)
		checkWindows(where+" windows", r.Windows, add)
		checkWindows(where+" active_windows", r.ActiveWindows, add)
		if r.Scheduled() && r.limited() {
			add("%s: active_windows нельзя сочетать с лимитами и windows — сделайте второе правило", where)
		}
	}

	qos := map[string]bool{}
	for i, q := range c.QoS {
		where := fmt.Sprintf("qos[%d] (%s)", i, q.Category)
		if _, ok := router.QoSDefault(q.Category); !ok {
			add("%s: неизвестная группа приложений %q", where, q.Category)
		}
		if qos[q.Category] {
			add("%s: группа повторяется — объедините интервалы в одной записи", where)
		}
		qos[q.Category] = true
		if q.Priority < router.QoSTop || q.Priority > router.QoSBottom {
			add("%s: priority должно быть от %d до %d, получено %d", where, router.QoSTop, router.QoSBottom, q.Priority)
		}
		if len(q.Windows) == 0 {
			add("%s: не заданы интервалы времени", where)
		}
		checkWindows(where+" windows", q.Windows, add)
	}
	return errors.Join(errs...)
}

func checkWindows(where string, ws []Window, add func(string, ...any)) {
	for wi, w := range ws {
		ww := fmt.Sprintf("%s[%d]", where, wi)
		if len(w.Days) == 0 {
			add("%s: не указаны дни", ww)
		}
		for _, d := range w.Days {
			if !dayIDs[d] {
				add("%s: неизвестный день %q (mon..sun)", ww, d)
			}
		}
		if !hhmmRe.MatchString(w.From) || w.From == "24:00" {
			add("%s: from должно быть HH:MM, получено %q", ww, w.From)
		}
		if !hhmmRe.MatchString(w.To) {
			add("%s: to должно быть HH:MM или 24:00, получено %q", ww, w.To)
		}
		if w.From == w.To {
			add("%s: пустое окно (from = to)", ww)
		}
	}
}

// validateLANListen accepts "<private IPv4>:<port>": a concrete address of the home network, never 0.0.0.0
// (that would also listen on the WAN side) and never a public address.
func validateLANListen(s string) error {
	ap, err := netip.ParseAddrPort(s)
	if err != nil || ap.Port() == 0 {
		return fmt.Errorf("ожидается \"auto\", \"off\" или адрес роутера в домашней сети с портом, например 192.168.1.1:8091, получено %q", s)
	}
	if ip := ap.Addr(); !ip.Is4() || !ip.IsPrivate() {
		return fmt.Errorf("нужен частный IPv4-адрес роутера (10.x, 172.16–31.x, 192.168.x), получено %q", ip)
	}
	return nil
}

// LoadConfig reads, defaults and validates a config file.
func LoadConfig(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}
	return ParseConfig(raw)
}

// EmptyConfig is the config of a new installation: no groups and rules, observation mode.
func EmptyConfig() *Config {
	c := &Config{Version: 1, Enabled: true, Mode: ModeDryRun, Groups: []Group{}, Rules: []Rule{}}
	c.ApplyDefaults()
	return c
}

// EnsureConfig writes EmptyConfig to path when there is no file yet (a new installation: the release archives
// do not carry a config, so that an update never overwrites one). It reports whether the file was created.
func EnsureConfig(path string) (bool, error) {
	if _, err := os.Stat(path); err == nil || !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if err := SaveConfig(path, EmptyConfig()); err != nil {
		return false, err
	}
	return true, nil
}

// ParseConfig decodes, defaults and validates a config. Unknown fields are rejected.
func ParseConfig(raw []byte) (*Config, error) {
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	var c Config
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("разбор конфигурации: %w", err)
	}
	c.ApplyDefaults()
	if err := c.Validate(); err != nil {
		return nil, fmt.Errorf("конфигурация не принята:\n%w", err)
	}
	return &c, nil
}

// SaveConfig validates and atomically writes the config.
func SaveConfig(path string, c *Config) error {
	if err := c.Validate(); err != nil {
		return fmt.Errorf("конфигурация не принята:\n%w", err)
	}
	raw, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return fmt.Errorf("encode config: %w", err)
	}
	return WriteFileAtomic(path, append(raw, '\n'), 0o644)
}

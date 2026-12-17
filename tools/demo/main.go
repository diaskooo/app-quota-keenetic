// Command demo serves the appquota web UI with synthetic data, without a router: for working on the page
// and for the README screenshots. Devices, MACs and traffic are made up (MACs from the ranges in AGENTS.md).
//
//	go run ./tools/demo            # http://127.0.0.1:8090
//	go run ./tools/demo -lang en   # the made-up names (groups, devices, rules) in English
//	go run ./tools/demo -listen 127.0.0.1:9000
//	go run ./tools/demo -export _site   # static demo for GitHub Pages (see .github/workflows/pages.yml)
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"math"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/diaskooo/app-quota-keenetic/internal/policy"
	"github.com/diaskooo/app-quota-keenetic/internal/router"
	"github.com/diaskooo/app-quota-keenetic/internal/service"
	"github.com/diaskooo/app-quota-keenetic/internal/store"
	"github.com/diaskooo/app-quota-keenetic/internal/update"
	"github.com/diaskooo/app-quota-keenetic/internal/web"
)

const (
	tablet = "02:00:00:00:0a:01"
	phone  = "02:00:00:00:0a:02"
	laptop = "00:00:5e:00:53:01"
	tv     = "00:00:5e:00:53:02"
	guest  = "02:00:00:00:00:07"
)

var hostNames = map[string]string{tablet: "Планшет", phone: "Телефон", laptop: "Ноутбук", tv: "Телевизор", guest: "Galaxy-A15"}

// texts are the made-up names and messages of the demo in English; the Russian text is the key, as in the UI.
var texts = map[string]map[string]string{"en": {
	"Планшет": "Tablet", "Телефон": "Phone", "Ноутбук": "Laptop", "Телевизор": "TV",
	"Дети": "Kids", "Гостиная": "Living room", "Игры": "Games", "Загрузки": "Downloads", "Торренты": "Torrents", "Соцсети": "Social", "Весь интернет": "All internet", "Ночь": "Night",
	"Игры: лимит исчерпан, доступ закрыт.": "Games: limit used up, access closed.",
	"TikTok: добавлено 15 мин.":            "TikTok: 15 min added.",
	"Настройки изменены.":                  "Settings changed.",
	"в демо-режиме недоступно":             "not available in demo mode",
	"это не похоже на токен":               "this does not look like a token",
}}

// demoLangs are the languages of the made-up data; the static demo has a set for each.
var demoLangs = []string{"ru", "en"}

// t is the demo's text in its language.
func (d *demo) t(ru string) string {
	if s, ok := texts[d.lang][ru]; ok {
		return s
	}
	return ru
}

func (d *demo) hostName(mac string) string { return d.t(hostNames[mac]) }

// apps are the NTCE applications and groups the demo traffic uses.
var apps = []struct {
	t     router.Target
	short string
	long  string
	group string
}{
	{router.Target{Kind: router.KindApplication, ID: 28}, "youtube", "YouTube", "Streaming"},
	{router.Target{Kind: router.KindApplication, ID: 2087}, "youtube-kids", "YouTube Kids", "Streaming"},
	{router.Target{Kind: router.KindApplication, ID: 1501}, "tiktok", "TikTok", "Social networks"},
	{router.Target{Kind: router.KindApplication, ID: 340}, "roblox", "Roblox", "Gaming"},
	{router.Target{Kind: router.KindApplication, ID: 89}, "netflix", "Netflix", "Streaming"},
	{router.Target{Kind: router.KindApplication, ID: 61}, "telegram", "Telegram", "Messaging"},
	{router.Target{Kind: router.KindApplication, ID: 512}, "steam", "Steam", "Gaming"},
}

// groups are the demo's NTCE categories (application groups).
var groups = []router.CatalogItem{
	{Kind: router.KindGroup, ID: 2050, Short: "gaming", Long: "Gaming"},
	{Kind: router.KindGroup, ID: 2055, Short: "messaging", Long: "Messaging"},
	{Kind: router.KindGroup, ID: 2056, Short: "streaming", Long: "Streaming"},
	{Kind: router.KindGroup, ID: 2061, Short: "social-networks", Long: "Social networks"},
}

func groupID(name string) int {
	for _, g := range groups {
		if g.Long == name {
			return g.ID
		}
	}
	return 0
}

type demo struct {
	lang   string // of the made-up names: "ru" or "en"
	mu     sync.Mutex
	cfg    *store.Config
	status service.Status
	start  time.Time
	ov     map[string]store.Overrides // today's manual actions per rule
}

func main() {
	listen := flag.String("listen", "127.0.0.1:8090", "address")
	exportDir := flag.String("export", "", "write the static demo (page, mock.js, API snapshots in every language) to this directory and exit")
	lang := flag.String("lang", "ru", "language of the made-up names: ru or en")
	flag.Parse()
	if *exportDir != "" {
		if err := export(*exportDir); err != nil {
			log.Fatalf("экспорт: %v", err)
		}
		log.Printf("статическое демо записано в %s", *exportDir)
		return
	}
	if !slices.Contains(demoLangs, *lang) {
		log.Fatalf("-lang: одно из %v", demoLangs)
	}
	log.Printf("demo UI: http://%s (вход: любое имя, пароль demo)", *listen)
	log.Fatal(http.ListenAndServe(*listen, web.NewHandler(newDemo(*lang), time.Now)))
}

func newDemo(lang string) *demo {
	d := &demo{lang: lang}
	cfg := &store.Config{
		Version: 1, Enabled: true, Mode: store.ModeRun, PollIntervalSec: 300, ThresholdBytes: 512 << 10, Listen: "127.0.0.1:8091", LANListen: store.LANAuto, NTCEAutorecover: true,
		Groups: []store.Group{
			{ID: "kids", Name: d.t("Дети"), Hosts: []string{tablet, phone}},
			{ID: "living", Name: d.t("Гостиная"), Hosts: []string{tv}},
		},
		Rules: []store.Rule{
			{ID: "youtube", Name: "YouTube", Enabled: true, Group: "kids",
				Targets:  []store.Target{{Kind: router.KindApplication, ID: 28, Short: "youtube"}, {Kind: router.KindApplication, ID: 2087, Short: "youtube-kids"}},
				LimitMin: &store.Limits{Weekday: 120, Weekend: 180},
				Windows:  []store.Window{{Days: []string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"}, From: "07:00", To: "22:00"}}},
			{ID: "games", Name: d.t("Игры"), Enabled: true, Group: "kids",
				Targets:  []store.Target{{Kind: router.KindGroup, ID: 2050, Short: "gaming"}},
				LimitMin: &store.Limits{Weekday: 60, Weekend: 180},
				Windows: []store.Window{
					{Days: []string{"mon", "tue", "wed", "thu", "fri"}, From: "15:00", To: "21:00"},
					{Days: []string{"sat", "sun"}, From: "09:00", To: "00:30"}}},
			{ID: "tiktok", Name: "TikTok", Enabled: true, Group: "kids",
				Targets:  []store.Target{{Kind: router.KindApplication, ID: 1501, Short: "tiktok"}},
				LimitMin: &store.Limits{Weekday: 30, Weekend: 60}},
			{ID: "downloads", Name: d.t("Загрузки"), Enabled: true, Group: "kids",
				Targets: []store.Target{{Kind: router.KindApplication, ID: 512, Short: "steam", Group: 2050}},
				LimitMB: &store.Limits{Weekday: 2048, Weekend: 5120}},
			// no limits and no windows: blocked all the time
			{ID: "torrents", Name: d.t("Торренты"), Enabled: true, Group: "kids",
				Targets: []store.Target{{Kind: router.KindApplication, ID: 61, Short: "bittorrent"}}},
			{ID: "social", Name: d.t("Соцсети"), Enabled: true, Group: "kids",
				Targets:  []store.Target{{Kind: router.KindGroup, ID: 2061, Short: "social-networks"}},
				LimitMin: &store.Limits{Weekday: 60, Weekend: 90},
				Action:   store.ActionThrottle, Throttle: &store.Throttle{Down: 1024, Up: 512}},
			{ID: "internet", Name: d.t("Весь интернет"), Enabled: true, Group: "kids",
				Targets: []store.Target{{Kind: router.KindHost}},
				LimitMB: &store.Limits{Weekday: 3072, Weekend: 5120},
				Action:  store.ActionThrottle, Throttle: &store.Throttle{Down: 128}},
			// in force by its hours
			{ID: "night", Name: d.t("Ночь"), Enabled: true, Group: "kids",
				Targets:       []store.Target{{Kind: router.KindHost}},
				ActiveWindows: []store.Window{{Days: []string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"}, From: "23:00", To: "07:00"}},
				Action:        store.ActionThrottle, Throttle: &store.Throttle{Down: 1024}},
			{ID: "tv", Name: "Netflix", Enabled: false, Group: "living",
				Targets:  []store.Target{{Kind: router.KindApplication, ID: 89, Short: "netflix"}},
				LimitMin: &store.Limits{Weekday: 90, Weekend: 180}},
		},
		QoS: []store.QoSEntry{{Category: "streaming", Priority: 7, Enabled: true,
			Windows: []store.Window{{Days: []string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"}, From: "09:00", To: "18:00"}}}},
	}
	now := time.Now()
	d.cfg, d.start, d.ov = cfg, now.Add(-26*time.Hour), map[string]store.Overrides{"tiktok": {BonusMin: 15}}
	d.status = service.Status{
		Version: "demo", Mode: service.ModeRun, StartedAt: d.start, ClockSynced: true, Uptime: 93600,
		NTCE: router.NTCEHealth{ServiceEnabled: true, StatsEnabled: true, DatabaseHosts: 5}, LAN: demoLAN(store.LANAuto),
		Publish: service.PublishStatus{KeenDNS: demoKeenDNS},
		RCI:     router.Access{Mode: router.AccessToken, TokenID: 2, Own: true, Since: d.start, IssuedAt: d.start},
		Events: []service.Event{
			{At: now.Add(-3 * time.Hour), Text: d.t("Игры: лимит исчерпан, доступ закрыт.")},
			{At: now.Add(-95 * time.Minute), Text: d.t("TikTok: добавлено 15 мин.")},
			{At: now.Add(-40 * time.Minute), Text: d.t("Настройки изменены.")},
		},
	}
	d.refresh(now)
	return d
}

// usedToday and bytesToday are the made-up usage of each rule today, split per device.
var usedToday = map[string]map[string]int{
	"youtube":   {tablet: 71, phone: 24},
	"games":     {tablet: 60},
	"tiktok":    {phone: 12},
	"downloads": {tablet: 34},
	"social":    {phone: 64, tablet: 9},
	"internet":  {tablet: 190, phone: 120},
	"tv":        {tv: 0},
}

var bytesToday = map[string]map[string]int64{
	"youtube":   {tablet: 1_250_000_000, phone: 410_000_000},
	"games":     {tablet: 180_000_000},
	"tiktok":    {phone: 230_000_000},
	"downloads": {tablet: 1_610_000_000},
	"social":    {phone: 310_000_000, tablet: 42_000_000},
	"internet":  {tablet: 2_150_000_000, phone: 1_240_000_000},
}

func (d *demo) refresh(now time.Time) {
	d.status.LastPoll = now.Truncate(5 * time.Minute)
	d.status.Polls = int(now.Sub(d.start) / (5 * time.Minute))
	d.status.Today = now.Format("2006-01-02")
	d.status.Mode = d.cfg.Mode
	d.status.Rules = nil
	// evaluated at noon: the demo shows quotas, not the time of day it is opened at
	noon := time.Date(now.Year(), now.Month(), now.Day(), 12, 0, 0, 0, now.Location())
	for _, r := range d.cfg.Rules {
		ov := d.ov[r.ID]
		ov.Date = d.status.Today
		var u policy.Usage
		var hosts []service.HostStatus
		for _, g := range d.cfg.Groups {
			if g.ID != r.Group {
				continue
			}
			for _, mac := range g.Hosts {
				m, b := usedToday[r.ID][mac], bytesToday[r.ID][mac]
				u.Minutes += m
				u.Bytes += b
				hosts = append(hosts, service.HostStatus{MAC: mac, Minutes: m, Bytes: b})
			}
		}
		dec := policy.Evaluate(r, u, ov, noon, d.status.Paused)
		rs := service.RuleStatus{ID: r.ID, Name: r.Name, Group: r.Group, Enabled: r.Enabled,
			Limit: dec.Limit, Used: dec.Used, Remaining: dec.Remaining,
			HasTimeLimit: dec.HasTimeLimit, HasTrafficLimit: dec.HasTrafficLimit,
			LimitBytes: dec.LimitBytes, UsedBytes: dec.UsedBytes, RemainingBytes: dec.RemainingBytes,
			Blocked: dec.Blocked, Reason: dec.Reason, InWindow: dec.InWindow, Overrides: ov, Hosts: hosts, Action: store.ActionBlock,
			Always: r.Always(), AllowedUntil: dec.AllowedUntil}
		rs.SetSchedule(r, noon)
		if r.Throttles() {
			rs.Action, rs.Throttle = store.ActionThrottle, r.Throttle
		}
		d.status.Rules = append(d.status.Rules, rs)
	}
	sort.SliceStable(d.status.Rules, func(i, j int) bool { return d.status.Rules[i].Name < d.status.Rules[j].Name })
	d.status.QoS = []service.QoSStatus{}
	for _, q := range d.cfg.QoS {
		d.status.QoS = append(d.status.QoS, service.QoSStatus{Category: q.Category, Priority: q.Priority,
			Active: q.Enabled && !d.status.Paused && policy.InWindows(q.Windows, noon)})
	}
}

// --- web.Controller ----------------------------------------------------------------------------------

func (d *demo) Status() service.Status {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.refresh(time.Now())
	return d.status
}

func (d *demo) override(rule string, f func(*store.Overrides)) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	o := d.ov[rule]
	f(&o)
	d.ov[rule] = o
	return nil
}

func (d *demo) BonusMB(rule string, mb int) error {
	return d.override(rule, func(o *store.Overrides) { o.BonusMB = max(0, o.BonusMB+mb) })
}

func (d *demo) Bonus(rule string, minutes int) error {
	return d.override(rule, func(o *store.Overrides) { o.BonusMin += minutes })
}
func (d *demo) BlockNow(rule string) error {
	return d.override(rule, func(o *store.Overrides) { o.BlockNow, o.UnblockToday, o.AllowUntil = true, false, 0 })
}
func (d *demo) UnblockToday(rule string) error {
	now := time.Now()
	noon := time.Date(now.Year(), now.Month(), now.Day(), 12, 0, 0, 0, now.Location())
	return d.override(rule, func(o *store.Overrides) {
		for _, r := range d.cfg.Rules {
			if r.ID == rule {
				*o = policy.Unblock(r, *o, noon)
			}
		}
	})
}

// AllowFor counts from noon: the demo evaluates its rules at noon (see refresh).
func (d *demo) AllowFor(rule string, minutes int) error {
	now := time.Now()
	noon := time.Date(now.Year(), now.Month(), now.Day(), 12, 0, 0, 0, now.Location()).Unix()
	return d.override(rule, func(o *store.Overrides) { o.AllowUntil = max(noon, o.AllowUntil) + int64(minutes)*60 })
}
func (d *demo) ResetOverrides(rule string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.ov, rule)
	return nil
}
func (d *demo) SetPaused(p bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.status.Paused = p
}
func (d *demo) Apply(context.Context) error { return nil }
func (d *demo) Uninstall(context.Context) error {
	return errors.New(d.t("в демо-режиме недоступно"))
}
func (d *demo) Wake() {}

// demoKeenDNS is a made-up KeenDNS name.
const demoKeenDNS = "example.keenetic.name"

func (d *demo) EnableNTCE(context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.status.NTCE.ServiceEnabled, d.status.NTCE.StatsEnabled = true, true
	return nil
}

func (d *demo) SetPublish(_ context.Context, on bool) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.status.Publish = service.PublishStatus{KeenDNS: demoKeenDNS, On: on}
	if on {
		d.status.Publish.URL = "https://appquota." + demoKeenDNS
	}
	return nil
}

// SetRCIToken: the demo pretends the router accepted the token.
func (d *demo) SetRCIToken(_ context.Context, token string) error {
	if token != "" && !router.ValidToken(token) {
		return fmt.Errorf("%w: %s", router.ErrBadToken, d.t("это не похоже на токен"))
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.status.RCI = router.Access{Mode: router.AccessToken, TokenID: 3, Own: token == "", Since: time.Now()}
	return nil
}

// System, CheckUpdate, Update and Remove: the page shows the installation block; nothing is changed.
func (d *demo) System() web.System {
	return web.System{Version: "v0.1.1", Arch: "mipsel", Install: update.MethodOpt, CanUpdate: true, CanRemove: true}
}

func (d *demo) CheckUpdate(context.Context) (update.Release, error) {
	return update.Release{Current: "v0.1.1", Latest: "v0.2.0", Newer: true,
		URL: "https://github.com/" + update.Repo + "/releases/tag/v0.2.0"}, nil
}

func (d *demo) Update(context.Context, string) error {
	return errors.New(d.t("в демо-режиме недоступно"))
}
func (d *demo) Remove(context.Context) error {
	return errors.New(d.t("в демо-режиме недоступно"))
}

func demoLAN(v string) service.LANStatus {
	switch v {
	case store.LANOff:
		return service.LANStatus{}
	case store.LANAuto, "":
		return service.LANStatus{Addr: "192.168.1.1:8091"}
	}
	return service.LANStatus{Addr: v}
}

// LANAddrs pretends to be a router with a home and a guest segment.
func (d *demo) LANAddrs() ([]service.LANAddr, error) {
	return []service.LANAddr{{IP: "192.168.1.1", Interface: "br0"}, {IP: "10.1.30.1", Interface: "br1"}}, nil
}

// Login accepts any name with the password "demo".
func (d *demo) Login(ctx context.Context, login, password string) error {
	if password != "demo" {
		return router.ErrBadCredentials
	}
	return nil
}

func revision(c *store.Config) string {
	raw, _ := json.Marshal(c)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:8])
}

func (d *demo) Config() (*store.Config, string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	raw, _ := json.Marshal(d.cfg)
	var c store.Config
	_ = json.Unmarshal(raw, &c)
	return &c, revision(d.cfg)
}

func (d *demo) UpdateConfig(raw []byte, ifRevision string) (string, error) {
	c, err := store.ParseConfig(raw)
	if err != nil {
		return "", &service.ConfigError{Err: err}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if ifRevision != "" && ifRevision != revision(d.cfg) {
		return "", service.ErrConflict
	}
	d.cfg = c
	d.status.LAN = demoLAN(c.LANListen) // nothing is bound: the demo only shows the setting
	d.status.Events = append(d.status.Events, service.Event{At: time.Now(), Text: d.t("Настройки изменены.")})
	return revision(c), nil
}

func (d *demo) Hosts(context.Context) ([]service.HostInfo, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	ips := map[string]string{tablet: "192.168.1.34", phone: "192.168.1.35", laptop: "192.168.1.20", tv: "192.168.1.40", guest: "192.168.1.57"}
	var out []service.HostInfo
	for _, mac := range []string{tablet, phone, laptop, tv, guest} {
		h := service.HostInfo{Host: router.Host{MAC: mac, Name: d.hostName(mac), IP: ips[mac], Active: mac != tv, Segment: "Home"},
			Known: true, Random: service.IsRandomMAC(mac)}
		for _, g := range d.cfg.Groups {
			for _, m := range g.Hosts {
				if m == mac {
					h.Groups = append(h.Groups, g.ID)
				}
			}
		}
		if mac == guest {
			h.SeenRules = []string{"youtube", "tiktok"}
		}
		out = append(out, h)
	}
	return out, nil
}

// allCatalog is the demo's NTCE catalog: categories, then applications.
func allCatalog() []router.CatalogItem {
	all := append([]router.CatalogItem(nil), groups...)
	for _, a := range apps {
		all = append(all, router.CatalogItem{Kind: router.KindApplication, ID: a.t.ID, Short: a.short, Long: a.long, Group: a.group, GroupID: groupID(a.group)})
	}
	return all
}

// Catalog finds by name; without a query it lists the categories. mock.js (the static demo) does the same.
func (d *demo) Catalog(_ context.Context, q string, kind router.TargetKind, limit int) ([]router.CatalogItem, error) {
	out := []router.CatalogItem{}
	q = strings.ToLower(q)
	for _, it := range allCatalog() {
		if kind != "" && it.Kind != kind {
			continue
		}
		if q == "" && it.Kind == router.KindGroup || q != "" && strings.Contains(strings.ToLower(it.Short+" "+it.Long), q) {
			out = append(out, it)
		}
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// wave is a deterministic pseudo-random value in [0,1) for the synthetic series.
func wave(seed, i int) float64 {
	x := math.Sin(float64(seed*7919+i*104729)) * 43758.5453
	return x - math.Floor(x)
}

func (d *demo) History(days int) (service.History, error) {
	now := time.Now()
	var h service.History
	for i := days; i >= 1; i-- {
		day := now.AddDate(0, 0, -i)
		weekend := day.Weekday() == time.Saturday || day.Weekday() == time.Sunday
		rec := store.DayRecord{Date: day.Format("2006-01-02"), Rules: map[string]store.RuleDay{}}
		for k, r := range []string{"youtube", "games", "tiktok", "social"} {
			limit := map[string][2]int{"youtube": {120, 180}, "games": {60, 180}, "tiktok": {30, 60}, "social": {60, 90}}[r]
			l := limit[0]
			if weekend {
				l = limit[1]
			}
			m := int(float64(l) * (0.45 + 0.6*wave(k, i)))
			m = min(m, l)
			t := int(float64(m) * (0.5 + 0.4*wave(k+9, i)))
			const perMin = 14_000_000
			rec.Rules[r] = store.RuleDay{Minutes: m, Hosts: map[string]int{tablet: t, phone: m - t}, Bytes: int64(m) * perMin,
				HostBytes: map[string]int64{tablet: int64(t) * perMin, phone: int64(m-t) * perMin}}
		}
		limitMB := int64(2048)
		if weekend {
			limitMB = 5120
		}
		b := min(int64(float64(limitMB*store.MiB)*(0.3+0.8*wave(7, i))), limitMB*store.MiB)
		rec.Rules["downloads"] = store.RuleDay{Minutes: int(b / 40_000_000), Bytes: b, HostBytes: map[string]int64{tablet: b}}
		h.Days = append(h.Days, rec)
	}
	h.Today = store.DayRecord{Date: now.Format("2006-01-02"), Rules: map[string]store.RuleDay{}}
	for r, by := range usedToday {
		sum := 0
		for _, m := range by {
			sum += m
		}
		var bytes int64
		for _, b := range bytesToday[r] {
			bytes += b
		}
		h.Today.Rules[r] = store.RuleDay{Minutes: sum, Hosts: by, Bytes: bytes, HostBytes: bytesToday[r]}
	}
	return h, nil
}

// pairs is the made-up traffic: device, application and its mean bytes per minute.
var pairs = []struct {
	mac  string
	app  int
	rate float64
}{
	{tablet, 0, 9e6}, {tablet, 3, 1.2e6}, {tablet, 1, 2.5e6},
	{phone, 2, 4e6}, {phone, 0, 3e6}, {phone, 5, 3e5},
	{laptop, 6, 6e6}, {laptop, 5, 5e5}, {tv, 4, 1.4e7}, {guest, 0, 2e6},
}

// Journal is a made-up week of a typical schedule: windows open and close, limits run out, the IntelliQoS
// window comes and goes, and once a bonus lifts a block.
func (d *demo) Journal() service.Journal {
	now := time.Now()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	rule := func(id string) store.Rule {
		for _, r := range d.cfg.Rules {
			if r.ID == id {
				return r
			}
		}
		return store.Rule{ID: id}
	}
	var all []store.JournalEntry
	at := func(day time.Time, hm string) int64 {
		t, _ := time.ParseInLocation("2006-01-02 15:04", day.Format("2006-01-02")+" "+hm, day.Location())
		return t.Unix()
	}
	ruleEntry := func(t int64, id, event, reason, prev, cause string, since int64) {
		r := rule(id)
		e := store.JournalEntry{At: t, Kind: store.JournalRule, Event: event, Rule: id, Name: r.Name, Group: r.Group,
			Action: store.ActionBlock, Reason: reason, Prev: prev, Cause: cause, Since: since}
		if r.Throttles() {
			e.Action, e.Throttle = store.ActionThrottle, r.Throttle
		}
		all = append(all, e)
	}
	for i := store.JournalDays; i >= 0; i-- {
		day, prev := today.AddDate(0, 0, -i), today.AddDate(0, 0, -i-1)
		k := float64(i)
		ruleEntry(at(day, "00:00"), "social", store.JournalOff, "", "limit", store.CauseDay, at(prev, "17:20"))
		ruleEntry(at(day, "00:00"), "tiktok", store.JournalOff, "", "limit", store.CauseDay, at(prev, "19:40"))
		ruleEntry(at(day, "07:00"), "youtube", store.JournalOff, "", "window", store.CauseWindow, at(prev, "22:00"))
		ruleEntry(at(day, "07:00"), "night", store.JournalOff, "", "schedule", store.CauseSchedule, at(prev, "23:00"))
		all = append(all, store.JournalEntry{At: at(day, "09:00"), Kind: store.JournalQoS, Event: store.JournalOn, Category: "streaming", Priority: 7})
		ruleEntry(at(day, "15:00"), "games", store.JournalOff, "", "window", store.CauseWindow, at(prev, "21:00"))
		gamesOn := at(day, "16:00") + int64(wave(3, i)*3000)
		ruleEntry(gamesOn, "games", store.JournalOn, "limit", "", "", 0)
		ruleEntry(at(day, "17:20")+int64(wave(5, i)*1200), "social", store.JournalOn, "limit", "", "", 0)
		all = append(all, store.JournalEntry{At: at(day, "18:00"), Kind: store.JournalQoS, Event: store.JournalOff, PrevPrio: 7,
			Category: "streaming", Cause: store.CauseWindow, Since: at(day, "09:00")})
		ruleEntry(at(day, "19:40"), "tiktok", store.JournalOn, "limit", "", "", 0)
		if math.Mod(k, 3) == 1 { // a bonus: 15 more minutes
			ruleEntry(at(day, "19:52"), "tiktok", store.JournalOff, "", "limit", store.CauseLimit, at(day, "19:40"))
			ruleEntry(at(day, "20:07"), "tiktok", store.JournalOn, "limit", "", "", 0)
		}
		ruleEntry(at(day, "21:00"), "games", store.JournalChange, "window", "limit", "", 0)
		ruleEntry(at(day, "22:00"), "youtube", store.JournalOn, "window", "", "", 0)
		ruleEntry(at(day, "23:00"), "night", store.JournalOn, "schedule", "", "", 0)
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].At < all[j].At })
	cutoff := now.Unix() - store.JournalDays*24*3600
	out := []store.JournalEntry{}
	for i := len(all) - 1; i >= 0; i-- {
		if all[i].At <= now.Unix() && all[i].At >= cutoff {
			out = append(out, all[i])
		}
	}
	return service.Journal{Days: store.JournalDays, Entries: out}
}

func (d *demo) Traffic(_ context.Context, q service.TrafficQuery) (service.Traffic, error) {
	steps := map[string][2]int{"3m": {3, 60}, "1h": {60, 60}, "3h": {180, 60}, "1d": {1440, 64}}
	sp, ok := steps[q.Range]
	if !ok {
		return service.Traffic{}, fmt.Errorf("range %q", q.Range)
	}
	step, n := sp[0], sp[1]
	now := time.Now().Unix()
	t := service.Traffic{Range: q.Range, By: q.By, Step: step, Now: now, Start: now - int64(step*(n-1)) - now%int64(step)}
	app := func(i int) (key, name, sub string) {
		a := apps[pairs[i].app]
		return "application/" + strconv.Itoa(a.t.ID), a.long, a.group
	}
	series := map[string]*service.TrafficSeries{}
	var order []string
	for i, p := range pairs {
		if q.MAC != "" && p.mac != q.MAC || q.App != 0 && apps[p.app].t.ID != q.App || q.Group != 0 && groupID(apps[p.app].group) != q.Group {
			continue
		}
		akey, aname, asub := app(i)
		key, name, sub := akey, aname, asub
		switch q.By {
		case "host":
			key, name, sub = p.mac, d.hostName(p.mac), p.mac
		case "group":
			key, name = "group/"+strconv.Itoa(groupID(asub)), asub
			sub = ""
		}
		s := series[key]
		if s == nil {
			s = &service.TrafficSeries{Key: key, Name: name, Sub: sub, Values: make([]int64, n)}
			series[key] = s
			order = append(order, key)
		}
		var total int64
		for b := 0; b < n; b++ {
			// activity comes in sessions: quiet stretches between bursts
			on := wave(i+31, b/6) > 0.35
			v := 0.0
			if on {
				v = p.rate * float64(step) / 60 * (0.4 + 1.2*wave(i, b))
			}
			s.Values[b] += int64(v)
			total += int64(v)
		}
		s.Total += total
		t.Total += total
		t.Rows = append(t.Rows, service.TrafficRow{Key: akey, Name: aname, Sub: asub, MAC: p.mac, HostName: d.hostName(p.mac), Series: key, Total: total})
	}
	for _, k := range order {
		t.Series = append(t.Series, *series[k])
	}
	sort.SliceStable(t.Series, func(i, j int) bool { return t.Series[i].Total > t.Series[j].Total })
	sort.SliceStable(t.Rows, func(i, j int) bool { return t.Rows[i].Total > t.Rows[j].Total })
	for _, mac := range []string{tablet, phone, laptop, tv, guest} {
		t.Hosts = append(t.Hosts, service.TrafficOption{ID: mac, Name: d.hostName(mac), Sub: mac})
	}
	for _, a := range apps {
		t.Apps = append(t.Apps, service.TrafficOption{ID: strconv.Itoa(a.t.ID), Name: a.long, Sub: a.group, Group: strconv.Itoa(groupID(a.group))})
	}
	for _, g := range groups {
		t.Groups = append(t.Groups, service.TrafficOption{ID: strconv.Itoa(g.ID), Name: g.Long})
	}
	return t, nil
}

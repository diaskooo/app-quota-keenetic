package service

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/diaskooo/app-quota-keenetic/internal/router"
	"github.com/diaskooo/app-quota-keenetic/internal/store"
)

func marshal(t *testing.T, c *store.Config) []byte {
	t.Helper()
	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestUpdateConfigSavesAndAppliesAtOnce(t *testing.T) {
	// 40 min watched; the limit is lowered from 120 to 30 through the API -> blocked without waiting for a poll
	h := newHarnessMode(t, ModeRun, tue.Add(9*time.Hour+55*time.Minute), testConfig(t, tablet),
		map[string]func(time.Time) bool{tablet: between(tue, [2]string{"10:00", "10:40"})})
	h.runUntil(t, tue.Add(10*time.Hour+45*time.Minute), 5*time.Minute)
	if h.r.blocks(tablet) {
		t.Fatal("blocked before the change")
	}

	cfg, rev := h.svc.Config()
	cfg.Rules[0].LimitMin = &store.Limits{Weekday: 30, Weekend: 30}
	newRev, err := h.svc.UpdateConfig(marshal(t, cfg), rev)
	if err != nil {
		t.Fatal(err)
	}
	if newRev == rev {
		t.Error("revision did not change")
	}
	if err := h.svc.Apply(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !h.r.blocks(tablet) {
		t.Error("not blocked right after lowering the limit")
	}
	saved, err := store.LoadConfig(h.paths.Config)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Rules[0].LimitMin.Weekday != 30 {
		t.Errorf("saved limit = %d, want 30", saved.Rules[0].LimitMin.Weekday)
	}
	// a restarted service reads the saved file
	if _, gotRev := h.svc.Config(); gotRev != newRev {
		t.Errorf("Config() revision = %s, want %s", gotRev, newRev)
	}
}

func TestUpdateConfigRejectsInvalidAndStale(t *testing.T) {
	h := newHarness(t, tue.Add(9*time.Hour), testConfig(t, tablet), nil)
	orig, rev := h.svc.Config()

	cases := []struct {
		name   string
		edit   func(c *store.Config)
		rev    string
		want   string // substring of the error
		config bool   // a *ConfigError (400) rather than a conflict
	}{
		{"unknown group", func(c *store.Config) { c.Rules[0].Group = "nobody" }, rev, `группа "nobody" не существует`, true},
		{"negative limit", func(c *store.Config) { c.Rules[0].LimitMin.Weekday = -1 }, rev, "limit_min.weekday", true},
		{"bad window", func(c *store.Config) {
			c.Rules[0].Windows = []store.Window{{Days: []string{"mon"}, From: "25:00", To: "10:00"}}
		}, rev, "from должно быть HH:MM", true},
		{"listen", func(c *store.Config) { c.Listen = "127.0.0.1:9999" }, rev, "listen", true},
		{"lan_listen", func(c *store.Config) { c.LANListen = "192.168.1.1:8091" }, rev, "lan_listen", true},
		{"stale revision", func(c *store.Config) { c.Rules[0].Name = "Другое" }, "0000", "изменилась", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := h.svc.Config()
			tc.edit(c)
			_, err := h.svc.UpdateConfig(marshal(t, c), tc.rev)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want containing %q", err, tc.want)
			}
			var ce *ConfigError
			if errors.As(err, &ce) != tc.config {
				t.Errorf("ConfigError = %v, want %v", errors.As(err, &ce), tc.config)
			}
			if tc.config == false && !errors.Is(err, ErrConflict) {
				t.Errorf("want ErrConflict, got %v", err)
			}
		})
	}
	if _, err := os.Stat(h.paths.Config); !os.IsNotExist(err) {
		t.Error("config file written although every update was rejected")
	}
	if got, gotRev := h.svc.Config(); gotRev != rev || *got.Rules[0].LimitMin != *orig.Rules[0].LimitMin {
		t.Error("active config changed by a rejected update")
	}
	// unknown fields are rejected too (typos must not silently disable a setting)
	if _, err := h.svc.UpdateConfig([]byte(`{"version":1,"poll_interval":60}`), ""); err == nil {
		t.Error("unknown field accepted")
	}
}

func TestHostsMergesRouterConfigAndSightings(t *testing.T) {
	const stranger = "02:00:00:00:00:f7" // random MAC, outside every group, watching YouTube
	const gone = "00:00:5e:00:53:99"     // in the group, unknown to the router
	h := newHarness(t, tue.Add(10*time.Hour), testConfig(t, tablet, gone), map[string]func(time.Time) bool{
		stranger: between(tue, [2]string{"09:00", "11:00"}),
	})
	h.r.hosts = []router.Host{
		{MAC: "02:00:00:00:00:a1", Name: "Ноутбук", Active: false},
		{MAC: tablet, Name: "TAB-01", IP: "192.168.1.114", Active: true},
		{MAC: stranger, Name: "", Active: true},
	}
	h.runUntil(t, tue.Add(10*time.Hour+10*time.Minute), 5*time.Minute)

	hosts, err := h.svc.Hosts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	byMAC := map[string]HostInfo{}
	var order []string
	for _, x := range hosts {
		byMAC[x.MAC] = x
		order = append(order, x.MAC)
	}
	if len(hosts) != 4 {
		t.Fatalf("hosts = %+v", hosts)
	}
	if order[0] != tablet || order[1] != stranger {
		t.Errorf("order = %v, want online first, named first", order)
	}
	if tb := byMAC[tablet]; !tb.Known || !tb.Random || !slices.Equal(tb.Groups, []string{"kids"}) {
		t.Errorf("tablet = %+v", tb)
	}
	if st := byMAC[stranger]; !slices.Equal(st.SeenRules, []string{"youtube"}) || len(st.Groups) != 0 || !st.Random {
		t.Errorf("stranger = %+v (want YouTube seen, no group)", st)
	}
	if g := byMAC[gone]; g.Known || g.Random || !slices.Equal(g.Groups, []string{"kids"}) {
		t.Errorf("config-only host = %+v", g)
	}
}

func TestCatalogSearchRanksAndFiltersKind(t *testing.T) {
	h := newHarness(t, tue.Add(10*time.Hour), testConfig(t, tablet), nil)
	h.r.catalog = []router.CatalogItem{
		{Kind: router.KindApplication, ID: 771, Short: "youtube-music", Long: "Youtube Music", Group: "Audio Entertainment"},
		{Kind: router.KindApplication, ID: 28, Short: "youtube", Long: "YouTube", Group: "Streaming", GroupID: 2056},
		{Kind: router.KindApplication, ID: 5, Short: "myyoutubeclone", Long: "Clone"},
		{Kind: router.KindApplication, ID: 9, Short: "YouTube cache", Long: "Unusable in CLI"},
		{Kind: router.KindApplication, ID: 31, Short: "netflix", Long: "Netflix", Group: "Streaming", GroupID: 2056},
		{Kind: router.KindGroup, ID: 2056, Short: "streaming", Long: "Streaming"},
		{Kind: router.KindGroup, ID: 2050, Short: "gaming", Long: "Gaming"},
	}
	shorts := func(q string, kind router.TargetKind, limit int) []string {
		t.Helper()
		got, err := h.svc.Catalog(context.Background(), q, kind, limit)
		if err != nil {
			t.Fatal(err)
		}
		out := []string{}
		for _, it := range got {
			out = append(out, it.Short)
		}
		return out
	}
	tests := []struct {
		q     string
		kind  router.TargetKind
		limit int
		want  []string
	}{
		{"YouTube", "", 0, []string{"youtube", "youtube-music", "myyoutubeclone"}},
		{"", "", 1, []string{"gaming"}},                            // no query: categories only
		{"", router.KindGroup, 0, []string{"gaming", "streaming"}}, // all categories
		{"stream", router.KindApplication, 0, []string{}},          // the category matches, but only applications asked
		{"", router.KindApplication, 0, []string{}},                // applications need a query
		{"net", router.KindApplication, 0, []string{"netflix"}},
		{"youtube", router.KindGroup, 0, []string{}},
	}
	for _, tt := range tests {
		if got := shorts(tt.q, tt.kind, tt.limit); !slices.Equal(got, tt.want) {
			t.Errorf("Catalog(%q, %q, %d) = %v, want %v", tt.q, tt.kind, tt.limit, got, tt.want)
		}
	}
	if h.r.catalogCalls != 1 {
		t.Errorf("router asked %d times, want 1 (cached)", h.r.catalogCalls)
	}
}

func TestCatalogStaysLoadedAndRefreshesDaily(t *testing.T) {
	h := newHarness(t, tue.Add(10*time.Hour), testConfig(t, tablet), nil)
	h.r.catalog = []router.CatalogItem{{Kind: router.KindGroup, ID: 2056, Short: "streaming", Long: "Streaming"}}
	ctx := context.Background()
	search := func() []router.CatalogItem {
		t.Helper()
		got, err := h.svc.Catalog(ctx, "", router.KindGroup, 0)
		if err != nil {
			t.Fatalf("search: %v", err)
		}
		return got
	}

	h.svc.runCycle(ctx) // the first cycle loads the catalog, before anybody searches
	if h.r.catalogCalls != 1 || len(search()) != 1 {
		t.Fatalf("after the first cycle: router asked %d times, want 1", h.r.catalogCalls)
	}
	h.now = h.now.Add(2 * time.Hour) // long unused: still in memory, no reload
	h.svc.runCycle(ctx)
	search()
	if h.r.catalogCalls != 1 {
		t.Errorf("after 2 h idle: router asked %d times, want 1", h.r.catalogCalls)
	}

	h.now = h.now.Add(catalogTTL) // due for a refresh, but the router fails: the old catalog stays
	h.r.catalogErr = errors.New("ntce off")
	h.svc.runCycle(ctx)
	if h.r.catalogCalls != 2 || len(search()) != 1 {
		t.Errorf("failed refresh: router asked %d times, want 2 and the old catalog served", h.r.catalogCalls)
	}
	h.now = h.now.Add(catalogRetry - time.Minute)
	h.svc.runCycle(ctx)
	if h.r.catalogCalls != 2 {
		t.Errorf("retry before %v: router asked %d times, want 2", catalogRetry, h.r.catalogCalls)
	}

	h.now = h.now.Add(time.Minute)
	h.r.catalogErr = nil
	h.r.catalog = append(h.r.catalog, router.CatalogItem{Kind: router.KindGroup, ID: 2050, Short: "gaming", Long: "Gaming"})
	h.svc.runCycle(ctx)
	if h.r.catalogCalls != 3 || len(search()) != 2 {
		t.Errorf("retry: router asked %d times, want 3 and the new catalog served", h.r.catalogCalls)
	}
}

func TestCatalogLoadsOnDemandBeforeTheFirstCycle(t *testing.T) {
	h := newHarness(t, tue.Add(10*time.Hour), testConfig(t, tablet), nil)
	h.r.catalogErr = errors.New("ntce off")
	if _, err := h.svc.Catalog(context.Background(), "", "", 0); err == nil {
		t.Fatal("no catalog and the router fails: want an error")
	}
	h.r.catalogErr = nil
	h.r.catalog = []router.CatalogItem{{Kind: router.KindGroup, ID: 2056, Short: "streaming", Long: "Streaming"}}
	// requests do not hammer the router: the next attempt waits catalogRetry like the poll cycle's
	calls := h.r.catalogCalls
	if _, err := h.svc.Catalog(context.Background(), "", "", 0); err == nil || h.r.catalogCalls != calls {
		t.Fatalf("retried at once: %v, %d router calls", err, h.r.catalogCalls-calls)
	}
	h.now = h.now.Add(catalogRetry)
	if got, err := h.svc.Catalog(context.Background(), "", "", 0); err != nil || len(got) != 1 {
		t.Fatalf("second try: %v, %v", got, err)
	}
}

func TestOldAppTargetUnderItsCategoryCountedOnce(t *testing.T) {
	// a config from before "group" existed: YouTube and its category Streaming in one rule
	c := testConfig(t, tablet)
	c.Rules[0].Targets = append(c.Rules[0].Targets, store.Target{Kind: router.KindGroup, ID: 2056, Short: "streaming"})
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, tue.Add(10*time.Hour), c, nil)
	app := c.Rules[0].Targets[0]
	h.r.catalog = []router.CatalogItem{
		{Kind: router.KindGroup, ID: 2056, Short: "streaming", Long: "Streaming"},
		{Kind: router.KindApplication, ID: app.ID, Short: app.Short, Long: "YouTube", GroupID: 2056},
	}
	h.svc.refreshCatalog(context.Background())
	// no watermark yet: every counted target is queried
	qs, _ := h.svc.buildQueriesLocked(h.now, router.State{Uptime: 3600})
	if len(qs) != 1 || qs[0].Target != (router.Target{Kind: router.KindGroup, ID: 2056}) {
		t.Errorf("queries %+v, want only the category", qs)
	}
	// the page gets the group and saving such a pair is rejected
	cfg, rev := h.svc.Config()
	if cfg.Rules[0].Targets[0].Group != 2056 {
		t.Errorf("group not filled: %+v", cfg.Rules[0].Targets[0])
	}
	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.UpdateConfig(raw, rev); err == nil || !strings.Contains(err.Error(), "уже входит в выбранную категорию") {
		t.Errorf("pair saved: %v", err)
	}
}

func TestHistoryHasClosedDaysAndToday(t *testing.T) {
	h := newHarness(t, tue.Add(20*time.Hour), testConfig(t, tablet), map[string]func(time.Time) bool{
		tablet: func(at time.Time) bool {
			l := at.In(zone)
			return l.Hour() == 21 && l.Minute() < 20 // 20 min every evening
		},
	})
	h.runUntil(t, tue.Add(24*time.Hour+22*time.Hour), 5*time.Minute) // through Wednesday 22:00
	hist, err := h.svc.History(30)
	if err != nil {
		t.Fatal(err)
	}
	if len(hist.Days) != 1 || hist.Days[0].Date != "2026-12-01" || hist.Days[0].Rules["youtube"].Minutes != 20 {
		t.Errorf("closed days = %+v", hist.Days)
	}
	if hist.Today.Date != "2026-12-02" || hist.Today.Rules["youtube"].Minutes != 20 || hist.Today.Rules["youtube"].Hosts[tablet] != 20 {
		t.Errorf("today = %+v", hist.Today)
	}
}

func TestIsRandomMAC(t *testing.T) {
	for mac, want := range map[string]bool{"02:00:00:00:0a:01": true, "00:00:5e:00:53:01": false, "02:00:00:00:00:01": true, "x": false} {
		if got := IsRandomMAC(mac); got != want {
			t.Errorf("IsRandomMAC(%s) = %v, want %v", mac, got, want)
		}
	}
}

func TestLoginChecksPasswordOnRouter(t *testing.T) {
	h := newHarness(t, tue.Add(9*time.Hour), testConfig(t, tablet), nil)
	if err := h.svc.Login(context.Background(), "parent", "s3cret"); err != nil {
		t.Errorf("valid login: %v", err)
	}
	if err := h.svc.Login(context.Background(), "parent", "wrong"); !errors.Is(err, router.ErrBadCredentials) {
		t.Errorf("wrong password: err = %v", err)
	}
	// the right password of an account without the router's web interface (made for VPN, files, ...)
	h.r.tags = map[string][]string{"parent": {"vpn", "cifs"}}
	if err := h.svc.Login(context.Background(), "parent", "s3cret"); !errors.Is(err, ErrNoWebAccess) {
		t.Errorf("no http tag: err = %v, want ErrNoWebAccess", err)
	}
	h.r.tags = nil
	h.r.authErr = errors.New("connection refused")
	err := h.svc.Login(context.Background(), "parent", "s3cret")
	if err == nil || errors.Is(err, router.ErrBadCredentials) || !strings.Contains(err.Error(), "connection refused") {
		t.Errorf("router down: err = %v", err)
	}
}

// lanHarness is a service whose home-network listener is recorded instead of bound.
type lanHarness struct {
	*harness
	binds   []string
	bindErr error
}

func newLANHarness(t *testing.T, lanListen string) *lanHarness {
	return newLANHarnessAddrs(t, lanListen, []LANAddr{{IP: "192.168.1.1", Interface: "br0"}, {IP: "192.168.100.2", Interface: "eth2"}})
}

func newLANHarnessAddrs(t *testing.T, lanListen string, own []LANAddr) *lanHarness {
	t.Helper()
	cfg := testConfig(t, tablet)
	cfg.LANListen = lanListen
	h := &lanHarness{harness: newHarness(t, tue.Add(9*time.Hour), cfg, nil)}
	svc, err := New(Options{
		Router: h.r, Config: cfg, Paths: h.paths, Now: func() time.Time { return h.now }, Log: h.svc.log, Mode: ModeDryRun,
		BindLAN: func(addr string) error {
			if h.bindErr != nil {
				return h.bindErr
			}
			h.binds = append(h.binds, addr)
			return nil
		},
		LANAddrs: func() ([]LANAddr, error) { return own, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	h.svc = svc
	return h
}

func (h *lanHarness) setLAN(t *testing.T, addr string) error {
	t.Helper()
	c, rev := h.svc.Config()
	c.LANListen = addr
	_, err := h.svc.UpdateConfig(marshal(t, c), rev)
	return err
}

func TestUpdateConfigMovesLANAddress(t *testing.T) {
	h := newLANHarness(t, store.LANOff)
	if err := h.setLAN(t, "192.168.1.1:8091"); err != nil {
		t.Fatal(err)
	}
	if c, _ := h.svc.Config(); c.LANListen != "192.168.1.1:8091" {
		t.Errorf("config lan_listen = %q", c.LANListen)
	}
	saved, err := store.LoadConfig(h.paths.Config)
	if err != nil || saved.LANListen != "192.168.1.1:8091" {
		t.Fatalf("file: %v, %+v", err, saved)
	}
	if st := h.svc.Status().LAN; st.Addr != "192.168.1.1:8091" || st.Error != "" {
		t.Errorf("status = %+v", st)
	}
	if err := h.setLAN(t, store.LANOff); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(h.binds, []string{"192.168.1.1:8091", ""}) {
		t.Errorf("binds = %q", h.binds)
	}
	if st := h.svc.Status().LAN; st.Addr != "" {
		t.Errorf("status after off = %+v", st)
	}
}

func TestUpdateConfigRejectsUnservableLANAddress(t *testing.T) {
	tests := []struct {
		name, addr string
		bindErr    error
		want       string
	}{
		{"not the router's address", "192.168.1.50:8091", nil, "не адрес роутера"},
		{"port taken", "192.168.1.1:8091", errors.New("address already in use"), "already in use"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newLANHarness(t, store.LANOff)
			h.bindErr = tt.bindErr
			err := h.setLAN(t, tt.addr)
			var ce *ConfigError
			if !errors.As(err, &ce) || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want ConfigError with %q", err, tt.want)
			}
			if _, err := os.Stat(h.paths.Config); !os.IsNotExist(err) {
				t.Error("config file written although the address cannot be served")
			}
			if c, _ := h.svc.Config(); c.LANListen != store.LANOff || len(h.binds) != 0 {
				t.Errorf("lan_listen = %q, binds = %q", c.LANListen, h.binds)
			}
		})
	}
}

func TestLANAddressFailedAtStartIsRetriedOnSave(t *testing.T) {
	h := newLANHarness(t, "192.168.1.1:8091")
	h.bindErr = errors.New("cannot assign requested address")
	h.svc.StartLAN()
	if st := h.svc.Status().LAN; st.Addr != "" || !strings.Contains(st.Error, "cannot assign") {
		t.Fatalf("status = %+v", st)
	}
	// an unrelated change is saved even though the address still fails
	c, rev := h.svc.Config()
	c.Rules[0].Name = "Видео"
	if _, err := h.svc.UpdateConfig(marshal(t, c), rev); err != nil {
		t.Fatalf("save with a failing address: %v", err)
	}
	h.bindErr = nil
	c, rev = h.svc.Config()
	c.Rules[0].Name = "Видео 2"
	if _, err := h.svc.UpdateConfig(marshal(t, c), rev); err != nil {
		t.Fatal(err)
	}
	if st := h.svc.Status().LAN; st.Addr != "192.168.1.1:8091" || st.Error != "" {
		t.Errorf("status after retry = %+v", st)
	}
}

func TestLANAutoServesHomeBridge(t *testing.T) {
	h := newLANHarness(t, "") // unset in the file = auto
	h.svc.StartLAN()
	if st := h.svc.Status().LAN; st.Addr != "192.168.1.1:8091" || st.Error != "" {
		t.Fatalf("status = %+v", st)
	}
	// "auto" written explicitly is the same setting: nothing is rebound
	if err := h.setLAN(t, store.LANAuto); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(h.binds, []string{"192.168.1.1:8091"}) {
		t.Errorf("binds = %q", h.binds)
	}
	// from an explicit address back to auto
	if err := h.setLAN(t, "192.168.1.1:9000"); err != nil {
		t.Fatal(err)
	}
	if err := h.setLAN(t, store.LANAuto); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(h.binds, []string{"192.168.1.1:8091", "192.168.1.1:9000", "192.168.1.1:8091"}) {
		t.Errorf("binds = %q", h.binds)
	}
}

func TestLANAutoWithoutHomeBridge(t *testing.T) {
	h := newLANHarnessAddrs(t, store.LANAuto, []LANAddr{{IP: "192.168.100.2", Interface: "eth2"}})
	h.svc.StartLAN()
	if st := h.svc.Status().LAN; st.Addr != "" || !strings.Contains(st.Error, "br0") {
		t.Errorf("status = %+v", st)
	}
	if len(h.binds) != 0 {
		t.Errorf("binds = %q: the WAN address must never be chosen automatically", h.binds)
	}
}

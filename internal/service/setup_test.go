package service

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/diaskooo/app-quota-keenetic/internal/router"
	"github.com/diaskooo/app-quota-keenetic/internal/store"
)

func TestConfigModeOverridesStartMode(t *testing.T) {
	cfg := limitConfig(t, 30, tablet)
	cfg.Mode = store.ModeRun
	// started as "dry-run" (an older init script), but the config says "run"
	h := newHarnessMode(t, ModeDryRun, tue.Add(9*time.Hour+55*time.Minute), cfg,
		map[string]func(time.Time) bool{tablet: between(tue, [2]string{"10:00", "11:30"})})
	if st := h.svc.Status(); st.Mode != ModeRun {
		t.Errorf("status mode before the first poll = %q, want run", st.Mode)
	}
	h.runUntil(t, tue.Add(11*time.Hour), 5*time.Minute)
	if !h.r.blocks(tablet) {
		t.Fatal("config mode run: the tablet is not blocked after the limit")
	}
	if st := h.svc.Status(); st.Mode != ModeRun {
		t.Errorf("status mode = %q, want run", st.Mode)
	}
}

func TestSwitchToDryRunTakesBackBlocks(t *testing.T) {
	h := newHarnessMode(t, ModeRun, tue.Add(9*time.Hour+55*time.Minute), limitConfig(t, 30, tablet),
		map[string]func(time.Time) bool{tablet: between(tue, [2]string{"10:00", "12:00"})})
	h.runUntil(t, tue.Add(11*time.Hour), 5*time.Minute)
	if !h.r.blocks(tablet) {
		t.Fatal("run mode: the tablet is not blocked after the limit")
	}

	cfg, rev := h.svc.Config()
	cfg.Mode = store.ModeDryRun
	raw, _ := json.Marshal(cfg)
	if _, err := h.svc.UpdateConfig(raw, rev); err != nil {
		t.Fatalf("UpdateConfig: %v", err)
	}
	h.step(t, 5*time.Minute)
	if h.r.blocks(tablet) || hasManaged(h.r.filter) {
		t.Errorf("dry-run: profiles left on the router: %+v", h.r.filter.Hosts)
	}
	// later cycles send nothing: observation does not touch the router, it shows what run mode would send
	execs := len(h.r.execs)
	h.step(t, 5*time.Minute)
	if len(h.r.execs) != execs {
		t.Errorf("dry-run sent more commands: %q", h.r.execs[execs:])
	}
	if st := h.svc.Status(); st.Mode != ModeDryRun || len(st.Pending) == 0 {
		t.Errorf("status: mode %q, pending %q; want dry-run with the commands run mode would send", st.Mode, st.Pending)
	}
	// the mode is written to the config file
	saved, err := store.LoadConfig(h.paths.Config)
	if err != nil || saved.Mode != store.ModeDryRun {
		t.Errorf("config file mode = %v (%v), want dry-run", saved, err)
	}
}

func TestEnableNTCE(t *testing.T) {
	f := trafficFake()
	f.St.NTCE = router.NTCEHealth{}
	svc := newTrafficService(t, f)
	if err := svc.Cycle(context.Background()); err != nil {
		t.Fatal(err)
	}
	if w := svc.Status().Warnings; len(w) == 0 || !strings.Contains(w[0], "NTCE") {
		t.Fatalf("warnings = %q, want the NTCE one", w)
	}

	if err := svc.EnableNTCE(context.Background()); err != nil {
		t.Fatalf("EnableNTCE: %v", err)
	}
	want := []string{"service ntce", "no ntce stats disable", "system configuration save"}
	if len(f.ExecCalls) == 0 || !slices.Equal(f.ExecCalls[len(f.ExecCalls)-1], want) {
		t.Fatalf("exec calls = %q, want last %q", f.ExecCalls, want)
	}
	if st := svc.Status(); !st.NTCE.ServiceEnabled || !st.NTCE.StatsEnabled || len(st.Warnings) != 0 {
		t.Errorf("status after: ntce %+v, warnings %q", st.NTCE, st.Warnings)
	}

	calls := len(f.ExecCalls)
	if err := svc.EnableNTCE(context.Background()); err != nil || len(f.ExecCalls) != calls {
		t.Errorf("second EnableNTCE: err %v, %d new exec calls, want none", err, len(f.ExecCalls)-calls)
	}
}

func TestEnableNTCERouterError(t *testing.T) {
	f := trafficFake()
	f.St.NTCE = router.NTCEHealth{ServiceEnabled: true}
	f.FailCmd["no ntce stats disable"] = errors.New("Ntce::Manager: out of memory")
	svc := newTrafficService(t, f)
	if err := svc.EnableNTCE(context.Background()); err == nil || !strings.Contains(err.Error(), "out of memory") {
		t.Fatalf("EnableNTCE error = %v, want the router's", err)
	}
}

func TestSetPublish(t *testing.T) {
	f := trafficFake()
	f.St.KeenDNS = "example.keenetic.name"
	svc := newTrafficService(t, f)

	if err := svc.SetPublish(context.Background(), true); err != nil {
		t.Fatalf("SetPublish(true): %v", err)
	}
	want := router.Proxy{Proto: "http", Host: "127.0.0.1", Port: 8091, NDNS: true, Security: "public"}
	if got := f.St.Proxies["appquota"]; got != want {
		t.Errorf("proxy = %+v, want %+v", got, want)
	}
	if p := svc.Status().Publish; !p.On || p.URL != "https://appquota.example.keenetic.name" || p.Auth || p.Upstream != "" {
		t.Errorf("publish status = %+v", p)
	}

	if err := svc.SetPublish(context.Background(), false); err != nil {
		t.Fatalf("SetPublish(false): %v", err)
	}
	if _, ok := f.St.Proxies["appquota"]; ok || svc.Status().Publish.On {
		t.Errorf("proxy left after SetPublish(false): %+v", f.St.Proxies)
	}
	if f.Saves != 2 {
		t.Errorf("configuration saves = %d, want 2", f.Saves)
	}
}

func TestUnpublishWhenProxyIsAlreadyGone(t *testing.T) {
	f := trafficFake()
	f.St.KeenDNS = "example.keenetic.name"
	svc := newTrafficService(t, f)
	if err := svc.SetPublish(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	// removed in the router's web panel: the router answers "no such proxy" to one more removal
	delete(f.St.Proxies, "appquota")
	f.ProxyErr = errors.New(`Http::Manager: no such proxy: "appquota"`)
	if err := svc.SetPublish(context.Background(), false); err != nil {
		t.Errorf("SetPublish(false): %v, want success: there is nothing to remove", err)
	}
	if p := svc.Status().Publish; p.On || p.KeenDNS == "" {
		t.Errorf("publish status = %+v, want off with the KeenDNS name", p)
	}
}

// disconnectingRouter drops the browser's request as soon as the proxy changes: the page was opened through it.
type disconnectingRouter struct {
	*router.Fake
	disconnect context.CancelFunc
}

func (r disconnectingRouter) State(ctx context.Context) (router.State, error) {
	if err := ctx.Err(); err != nil {
		return router.State{}, err
	}
	return r.Fake.State(ctx)
}

func (r disconnectingRouter) SetProxy(ctx context.Context, name string, p *router.Proxy) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	defer r.disconnect()
	return r.Fake.SetProxy(ctx, name, p)
}

func TestUnpublishFromThePublishedPage(t *testing.T) {
	f := trafficFake()
	f.St.KeenDNS = "example.keenetic.name"
	svc := newTrafficService(t, f)
	if err := svc.SetPublish(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	svc.r = disconnectingRouter{f, cancel}
	if err := svc.SetPublish(ctx, false); err != nil {
		t.Fatalf("SetPublish(false): %v", err)
	}
	if svc.Status().Publish.On {
		t.Error("status still says published after the removal")
	}
}

func TestSetPublishWithoutKeenDNS(t *testing.T) {
	f := trafficFake()
	svc := newTrafficService(t, f)
	if err := svc.SetPublish(context.Background(), true); !errors.Is(err, ErrNoKeenDNS) {
		t.Fatalf("SetPublish without KeenDNS: %v, want ErrNoKeenDNS", err)
	}
	if len(f.St.Proxies) != 0 {
		t.Errorf("proxies = %+v, want none", f.St.Proxies)
	}
}

func TestPublishStatusOfOlderProxy(t *testing.T) {
	// an older version told to create the proxy with "auth" (the router's login window)
	rs := router.State{KeenDNS: "example.keenetic.name",
		Proxies: map[string]router.Proxy{"appquota": {Proto: "http", Host: "127.0.0.1", Port: 9000, NDNS: true, Auth: true, Security: "public"}}}
	p := publishStatus(rs, "127.0.0.1:8091")
	if !p.On || !p.Auth || p.Upstream != "127.0.0.1:9000" {
		t.Errorf("publish status = %+v, want on, auth, upstream 127.0.0.1:9000", p)
	}
}

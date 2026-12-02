package service

import (
	"context"
	"testing"
	"time"

	"github.com/diaskooo/app-quota-keenetic/internal/router"
	"github.com/diaskooo/app-quota-keenetic/internal/store"
)

// qosConfig: video and music streaming served last on weekdays 09:00–18:00 (an office).
func qosConfig(t *testing.T) *store.Config {
	t.Helper()
	c := testConfig(t, tablet)
	c.QoS = []store.QoSEntry{{Category: "streaming", Priority: 7, Enabled: true,
		Windows: []store.Window{{Days: []string{"mon", "tue", "wed", "thu", "fri"}, From: "09:00", To: "18:00"}}}}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	return c
}

func newQoSHarness(t *testing.T, mode string, start time.Time, own map[string]int) *harness {
	t.Helper()
	h := newHarnessMode(t, mode, start, qosConfig(t), map[string]func(time.Time) bool{})
	h.r.qos = own
	return h
}

func qosStatus(t *testing.T, s *Service) QoSStatus {
	t.Helper()
	st := s.Status()
	if len(st.QoS) != 1 {
		t.Fatalf("qos status: %+v", st.QoS)
	}
	return st.QoS[0]
}

func TestQoSScheduleLowersAndPutsBack(t *testing.T) {
	h := newQoSHarness(t, ModeRun, tue.Add(8*time.Hour), map[string]int{"streaming": 4, "gaming": 1})
	h.runUntil(t, tue.Add(8*time.Hour+55*time.Minute), 5*time.Minute)
	if len(h.r.execs) != 0 || qosStatus(t, h.svc).Active {
		t.Fatalf("before the window: execs %q, status %+v", h.r.execs, qosStatus(t, h.svc))
	}

	h.step(t, 5*time.Minute) // 09:00
	if h.r.qos["streaming"] != 7 || h.r.qos["gaming"] != 1 || !qosStatus(t, h.svc).Active {
		t.Fatalf("in the window: %v, %+v", h.r.qos, qosStatus(t, h.svc))
	}
	st, err := store.LoadState(h.paths.State)
	if err != nil {
		t.Fatal(err)
	}
	if l := st.QoS["streaming"]; l.Set != 7 || l.Orig != 4 {
		t.Errorf("lease on disk: %+v", l)
	}

	h.runUntil(t, tue.Add(18*time.Hour+5*time.Minute), 5*time.Minute)
	if h.r.qos["streaming"] != 4 || qosStatus(t, h.svc).Active || len(h.svc.st.QoS) != 0 {
		t.Errorf("after the window: %v, leases %+v", h.r.qos, h.svc.st.QoS)
	}
}

func TestQoSDefaultPriorityPutBack(t *testing.T) {
	// the owner never changed priorities: the factory one (streaming 3) comes back
	h := newQoSHarness(t, ModeRun, tue.Add(10*time.Hour), nil)
	h.step(t, 0)
	if h.r.qos["streaming"] != 7 {
		t.Fatalf("in the window: %v", h.r.qos)
	}
	h.svc.SetPaused(true) // pause lifts every restriction, priorities too
	h.step(t, time.Minute)
	if p := router.QoSPriority(h.r.qos, "streaming"); p != 3 {
		t.Errorf("paused: streaming %d, want default 3", p)
	}
	h.svc.SetPaused(false)
	h.step(t, time.Minute)
	if h.r.qos["streaming"] != 7 {
		t.Errorf("unpaused: %v", h.r.qos)
	}
}

func TestQoSOwnerEditDuringWindowKept(t *testing.T) {
	h := newQoSHarness(t, ModeRun, tue.Add(10*time.Hour), map[string]int{"streaming": 4})
	h.step(t, 0)
	h.r.qos["streaming"] = 2 // the owner moves streaming up in the router's web interface
	h.step(t, 5*time.Minute)
	if h.r.qos["streaming"] != 7 {
		t.Fatalf("schedule must hold in its window: %v", h.r.qos)
	}
	h.runUntil(t, tue.Add(18*time.Hour+5*time.Minute), 30*time.Minute)
	if h.r.qos["streaming"] != 2 {
		t.Errorf("after the window: %v, want the owner's edit 2", h.r.qos)
	}
}

func TestQoSFailedCommandRetriedAndUninstallPutsBack(t *testing.T) {
	h := newQoSHarness(t, ModeRun, tue.Add(10*time.Hour), map[string]int{"streaming": 4})
	cmd := router.QoSCommand("streaming", 7)
	h.r.failExec[cmd] = true
	h.step(t, 0)
	if h.svc.Status().EnforceError == "" || h.r.qos["streaming"] != 4 {
		t.Fatalf("failure: %q, %v", h.svc.Status().EnforceError, h.r.qos)
	}
	delete(h.r.failExec, cmd)
	h.step(t, 5*time.Minute)
	if h.r.qos["streaming"] != 7 || h.svc.Status().EnforceError != "" {
		t.Fatalf("retry: %v, %q", h.r.qos, h.svc.Status().EnforceError)
	}
	if err := h.svc.Uninstall(context.Background()); err != nil {
		t.Fatal(err)
	}
	if h.r.qos["streaming"] != 4 {
		t.Errorf("after uninstall: %v", h.r.qos)
	}
	execs := len(h.r.execs)
	h.step(t, 5*time.Minute)
	if len(h.r.execs) != execs {
		t.Errorf("commands after uninstall: %q", h.r.execs[execs:])
	}
}

func TestQoSDryRunOnlyReports(t *testing.T) {
	h := newQoSHarness(t, ModeDryRun, tue.Add(10*time.Hour), nil)
	h.step(t, 0)
	st := h.svc.Status()
	if len(h.r.execs) != 0 || len(st.Pending) != 1 || st.Pending[0] != router.QoSCommand("streaming", 7) {
		t.Errorf("execs %q, pending %q", h.r.execs, st.Pending)
	}
}

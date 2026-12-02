package service

import (
	"context"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/diaskooo/app-quota-keenetic/internal/router"
	"github.com/diaskooo/app-quota-keenetic/internal/store"
)

var (
	factoryOrder = []string{"calling", "gaming", "streaming", "work", "surfing", "other", "filetransfering"}
	// ownerOrder: the owner put remote work above streaming in the router's web interface
	ownerOrder = []string{"calling", "gaming", "work", "streaming", "surfing", "other", "filetransfering"}
	// streaming served last, the others keep their order
	ownerStreamingLast = []string{"calling", "gaming", "work", "surfing", "other", "filetransfering", "streaming"}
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

// prioritiesOf is the router's configuration for an order (running-config lists all seven).
func prioritiesOf(order []string) map[string]int {
	m := map[string]int{}
	for i, c := range order {
		m[c] = i + 1
	}
	return m
}

func newQoSHarness(t *testing.T, mode string, start time.Time, own []string) *harness {
	t.Helper()
	h := newHarnessMode(t, mode, start, qosConfig(t), map[string]func(time.Time) bool{})
	if own != nil {
		h.r.qos = prioritiesOf(own)
	}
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

func checkOrder(t *testing.T, h *harness, want []string, when string) {
	t.Helper()
	if got := router.QoSOrder(h.r.qos); !slices.Equal(got, want) {
		t.Errorf("%s: order %v, want %v", when, got, want)
	}
}

func TestQoSScheduleLowersAndPutsBack(t *testing.T) {
	h := newQoSHarness(t, ModeRun, tue.Add(8*time.Hour), ownerOrder)
	h.runUntil(t, tue.Add(8*time.Hour+55*time.Minute), 5*time.Minute)
	if len(h.r.execs) != 0 || qosStatus(t, h.svc).Active {
		t.Fatalf("before the window: execs %q, status %+v", h.r.execs, qosStatus(t, h.svc))
	}

	h.step(t, 5*time.Minute) // 09:00
	checkOrder(t, h, ownerStreamingLast, "in the window")
	if !qosStatus(t, h.svc).Active {
		t.Errorf("status: %+v", qosStatus(t, h.svc))
	}
	// saved as pending before the commands and saved again once they succeeded
	st, err := store.LoadState(h.paths.State)
	if err != nil {
		t.Fatal(err)
	}
	if l := st.QoS; l == nil || l.Pending || !slices.Equal(l.Set, ownerStreamingLast) || !slices.Equal(l.Orig, ownerOrder) {
		t.Errorf("lease on disk: %+v", l)
	}

	execs := len(h.r.execs)
	h.runUntil(t, tue.Add(17*time.Hour+55*time.Minute), 5*time.Minute)
	if len(h.r.execs) != execs {
		t.Errorf("commands while held: %q", h.r.execs[execs:])
	}
	h.runUntil(t, tue.Add(18*time.Hour+5*time.Minute), 5*time.Minute)
	checkOrder(t, h, ownerOrder, "after the window")
	if qosStatus(t, h.svc).Active || h.svc.st.QoS != nil {
		t.Errorf("after the window: status %+v, lease %+v", qosStatus(t, h.svc), h.svc.st.QoS)
	}
}

func TestQoSDefaultOrderPutBack(t *testing.T) {
	// the owner never changed priorities: the factory order comes back
	h := newQoSHarness(t, ModeRun, tue.Add(10*time.Hour), nil)
	h.step(t, 0)
	checkOrder(t, h, []string{"calling", "gaming", "work", "surfing", "other", "filetransfering", "streaming"}, "in the window")
	h.svc.SetPaused(true) // pause lifts every restriction, priorities too
	h.step(t, time.Minute)
	checkOrder(t, h, factoryOrder, "paused")
	h.svc.SetPaused(false)
	h.step(t, time.Minute)
	if p := router.QoSPriority(h.r.qos, "streaming"); p != 7 {
		t.Errorf("unpaused: streaming %d", p)
	}
}

func TestQoSOwnerEditDuringWindowKept(t *testing.T) {
	h := newQoSHarness(t, ModeRun, tue.Add(10*time.Hour), ownerOrder)
	h.step(t, 0)
	// the owner moves streaming to 2 in the router's web interface: the router swaps it with gaming
	if err := router.ApplyQoSCommand(h.r.qos, router.QoSCommand("streaming", 2)); err != nil {
		t.Fatal(err)
	}
	edited := router.QoSOrder(h.r.qos)
	h.step(t, 5*time.Minute)
	if p := router.QoSPriority(h.r.qos, "streaming"); p != 7 {
		t.Fatalf("schedule must hold in its window: %v", h.r.qos)
	}
	h.runUntil(t, tue.Add(18*time.Hour+5*time.Minute), 30*time.Minute)
	checkOrder(t, h, edited, "after the window (the owner's edit)")
}

func TestQoSFailedCommandRetriedAndUninstallPutsBack(t *testing.T) {
	h := newQoSHarness(t, ModeRun, tue.Add(10*time.Hour), ownerOrder)
	// the reorder takes several swaps; the last one fails, leaving the router half-way
	fail := router.QoSCommand("filetransfering", 6)
	h.r.failExec[fail] = true
	h.step(t, 0)
	if h.svc.Status().EnforceError == "" || h.svc.st.QoS == nil || !h.svc.st.QoS.Pending {
		t.Fatalf("failure: %q, lease %+v", h.svc.Status().EnforceError, h.svc.st.QoS)
	}
	delete(h.r.failExec, fail)
	h.step(t, 5*time.Minute)
	checkOrder(t, h, ownerStreamingLast, "retry")
	if h.svc.Status().EnforceError != "" || h.svc.st.QoS.Pending {
		t.Fatalf("retry: %q, lease %+v", h.svc.Status().EnforceError, h.svc.st.QoS)
	}
	if err := h.svc.Uninstall(context.Background()); err != nil {
		t.Fatal(err)
	}
	checkOrder(t, h, ownerOrder, "after uninstall")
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
	if len(h.r.execs) != 0 || len(st.Pending) == 0 {
		t.Fatalf("execs %q, pending %q", h.r.execs, st.Pending)
	}
	m := maps.Clone(prioritiesOf(factoryOrder))
	for _, c := range st.Pending {
		if err := router.ApplyQoSCommand(m, c); err != nil {
			t.Fatalf("pending %q: %v", c, err)
		}
	}
	if p := m["streaming"]; p != 7 || h.svc.st.QoS != nil {
		t.Errorf("pending %q gives %v, lease %+v", st.Pending, m, h.svc.st.QoS)
	}
}

func TestQoSSamePriorityTwoEntriesAdjacent(t *testing.T) {
	c := qosConfig(t)
	c.QoS = append(c.QoS, store.QoSEntry{Category: "filetransfering", Priority: 7, Enabled: true,
		Windows: []store.Window{{Days: []string{"tue"}, From: "00:00", To: "24:00"}}})
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	h := newHarnessMode(t, ModeRun, tue.Add(10*time.Hour), c, map[string]func(time.Time) bool{})
	h.step(t, 0)
	got := map[string]int{}
	for _, q := range h.svc.Status().QoS {
		got[q.Category] = q.Actual
		if q.Actual != router.QoSPriority(h.r.qos, q.Category) {
			t.Errorf("%s: status %d, router %d", q.Category, q.Actual, router.QoSPriority(h.r.qos, q.Category))
		}
	}
	if got["streaming"]+got["filetransfering"] != 13 {
		t.Errorf("two groupsets of priority 7 must take 6 and 7: %v", got)
	}
}

func TestQoSOwnerMovesAnotherGroupsetDuringWindow(t *testing.T) {
	h := newQoSHarness(t, ModeRun, tue.Add(10*time.Hour), ownerOrder)
	h.step(t, 0)
	// the owner puts gaming first: the router swaps it with calling; streaming stays last
	if err := router.ApplyQoSCommand(h.r.qos, router.QoSCommand("gaming", 1)); err != nil {
		t.Fatal(err)
	}
	h.step(t, 5*time.Minute)
	if p := router.QoSPriority(h.r.qos, "streaming"); p != 7 {
		t.Fatalf("in the window: %v", h.r.qos)
	}
	h.runUntil(t, tue.Add(18*time.Hour+5*time.Minute), 30*time.Minute)
	// the owner's edit stays, streaming is back on its own place
	checkOrder(t, h, []string{"gaming", "calling", "work", "streaming", "surfing", "other", "filetransfering"}, "after the window")
}

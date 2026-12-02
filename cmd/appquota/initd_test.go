package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/diaskooo/app-quota-keenetic/internal/store"
)

// fakeProcs is a process table. A process asked to stop exits unless it is stubborn.
type fakeProcs struct {
	table    map[int][]string
	next     int
	stubborn map[int]bool
	termed   []int
	killed   []int
}

func newFakeProcs() *fakeProcs {
	return &fakeProcs{table: map[int][]string{}, next: 100, stubborn: map[int]bool{}}
}

func (f *fakeProcs) spawn(args []string) (int, error) {
	f.next++
	f.table[f.next] = args
	return f.next, nil
}
func (f *fakeProcs) cmdline(pid int) []string { return f.table[pid] }
func (f *fakeProcs) pids() []int {
	var out []int
	for pid := range f.table {
		out = append(out, pid)
	}
	slices.Sort(out)
	return out
}
func (f *fakeProcs) term(pid int) error {
	f.termed = append(f.termed, pid)
	if !f.stubborn[pid] {
		delete(f.table, pid)
	}
	return nil
}
func (f *fakeProcs) kill(pid int) error {
	f.killed = append(f.killed, pid)
	delete(f.table, pid)
	return nil
}

// fired is a timer that has already gone off: waiting costs nothing in tests.
func fired(time.Duration) <-chan time.Time {
	c := make(chan time.Time, 1)
	c <- time.Time{}
	return c
}

func newTestInit(t *testing.T) (*initScript, *fakeProcs, *bytes.Buffer) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "sbin", "appquota")
	os.MkdirAll(filepath.Dir(bin), 0o755)
	if err := os.WriteFile(bin, []byte("binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	p := initPaths{Bin: bin, Conf: filepath.Join(dir, "etc", "config.json"), StateDir: filepath.Join(dir, "var", "appquota"),
		Log: filepath.Join(dir, "appquota.log"), PID: filepath.Join(dir, "var", "run", "appquota.pid")}
	procs := newFakeProcs()
	var out bytes.Buffer
	s := newInitScript(p, procs, &out)
	s.after = fired
	return s, procs, &out
}

func TestInitStartStopStatus(t *testing.T) {
	s, procs, out := newTestInit(t)

	if code := s.run("status"); code != 1 || !strings.Contains(out.String(), "stopped") {
		t.Fatalf("status before start: code %d, %q", code, out)
	}
	if code := s.run("start"); code != 0 {
		t.Fatalf("start: code %d, %q", code, out)
	}
	raw, err := os.ReadFile(s.p.PID)
	if err != nil {
		t.Fatalf("pidfile: %v", err)
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
	want := []string{s.p.Bin, "supervise", "-config", s.p.Conf, "-state-dir", s.p.StateDir, "-log", s.p.Log}
	if got := procs.cmdline(pid); !slices.Equal(got, want) {
		t.Errorf("started %q, want %q", got, want)
	}
	if _, err := os.Stat(s.p.StateDir); err != nil {
		t.Errorf("state directory not created: %v", err)
	}

	if code := s.run("start"); code != 0 || len(procs.table) != 1 {
		t.Errorf("second start: code %d, %d processes; want one supervisor", code, len(procs.table))
	}
	out.Reset()
	if code := s.run("status"); code != 0 || !strings.Contains(out.String(), "running") {
		t.Errorf("status: code %d, %q", code, out)
	}
	if code := s.run("stop"); code != 0 || len(procs.table) != 0 {
		t.Fatalf("stop: code %d, processes left %v", code, procs.table)
	}
	if _, err := os.Stat(s.p.PID); !os.IsNotExist(err) {
		t.Errorf("pidfile left after stop: %v", err)
	}
	if code := s.run("restart"); code != 0 || len(procs.table) != 1 {
		t.Errorf("restart: code %d, processes %v", code, procs.table)
	}
	if code := s.run("reload"); code != 2 {
		t.Errorf("unknown action: code %d, want 2", code)
	}
}

func TestInitIgnoresStalePidfile(t *testing.T) {
	// after a reboot the PID belongs to some other program
	tests := []struct {
		name    string
		foreign []string
	}{
		{"another program", []string{"/sbin/ndm"}},
		{"another program's supervise", []string{"/opt/sbin/other", "supervise"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, procs, _ := newTestInit(t)
			procs.table[42] = tt.foreign
			os.MkdirAll(filepath.Dir(s.p.PID), 0o755)
			os.WriteFile(s.p.PID, []byte("42\n"), 0o644)

			if code := s.run("start"); code != 0 {
				t.Fatalf("start: code %d", code)
			}
			if len(procs.table) != 2 {
				t.Errorf("supervisor not started over a stale pidfile: %v", procs.table)
			}
			s.run("stop")
			if procs.table[42] == nil || slices.Contains(procs.termed, 42) {
				t.Errorf("stop touched a foreign process: termed %v", procs.termed)
			}
		})
	}
}

func TestInitStopKillsStubbornAndLeftoverProcesses(t *testing.T) {
	s, procs, _ := newTestInit(t)
	s.run("start")
	sup := procs.next
	procs.stubborn[sup] = true
	// a service process of an older init script, without a supervisor
	procs.table[7] = []string{s.p.Bin, "run", "-config", s.p.Conf}
	procs.stubborn[7] = true
	// "appquota uninstall" run by hand is not a service process
	procs.table[8] = []string{s.p.Bin, "uninstall"}

	if code := s.run("stop"); code != 0 {
		t.Fatalf("stop: code %d", code)
	}
	if !slices.Contains(procs.killed, sup) || !slices.Contains(procs.killed, 7) {
		t.Errorf("killed %v, want the supervisor %d and the leftover service 7", procs.killed, sup)
	}
	if procs.table[8] == nil {
		t.Error("stop ended a hand-run uninstall")
	}
}

// A supervisor the pidfile does not name (its write failed, two "start" ran at once) would start the service again
// five seconds after stop — also while uninstall runs. stop and status find it in the process table.
func TestInitFindsSupervisorWithoutPidfile(t *testing.T) {
	s, procs, out := newTestInit(t)
	s.run("start")
	first := procs.next
	stray, _ := procs.spawn([]string{s.p.Bin, "supervise", "-config", s.p.Conf})
	// a supervisor of another installation is not ours
	procs.table[9] = []string{"/other/sbin/appquota", "supervise"}

	if code := s.run("stop"); code != 0 {
		t.Fatalf("stop: code %d", code)
	}
	if procs.table[first] != nil || procs.table[stray] != nil {
		t.Errorf("supervisors left after stop: %v", procs.table)
	}
	if procs.table[9] == nil {
		t.Error("stop ended a supervisor of another binary")
	}

	// no pidfile at all: status sees the supervisor, start does not run a second one and writes the pidfile
	lone, _ := procs.spawn([]string{s.p.Bin, "supervise"})
	out.Reset()
	if code := s.run("status"); code != 0 || !strings.Contains(out.String(), strconv.Itoa(lone)) {
		t.Errorf("status: code %d, %q; want running (supervisor %d)", code, out, lone)
	}
	if code := s.run("start"); code != 0 || len(procs.table) != 2 {
		t.Errorf("start with a supervisor running: code %d, processes %v", code, procs.table)
	}
	if pid, ok := s.running(); !ok || pid != lone {
		t.Errorf("pidfile names %d (%v), want %d", pid, ok, lone)
	}
}

// fakeChild exits with code, or runs until term when code < 0.
type fakeChild struct {
	code   int
	done   chan struct{}
	termed bool
}

func (c *fakeChild) wait() int {
	if c.code >= 0 {
		return c.code
	}
	<-c.done
	return 0
}
func (c *fakeChild) term() { c.termed = true; close(c.done) }

func TestSupervisor(t *testing.T) {
	tests := []struct {
		name      string
		codes     []int           // exit codes of the service runs
		runFor    []time.Duration // how long each run lasts on the fake clock (the clock moves as it starts)
		wantWaits []time.Duration
	}{
		{"crashes back off", []int{1, 1, 1, exitRemoved}, nil, []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second}},
		{"update restarts at once", []int{1, exitRestart, 1, exitRemoved}, nil, []time.Duration{5 * time.Second, 5 * time.Second}},
		{"long run resets the pause", []int{1, 1, 1, exitRemoved}, []time.Duration{0, 0, 11 * time.Minute},
			[]time.Duration{5 * time.Second, 10 * time.Second, 5 * time.Second}},
		{"pause is capped", []int{1, 1, 1, 1, 1, 1, 1, 1, exitRemoved}, nil, []time.Duration{5 * time.Second, 10 * time.Second,
			20 * time.Second, 40 * time.Second, 80 * time.Second, 160 * time.Second, 5 * time.Minute, 5 * time.Minute}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			clock := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
			var waits []time.Duration
			runs := 0
			s := &supervisor{
				start: func() (child, error) {
					if runs < len(tc.runFor) {
						clock = clock.Add(tc.runFor[runs])
					}
					c := &fakeChild{code: tc.codes[runs]}
					runs++
					return c, nil
				},
				now:   func() time.Time { return clock },
				after: func(d time.Duration) <-chan time.Time { waits = append(waits, d); return fired(d) },
				log:   func(string, ...any) {},
			}
			if code := s.run(context.Background()); code != 0 {
				t.Fatalf("run = %d", code)
			}
			if runs != len(tc.codes) {
				t.Errorf("service started %d times, want %d", runs, len(tc.codes))
			}
			if !slices.Equal(waits, tc.wantWaits) {
				t.Errorf("pauses %v, want %v", waits, tc.wantWaits)
			}
		})
	}
}

// TestHelperCrash is the service process of TestChildStderrGoesToLog: it dies the way the Go runtime does.
func TestHelperCrash(t *testing.T) {
	if os.Getenv("APPQUOTA_TEST_HELPER") != "crash" {
		t.Skip("helper process of TestChildStderrGoesToLog")
	}
	os.Stderr.WriteString("fatal error: runtime: out of memory\n")
	os.Exit(2)
}

func TestChildStderrGoesToLog(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "appquota.log")
	if err := os.WriteFile(logPath, []byte("2026/12/01 12:00:00 earlier line\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("APPQUOTA_TEST_HELPER", "crash")
	c, err := startChild(os.Args[0], []string{"-test.run=^TestHelperCrash$"}, logPath)
	if err != nil {
		t.Fatal(err)
	}
	if rc := c.wait(); rc != 2 {
		t.Errorf("exit code %d, want 2", rc)
	}
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "earlier line") || !strings.Contains(string(raw), "fatal error: runtime: out of memory") {
		t.Errorf("log = %q, want the earlier line and the runtime's message appended", raw)
	}
}

func TestSupervisorStopsService(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	c := &fakeChild{code: -1, done: make(chan struct{})}
	started := make(chan struct{})
	s := &supervisor{
		start: func() (child, error) { close(started); return c, nil },
		now:   time.Now,
		after: fired,
		log:   func(string, ...any) {},
	}
	res := make(chan int)
	go func() { res <- s.run(ctx) }()
	<-started
	cancel()
	if code := <-res; code != 0 || !c.termed {
		t.Errorf("run = %d, child stopped %v; want 0 and the service asked to stop", code, c.termed)
	}
}

func TestReenable(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	st := store.NewState()
	st.Uninstalled = true
	st.Paused = true
	if err := store.SaveState(path, st); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if code := run([]string{"reenable", "-state-dir", dir}, &out, &errOut); code != 0 || out.Len() == 0 {
		t.Fatalf("reenable: code %d, out %q, err %q", code, out.String(), errOut.String())
	}
	got, err := store.LoadState(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Uninstalled || !got.Paused {
		t.Errorf("after reenable: uninstalled=%v paused=%v, want false, true", got.Uninstalled, got.Paused)
	}

	// a new installation has no state: nothing to do, nothing written
	empty := t.TempDir()
	out.Reset()
	if code := run([]string{"reenable", "-state-dir", empty}, &out, &errOut); code != 0 || out.Len() != 0 {
		t.Errorf("reenable without state: code %d, out %q", code, out.String())
	}
	if _, err := os.Stat(filepath.Join(empty, "state.json")); !os.IsNotExist(err) {
		t.Errorf("reenable created a state file: %v", err)
	}
}

func TestSetMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	steps := []struct {
		args     []string
		wantCode int
		wantOut  string
	}{
		{[]string{"-config", path}, 0, "dry-run"}, // a new installation: created in observation mode
		{[]string{"run", "-config", path}, 0, "run"},
		{[]string{"dry-run", "-if-unset", "-config", path}, 0, "run"}, // install.sh must not override the page
		{[]string{"-config", path}, 0, "run"},
		{[]string{"block", "-config", path}, 2, ""},
	}
	for _, st := range steps {
		var out, errOut bytes.Buffer
		code := run(append([]string{"mode"}, st.args...), &out, &errOut)
		if code != st.wantCode || strings.TrimSpace(out.String()) != st.wantOut {
			t.Errorf("mode %q: code %d, out %q (%s); want %d, %q", st.args, code, out.String(), errOut.String(), st.wantCode, st.wantOut)
		}
	}
}

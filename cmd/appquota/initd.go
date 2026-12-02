package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The init entry is the binary itself: /opt/etc/init.d/S99appquota is a symlink to /opt/sbin/appquota, and the
// program started under that name acts as the init script (start | stop | restart | status). The router's own
// /bin/sh only hands scripts to an interpreter in /opt, so without Entware a shell init script cannot run at all;
// with Entware, rc.unslung runs the symlink as a program.
const initName = "S99appquota"

// Exit codes of the service process that the supervisor acts on.
const (
	exitRestart = 3 // a new binary is in place (update from the page): start it at once
	exitRemoved = 4 // appquota removed itself from the page: do not start again
)

// initPaths are the files of an installation under /opt.
type initPaths struct {
	Bin      string // the binary (the init entry links to it)
	Conf     string
	StateDir string
	Log      string
	PID      string // supervisor PID; belongs to the init entry: start writes it, stop removes it
}

func defaultInitPaths(bin string) initPaths {
	return initPaths{Bin: bin, Conf: "/opt/etc/appquota/config.json", StateDir: "/opt/var/appquota",
		Log: "/tmp/appquota.log", PID: "/opt/var/run/appquota.pid"}
}

// serviceArgs are the arguments of the service process the supervisor runs.
func (p initPaths) serviceArgs() []string {
	return []string{"serve", "-config", p.Conf, "-state-dir", p.StateDir, "-log", p.Log}
}

// procs is what the init entry needs from the operating system (processes, signals); faked in tests.
type procs interface {
	// spawn starts args as a daemon (own session, no inherited descriptors) and returns its PID.
	spawn(args []string) (int, error)
	// cmdline returns the arguments a process was started with; nil if there is no such process.
	cmdline(pid int) []string
	pids() []int
	term(pid int) error
	kill(pid int) error
}

type initScript struct {
	p      initPaths
	os     procs
	out    io.Writer
	after  func(time.Duration) <-chan time.Time // waits between checks while stopping
	stopIn time.Duration                        // how long stop waits for the supervisor, then for a leftover service
}

func newInitScript(p initPaths, os procs, out io.Writer) *initScript {
	return &initScript{p: p, os: os, out: out, after: time.After, stopIn: 20 * time.Second}
}

// run carries out an init action; Entware's rc.unslung adds a caller argument, which is ignored.
func (s *initScript) run(action string) int {
	switch action {
	case "start":
		return s.start()
	case "stop":
		return s.stop()
	case "restart":
		if code := s.stop(); code != 0 {
			return code
		}
		return s.start()
	case "status":
		if sups := s.supervisors(); len(sups) > 0 {
			fmt.Fprintf(s.out, "appquota: running (supervisor %d)\n", sups[0])
			return 0
		}
		fmt.Fprintln(s.out, "appquota: stopped")
		return 1
	}
	fmt.Fprintf(s.out, "usage: %s {start|stop|restart|status}\n", initName)
	return 2
}

// running reads the pidfile. It lives on flash and survives a reboot, when its PID may belong to another
// process: it counts only if that process is a supervisor of this binary.
func (s *initScript) running() (int, bool) {
	raw, err := os.ReadFile(s.p.PID)
	if err != nil {
		return 0, false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 0 {
		return 0, false
	}
	return pid, s.isSupervisor(pid)
}

// isSupervisor reports whether process pid is a supervisor of this binary: the same path, not just the argument
// (after a reboot the pidfile's PID may belong to another program's "supervise").
func (s *initScript) isSupervisor(pid int) bool {
	args := s.os.cmdline(pid)
	return len(args) > 1 && args[0] == s.p.Bin && args[1] == "supervise"
}

// supervisors are the running supervisors: the one in the pidfile and any other of this binary found in /proc.
// The pidfile alone may miss one (its write failed, two "start" ran at once), and a supervisor left running
// would start the service again right after stop — also during a removal.
func (s *initScript) supervisors() []int {
	var out []int
	if pid, ok := s.running(); ok {
		out = append(out, pid)
	}
	for _, pid := range s.os.pids() {
		if s.isSupervisor(pid) && !slices.Contains(out, pid) {
			out = append(out, pid)
		}
	}
	return out
}

func (s *initScript) start() int {
	if sups := s.supervisors(); len(sups) > 0 {
		if _, ok := s.running(); !ok {
			os.MkdirAll(filepath.Dir(s.p.PID), 0o755)
			os.WriteFile(s.p.PID, []byte(strconv.Itoa(sups[0])+"\n"), 0o644) // best effort: stop finds it anyway
		}
		fmt.Fprintln(s.out, "appquota: already running")
		return 0
	}
	if _, err := os.Stat(s.p.Bin); err != nil {
		fmt.Fprintf(s.out, "appquota: %v\n", err)
		return 1
	}
	for _, dir := range []string{s.p.StateDir, filepath.Dir(s.p.PID)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			fmt.Fprintf(s.out, "appquota: %v\n", err)
			return 1
		}
	}
	pid, err := s.os.spawn(append([]string{s.p.Bin, "supervise"}, s.p.serviceArgs()[1:]...))
	if err != nil {
		fmt.Fprintf(s.out, "appquota: start: %v\n", err)
		return 1
	}
	if err := os.WriteFile(s.p.PID, []byte(strconv.Itoa(pid)+"\n"), 0o644); err != nil {
		fmt.Fprintf(s.out, "appquota: pidfile: %v\n", err)
	}
	fmt.Fprintln(s.out, "appquota: started")
	return 0
}

func (s *initScript) stop() int {
	if sups := s.supervisors(); len(sups) > 0 {
		for _, pid := range sups {
			s.os.term(pid)
		}
		if !s.waitGone(func() bool { return len(s.supervisors()) > 0 }) {
			fmt.Fprintf(s.out, "appquota: supervisor did not stop in %s, killing it\n", s.stopIn)
			for _, pid := range s.supervisors() {
				s.os.kill(pid)
			}
		}
	}
	// a service process left without its supervisor: stop it too, or "uninstall" would race with it
	if left := s.servicePIDs(); len(left) > 0 {
		for _, pid := range left {
			s.os.term(pid)
		}
		if !s.waitGone(func() bool { return len(s.servicePIDs()) > 0 }) {
			for _, pid := range s.servicePIDs() {
				s.os.kill(pid)
			}
		}
	}
	os.Remove(s.p.PID)
	fmt.Fprintln(s.out, "appquota: stopped")
	return 0
}

// waitGone polls alive until it reports false or stopIn passes; false = still alive.
func (s *initScript) waitGone(alive func() bool) bool {
	deadline := s.after(s.stopIn)
	for alive() {
		select {
		case <-deadline:
			return !alive()
		case <-s.after(200 * time.Millisecond):
		}
	}
	return true
}

// servicePIDs are the service processes of this binary (not "uninstall" or "version" run by hand).
func (s *initScript) servicePIDs() []int {
	var out []int
	for _, pid := range s.os.pids() {
		args := s.os.cmdline(pid)
		if len(args) > 1 && args[0] == s.p.Bin && (args[1] == "serve" || args[1] == "run" || args[1] == "dry-run") {
			out = append(out, pid)
		}
	}
	return out
}

// child is a running service process.
type child interface {
	wait() int // exit code; -1 when killed by a signal
	term()
}

// supervisor keeps the service process running: it restarts it after a crash with a growing pause
// (5 s … 5 min, back to 5 s after 10 minutes of normal work), at once after an update, never after a removal.
// A stop request (ctx) is passed on to the service, which saves its state before exiting.
type supervisor struct {
	start func() (child, error)
	now   func() time.Time
	after func(time.Duration) <-chan time.Time
	log   func(format string, a ...any)
}

func (s *supervisor) run(ctx context.Context) int {
	backoff := 5 * time.Second
	for {
		started := s.now()
		c, err := s.start()
		rc := -1
		if err != nil {
			s.log("supervisor: appquota не запустился: %v", err)
		} else {
			done := make(chan int, 1)
			go func() { done <- c.wait() }()
			select {
			case <-ctx.Done():
				c.term()
				<-done
				return 0
			case rc = <-done:
			}
		}
		switch rc {
		case exitRestart:
			s.log("supervisor: appquota обновлён, запускаю новую версию")
			backoff = 5 * time.Second
			continue
		case exitRemoved:
			s.log("supervisor: appquota удалён, супервизор завершается")
			return 0
		}
		if s.now().Sub(started) > 10*time.Minute {
			backoff = 5 * time.Second // ran long enough: a fresh failure
		}
		s.log("supervisor: appquota exited rc=%d, restart in %s", rc, backoff)
		select {
		case <-ctx.Done():
			return 0
		case <-s.after(backoff):
		}
		backoff = min(backoff*2, 5*time.Minute)
	}
}

// runInit is the program started as /opt/etc/init.d/S99appquota.
func runInit(args []string, stdout io.Writer) int {
	if len(args) == 0 {
		args = []string{""}
	}
	bin, err := os.Executable() // the binary the symlink leads to
	if err != nil {
		fmt.Fprintf(stdout, "appquota: %v\n", err)
		return 1
	}
	return newInitScript(defaultInitPaths(bin), osProcs{}, stdout).run(args[0])
}

// errUnsupported: process control is implemented for Linux (the router) only.
var errUnsupported = errors.New("only on Linux")

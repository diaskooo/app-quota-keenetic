package main

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
)

// osProcs controls processes through /proc and signals.
type osProcs struct{}

// spawn starts a daemon: a new session (no controlling terminal, not killed with the caller's session), stdin,
// stdout and stderr on /dev/null and no other descriptors (Go opens files close-on-exec). Holding the caller's
// pipe would make "opkg install … | …" or an SSH session wait for the daemon forever.
func (osProcs) spawn(args []string) (int, error) {
	cmd := exec.Command(args[0], args[1:]...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	pid := cmd.Process.Pid
	cmd.Process.Release()
	return pid, nil
}

func (osProcs) cmdline(pid int) []string {
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
	if err != nil || len(raw) == 0 {
		return nil
	}
	return strings.Split(strings.TrimRight(string(raw), "\x00"), "\x00")
}

func (osProcs) pids() []int {
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	var out []int
	for _, e := range ents {
		if pid, err := strconv.Atoi(e.Name()); err == nil {
			out = append(out, pid)
		}
	}
	return out
}

func (osProcs) term(pid int) error { return syscall.Kill(pid, syscall.SIGTERM) }
func (osProcs) kill(pid int) error { return syscall.Kill(pid, syscall.SIGKILL) }

// terminate asks a service process to stop (it saves its state on SIGTERM).
func terminate(p *os.Process) { p.Signal(syscall.SIGTERM) }

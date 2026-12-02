//go:build !linux

package main

import "os"

// osProcs: process control is needed on the router (Linux) only; elsewhere the init entry reports so.
type osProcs struct{}

func (osProcs) spawn(args []string) (int, error) { return 0, errUnsupported }
func (osProcs) cmdline(pid int) []string         { return nil }
func (osProcs) pids() []int                      { return nil }
func (osProcs) term(pid int) error               { return errUnsupported }
func (osProcs) kill(pid int) error               { return errUnsupported }

func terminate(p *os.Process) { p.Kill() }

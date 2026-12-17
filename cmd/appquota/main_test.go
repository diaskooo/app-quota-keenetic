package main

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/diaskooo/app-quota-keenetic/internal/service"
)

func TestHomeAuthEndpoint(t *testing.T) {
	tests := []struct {
		name  string
		addrs []service.LANAddr
		err   error
		want  string
	}{
		{"home segment", []service.LANAddr{{IP: "10.1.30.1", Interface: "br1"}, {IP: "192.168.5.1", Interface: "br0"}}, nil, "http://192.168.5.1/auth"},
		{"only other segments", []service.LANAddr{{IP: "10.1.30.1", Interface: "br1"}}, nil, ""},
		{"interfaces unavailable", nil, errors.New("boom"), ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := homeAuthEndpoint(func() ([]service.LANAddr, error) { return tt.addrs, tt.err })
			if got != tt.want {
				t.Errorf("endpoint = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRun(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		wantCode   int
		wantStdout string
		wantStderr string
	}{
		{name: "no args prints usage", args: nil, wantCode: 2, wantStderr: "usage:"},
		{name: "version", args: []string{"version"}, wantCode: 0, wantStdout: "dev"},
		{name: "unknown mode", args: []string{"bogus"}, wantCode: 2, wantStderr: `unknown mode "bogus"`},
		{name: "run with missing config fails cleanly", args: []string{"run", "-config", "does-not-exist.json"}, wantCode: 1, wantStderr: "конфигурация"},
		{name: "uninstall with missing config fails cleanly", args: []string{"uninstall", "-config", "does-not-exist.json"}, wantCode: 1, wantStderr: "конфигурация"},
		{name: "dry-run with missing config fails cleanly", args: []string{"dry-run", "-config", "does-not-exist.json"}, wantCode: 1, wantStderr: "конфигурация"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			code := run(tt.args, &out, &errOut)
			if code != tt.wantCode {
				t.Fatalf("exit code = %d, want %d", code, tt.wantCode)
			}
			if !strings.Contains(out.String(), tt.wantStdout) {
				t.Errorf("stdout = %q, want to contain %q", out.String(), tt.wantStdout)
			}
			if !strings.Contains(errOut.String(), tt.wantStderr) {
				t.Errorf("stderr = %q, want to contain %q", errOut.String(), tt.wantStderr)
			}
		})
	}
}

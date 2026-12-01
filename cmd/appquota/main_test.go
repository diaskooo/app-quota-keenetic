package main

import (
	"bytes"
	"strings"
	"testing"
)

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

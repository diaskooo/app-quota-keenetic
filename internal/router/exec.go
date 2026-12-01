package router

import (
	"context"
	"encoding/json"
	"fmt"
)

// ExecResult is the outcome of one CLI command run through RCI "parse".
type ExecResult struct {
	Cmd      string
	Messages []string
	Err      error // set if the router reported an error for this command
}

// Exec runs CLI commands (single-line form) in one RCI batch, in order. The batch error is returned only
// when the request itself failed; per-command failures are in the results.
func (c *RCI) Exec(ctx context.Context, cmds []string) ([]ExecResult, error) {
	if len(cmds) == 0 {
		return nil, nil
	}
	batch := make([]any, len(cmds))
	for i, cmd := range cmds {
		batch[i] = map[string]any{"parse": cmd}
	}
	ans, err := c.do(ctx, batch)
	if err != nil {
		return nil, err
	}
	out := make([]ExecResult, len(cmds))
	for i, raw := range ans {
		out[i] = parseExec(cmds[i], raw)
	}
	return out, nil
}

func parseExec(cmd string, raw json.RawMessage) ExecResult {
	r := ExecResult{Cmd: cmd}
	var a struct {
		Parse struct {
			Status []status `json:"status"`
		} `json:"parse"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		r.Err = fmt.Errorf("parse answer for %q: %w", cmd, err)
		return r
	}
	for _, s := range a.Parse.Status {
		r.Messages = append(r.Messages, s.Message)
		if s.Status == "error" && r.Err == nil {
			r.Err = fmt.Errorf("%s: %s", s.Ident, s.Message)
		}
	}
	return r
}

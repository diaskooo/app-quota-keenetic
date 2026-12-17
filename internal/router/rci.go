package router

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// DefaultEndpoint is the RCI endpoint inside the router (with an access token, see Tokens; without one on
// older firmware).
const DefaultEndpoint = "http://127.0.0.1:79/rci/"

// RCI talks to KeeneticOS through its JSON RCI API (batched POST requests).
type RCI struct {
	Endpoint     string
	AuthEndpoint string // login endpoint of the router's web interface; empty = DefaultAuthEndpoint
	// AuthFallback returns the login endpoint to use when AuthEndpoint answers 403: the web interface on the
	// router's home-network address. Called at each such login, so a changed address is followed; "" = none.
	AuthFallback func() string
	Client       *http.Client
	Tokens       *Tokens // RCI access token; nil = requests without a token
}

// requestTimeout caps one RCI request; callers bound their work with a context. On a router short of memory
// (ndm partly in swap) the first request after a pause took 5–10 s and more (KN-2310, 5.2 Beta 5).
const requestTimeout = 25 * time.Second

// NewRCI returns a client for the given endpoint with a sane timeout.
func NewRCI(endpoint string) *RCI {
	if endpoint == "" {
		endpoint = DefaultEndpoint
	}
	return &RCI{Endpoint: endpoint, Client: &http.Client{Timeout: requestTimeout, CheckRedirect: noRedirect}}
}

// noRedirect: RCI never redirects, and a redirect would carry the access token (X-NDMA-TKN, admin rights; Go keeps
// custom headers across hosts) wherever it points. The redirect answer itself is returned as an error status.
func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// stream sends a batch of commands and returns the response body for the caller to decode (and close).
// With Tokens set, the request carries the access token; when the router refuses it (401/403), a token is
// issued (or the obsolete access without a token is tried) and the request is sent once more.
func (c *RCI) stream(ctx context.Context, cmds []any) (io.ReadCloser, error) {
	body, err := json.Marshal(cmds)
	if err != nil {
		return nil, fmt.Errorf("rci: encode request: %w", err)
	}
	tok := c.Tokens.current(ctx, c)
	resp, err := c.post(ctx, c.Client, c.Endpoint, body, tok.Value)
	if err != nil {
		return nil, err
	}
	if isAuthStatus(resp.StatusCode) && c.Tokens != nil {
		drain(resp)
		next, retry := c.Tokens.rejected(ctx, c, tok)
		if !retry {
			c.Tokens.setMode(AccessDenied, Token{})
			return nil, &AuthError{Code: resp.StatusCode, WithToken: tok.Value != ""}
		}
		tok = next
		if resp, err = c.post(ctx, c.Client, c.Endpoint, body, tok.Value); err != nil {
			return nil, err
		}
	}
	if isAuthStatus(resp.StatusCode) {
		drain(resp)
		c.Tokens.setMode(AccessDenied, Token{})
		return nil, &AuthError{Code: resp.StatusCode, WithToken: tok.Value != ""}
	}
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 200))
		resp.Body.Close()
		return nil, fmt.Errorf("rci: HTTP %d: %s", resp.StatusCode, raw)
	}
	if tok.Value != "" {
		c.Tokens.setMode(AccessToken, tok)
	} else {
		c.Tokens.setMode(AccessLegacy, tok)
	}
	return resp.Body, nil
}

func drain(resp *http.Response) {
	io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	resp.Body.Close()
}

// do sends a batch of commands and returns the raw answer for each, in order.
func (c *RCI) do(ctx context.Context, cmds []any) ([]json.RawMessage, error) {
	body, err := c.stream(ctx, cmds)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	raw, err := io.ReadAll(io.LimitReader(body, 16<<20))
	if err != nil {
		return nil, fmt.Errorf("rci: read response: %w", err)
	}
	var out []json.RawMessage
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("rci: decode response: %w", err)
	}
	if len(out) != len(cmds) {
		return nil, fmt.Errorf("rci: got %d answers for %d commands", len(out), len(cmds))
	}
	return out, nil
}

// show builds {"show": {a: {b: ... args}}} for a path like "ntce", "rrd".
func show(args map[string]any, path ...string) map[string]any {
	var node any = args
	if args == nil {
		node = map[string]any{}
	}
	for i := len(path) - 1; i >= 0; i-- {
		node = map[string]any{path[i]: node}
	}
	return map[string]any{"show": node}
}

// status is the error/message block KeeneticOS attaches to answers.
type status struct {
	Status  string `json:"status"`
	Code    string `json:"code"`
	Ident   string `json:"ident"`
	Message string `json:"message"`
}

func firstError(st []status) *status {
	for i := range st {
		if st[i].Status == "error" {
			return &st[i]
		}
	}
	return nil
}

// State implements Router.
func (c *RCI) State(ctx context.Context) (State, error) {
	ans, err := c.do(ctx, []any{
		show(nil, "system"),
		show(nil, "ntp", "status"),
		show(nil, "clock", "date"),
		show(nil, "ntce", "status"),
		show(nil, "ntce", "hosts"),
		show(nil, "running-config"),
		show(nil, "ndns"),
	})
	if err != nil {
		return State{}, err
	}
	return parseState(ans)
}

func parseState(ans []json.RawMessage) (State, error) {
	var st State
	var sys struct {
		Show struct {
			System struct {
				Uptime json.Number `json:"uptime"`
			} `json:"system"`
		} `json:"show"`
	}
	if err := json.Unmarshal(ans[0], &sys); err != nil {
		return st, fmt.Errorf("parse show system: %w", err)
	}
	up, err := strconv.ParseFloat(sys.Show.System.Uptime.String(), 64)
	if err != nil {
		return st, fmt.Errorf("parse uptime %q: %w", sys.Show.System.Uptime, err)
	}
	st.Uptime = up

	var ntp struct {
		Show struct {
			NTP struct {
				Status struct {
					Synchronized bool `json:"synchronized"`
				} `json:"status"`
			} `json:"ntp"`
		} `json:"show"`
	}
	if err := json.Unmarshal(ans[1], &ntp); err != nil {
		return st, fmt.Errorf("parse show ntp status: %w", err)
	}
	st.Synced = ntp.Show.NTP.Status.Synchronized

	zone, err := parseZone(ans[2])
	if err != nil {
		return st, err
	}
	st.Zone = zone

	var ns struct {
		Show struct {
			NTCE struct {
				Status struct {
					Database struct {
						Hosts int `json:"hosts"`
					} `json:"database"`
				} `json:"status"`
			} `json:"ntce"`
		} `json:"show"`
	}
	if err := json.Unmarshal(ans[3], &ns); err != nil {
		return st, fmt.Errorf("parse show ntce status: %w", err)
	}
	st.NTCE.DatabaseHosts = ns.Show.NTCE.Status.Database.Hosts

	present, err := parsePresent(ans[4])
	if err != nil {
		return st, err
	}
	st.Present = present

	lines, err := parseRunningConfig(ans[5])
	if err != nil {
		return st, err
	}
	st.NTCE.ServiceEnabled = hasLine(lines, "service ntce")
	st.NTCE.StatsEnabled = !statsDisabled(lines)
	st.Proxies = ParseProxies(lines)
	if len(ans) > 6 {
		st.KeenDNS = parseKeenDNS(ans[6])
	}
	st.Filter = ParseFilter(lines)
	st.Shapes = ParseShapes(lines)
	st.QoS = ParseQoS(lines)
	return st, nil
}

func parseZone(raw json.RawMessage) (*time.Location, error) {
	var cd struct {
		Show struct {
			Clock struct {
				Date struct {
					TZ []struct {
						Locality  string `json:"locality"`
						StdOffset int    `json:"stdoffset"`
					} `json:"tz"`
				} `json:"date"`
			} `json:"clock"`
		} `json:"show"`
	}
	if err := json.Unmarshal(raw, &cd); err != nil {
		return nil, fmt.Errorf("parse show clock date: %w", err)
	}
	tz := cd.Show.Clock.Date.TZ
	if len(tz) == 0 {
		// unknown (State.Zone nil): the caller keeps the zone it has; UTC would move the local date back and forth
		return nil, nil
	}
	// The zone database (handles DST) comes from ZONEINFO / the system, else from the copy embedded by
	// cmd/appquota (time/tzdata); the fixed standard offset is left for unknown locality names.
	if loc, err := time.LoadLocation(tz[0].Locality); err == nil && tz[0].Locality != "" {
		return loc, nil
	}
	return time.FixedZone(tz[0].Locality, tz[0].StdOffset), nil
}

func parsePresent(raw json.RawMessage) (map[string]map[Target]bool, error) {
	var h struct {
		Show struct {
			NTCE struct {
				Hosts struct {
					Host []struct {
						MAC         string `json:"mac"`
						Application []struct {
							ID      int `json:"id-num"`
							GroupID int `json:"group-id"`
						} `json:"application"`
					} `json:"host"`
				} `json:"hosts"`
			} `json:"ntce"`
		} `json:"show"`
	}
	if err := json.Unmarshal(raw, &h); err != nil {
		return nil, fmt.Errorf("parse show ntce hosts: %w", err)
	}
	out := make(map[string]map[Target]bool, len(h.Show.NTCE.Hosts.Host))
	for _, host := range h.Show.NTCE.Hosts.Host {
		mac := strings.ToLower(host.MAC)
		set := out[mac]
		if set == nil {
			set = make(map[Target]bool)
			out[mac] = set
		}
		for _, app := range host.Application {
			set[Target{Kind: KindApplication, ID: app.ID}] = true
			set[Target{Kind: KindGroup, ID: app.GroupID}] = true
		}
	}
	return out, nil
}

func parseRunningConfig(raw json.RawMessage) ([]string, error) {
	var rc struct {
		Show struct {
			RunningConfig struct {
				Message []string `json:"message"`
			} `json:"running-config"`
		} `json:"show"`
	}
	if err := json.Unmarshal(raw, &rc); err != nil {
		return nil, fmt.Errorf("parse show running-config: %w", err)
	}
	return rc.Show.RunningConfig.Message, nil
}

// UserTags implements Router.
func (c *RCI) UserTags(ctx context.Context, login string) ([]string, error) {
	return queryUserTags(ctx, c.do, login)
}

// queryUserTags reads the user's tags from the user section of the configuration ("show rc user", a few hundred
// bytes). running-config is tens of kilobytes: on a router short of memory (ndm in swap) building it takes 5–10 s,
// which used up the login's time. Firmware without "show rc user" falls back to running-config.
func queryUserTags(ctx context.Context, run func(context.Context, []any) ([]json.RawMessage, error), login string) ([]string, error) {
	ans, err := run(ctx, []any{show(nil, "rc", "user")})
	if err != nil {
		return nil, err
	}
	if tags, ok, err := parseRCUserTags(ans[0], login); err != nil || ok {
		return tags, err
	}
	ans, err = run(ctx, []any{show(nil, "running-config")})
	if err != nil {
		return nil, err
	}
	lines, err := parseRunningConfig(ans[0])
	if err != nil {
		return nil, err
	}
	return userTags(lines, login), nil
}

// parseRCUserTags reads {"show":{"rc":{"user":{"<login>":{"tag":[...]}}}}}; ok is false when the answer has no
// user section (an error status instead: the command is not supported).
func parseRCUserTags(raw json.RawMessage, login string) (tags []string, ok bool, err error) {
	var a struct {
		Show struct {
			RC struct {
				User map[string]json.RawMessage `json:"user"`
			} `json:"rc"`
		} `json:"show"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, false, fmt.Errorf("parse show rc user: %w", err)
	}
	if a.Show.RC.User == nil {
		return nil, false, nil
	}
	u, found := a.Show.RC.User[login]
	if !found {
		return nil, true, nil
	}
	var user struct {
		Tag json.RawMessage `json:"tag"`
	}
	if err := json.Unmarshal(u, &user); err != nil {
		return nil, false, fmt.Errorf("parse show rc user %q: %w", login, err)
	}
	if len(user.Tag) == 0 {
		return []string{}, true, nil
	}
	// a list; a single string is accepted too
	if err := json.Unmarshal(user.Tag, &tags); err != nil {
		var one string
		if json.Unmarshal(user.Tag, &one) != nil {
			return nil, false, fmt.Errorf("parse show rc user %q: tag: %w", login, err)
		}
		tags = []string{one}
	}
	return tags, true, nil
}

// userTags finds "user <login>" and collects the "tag X" lines indented under it.
func userTags(lines []string, login string) []string {
	var tags []string
	in := false
	for _, line := range lines {
		indented := strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t")
		switch {
		case !indented && strings.TrimSpace(line) == "user "+login:
			in, tags = true, []string{}
		case in && indented:
			if f := strings.Fields(line); len(f) == 2 && f[0] == "tag" {
				tags = append(tags, f[1])
			}
		case in:
			return tags
		}
	}
	return tags
}

func hasLine(lines []string, want string) bool {
	for _, line := range lines {
		if strings.TrimSpace(line) == want {
			return true
		}
	}
	return false
}

// Series implements Router. All queries go in one RCI batch. NTCE targets are read from "show ntce rrd";
// KindHost from "show ip hotspot chart", one command per host: with several hosts in "items" the answer stops at
// the first host without data.
func (c *RCI) Series(ctx context.Context, qs []Query) ([]Series, error) {
	if len(qs) == 0 {
		return nil, nil
	}
	cmds := make([]any, len(qs))
	for i, q := range qs {
		if q.Target.Kind == KindHost {
			cmds[i] = show(map[string]any{"items": q.MAC, "detail": q.Detail, "attributes": "sumbytes"}, "ip", "hotspot", "chart")
			continue
		}
		args := map[string]any{
			"mac":    q.MAC,
			"attrib": "sumbytes",
			"detail": q.Detail,
		}
		switch q.Target.Kind {
		case KindApplication:
			args["application"] = true
			args["application-id"] = q.Target.ID
		case KindGroup:
			args["group"] = true
			args["group-id"] = q.Target.ID
		default:
			return nil, fmt.Errorf("rci: unknown target kind %q", q.Target.Kind)
		}
		cmds[i] = show(args, "ntce", "rrd")
	}
	ans, err := c.do(ctx, cmds)
	if err != nil {
		return nil, err
	}
	out := make([]Series, len(qs))
	for i, raw := range ans {
		if qs[i].Target.Kind == KindHost {
			out[i] = parseHostSeries(qs[i], raw)
		} else {
			out[i] = parseSeries(qs[i], raw)
		}
	}
	return out, nil
}

// rrdPoint is one bucket as the router sends it: t is the uptime (a fraction in NTCE rrd, an integer in the
// per-host chart), v the bytes.
type rrdPoint struct {
	T json.Number `json:"t"`
	V int64       `json:"v"`
}

// toPoints converts buckets, newest first as the router sends them.
func toPoints(q Query, data []rrdPoint) ([]Point, error) {
	out := make([]Point, 0, len(data))
	for _, d := range data {
		t, err := strconv.ParseFloat(d.T.String(), 64)
		if err != nil {
			return nil, fmt.Errorf("rrd %s: bad t %q: %w", q.MAC, d.T, err)
		}
		out = append(out, Point{Uptime: t, Bytes: d.V})
	}
	return out, nil
}

// parseHostSeries reads the answer to "show ip hotspot chart" for one host. A host without data (never seen
// since boot, or unregistered: those are only counted together) is Missing.
func parseHostSeries(q Query, raw json.RawMessage) Series {
	s := Series{Query: q}
	var r struct {
		Show struct {
			IP struct {
				Hotspot struct {
					Chart struct {
						Bar []struct {
							MAC  string `json:"mac"`
							Bars []struct {
								Attribute string     `json:"attribute"`
								Data      []rrdPoint `json:"data"`
							} `json:"bars"`
						} `json:"bar"`
						Status []status `json:"status"`
					} `json:"chart"`
				} `json:"hotspot"`
			} `json:"ip"`
		} `json:"show"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		s.Err = fmt.Errorf("parse hotspot chart %s: %w", q.MAC, err)
		return s
	}
	chart := r.Show.IP.Hotspot.Chart
	if e := firstError(chart.Status); e != nil {
		if e.Ident == "Hotspot::Account" && strings.Contains(strings.ToLower(e.Message), "no data") {
			s.Missing = true
			return s
		}
		s.Err = fmt.Errorf("hotspot chart %s: %s: %s", q.MAC, e.Ident, e.Message)
		return s
	}
	for _, b := range chart.Bar {
		if !strings.EqualFold(b.MAC, q.MAC) {
			continue
		}
		for _, a := range b.Bars {
			if a.Attribute != "sumbytes" {
				continue
			}
			pts, err := toPoints(q, a.Data)
			if err != nil {
				s.Err = err
				return s
			}
			s.Points = pts
			return s
		}
	}
	s.Missing = true
	return s
}

func parseSeries(q Query, raw json.RawMessage) Series {
	s := Series{Query: q}
	var r struct {
		Show struct {
			NTCE struct {
				RRD struct {
					Data   []rrdPoint `json:"data"`
					Status []status   `json:"status"`
				} `json:"rrd"`
			} `json:"ntce"`
		} `json:"show"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		s.Err = fmt.Errorf("parse rrd %s %s/%d: %w", q.MAC, q.Target.Kind, q.Target.ID, err)
		return s
	}
	rrd := r.Show.NTCE.RRD
	if e := firstError(rrd.Status); e != nil {
		if isMissing(e) {
			s.Missing = true
			return s
		}
		s.Err = fmt.Errorf("rrd %s %s/%d: %s: %s", q.MAC, q.Target.Kind, q.Target.ID, e.Ident, e.Message)
		return s
	}
	s.Points, s.Err = toPoints(q, rrd.Data)
	return s
}

// isMissing reports router errors that mean "this host has no data for the target".
func isMissing(e *status) bool {
	if e.Ident != "Ntce::Database" {
		return false
	}
	m := strings.ToLower(e.Message)
	return strings.Contains(m, "not found") || strings.Contains(m, "is absent")
}

package router

import (
	"context"
	"fmt"
	"maps"
	"sort"
	"strings"
	"sync"
)

// Fake is an in-memory Router for tests. Data maps a (MAC, target, detail) to the points to return;
// a query without data comes back as Missing. Fail makes the listed queries return an error.
// Exec interprets the filter/speed-limit/service commands the service issues and applies them to St, so a following
// State call sees the result — like the real router.
type Fake struct {
	mu      sync.Mutex
	St      State
	StErr   error
	Data    map[Query][]Point
	Fail    map[Query]error
	BatchEr error
	Calls   [][]Query // every Series call, for assertions

	ExecCalls [][]string       // every Exec batch
	FailCmd   map[string]error // commands (exact text) that fail
	Saves     int              // "system configuration save" count

	HostList     []Host
	Items        []CatalogItem
	CatalogErr   error
	CatalogCalls int

	Users   map[string]string   // login -> password for Authenticate
	Tags    map[string][]string // login -> access tags for UserTags
	AuthErr error               // router unreachable during Authenticate / UserTags

	ProxyErr error // SetProxy fails

	Acc       Access   // returned by Access
	TokenErr  error    // SetAccessToken fails
	TokenSets []string // every SetAccessToken value ("" = issue a new one)
	Revoked   int      // RevokeAccessToken calls
	RevokeErr error    // RevokeAccessToken fails
}

// NewFake returns an empty fake.
func NewFake() *Fake {
	return &Fake{
		Data: map[Query][]Point{}, Fail: map[Query]error{}, FailCmd: map[string]error{},
		St: State{Filter: FilterConfig{Profiles: map[string]*Profile{}, Hosts: map[string][]string{}, Interfaces: map[string]string{}},
			Shapes: map[string]Shape{}, QoS: map[string]int{}},
	}
}

// State implements Router. The returned filter config is a deep copy.
func (f *Fake) State(ctx context.Context) (State, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st := f.St
	st.Filter = f.St.Filter.Clone()
	st.Shapes = CloneShapes(f.St.Shapes)
	st.QoS = maps.Clone(f.St.QoS)
	st.Proxies = maps.Clone(f.St.Proxies)
	return st, f.StErr
}

// Series implements Router.
func (f *Fake) Series(ctx context.Context, qs []Query) ([]Series, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Calls = append(f.Calls, append([]Query(nil), qs...))
	if f.BatchEr != nil {
		return nil, f.BatchEr
	}
	out := make([]Series, len(qs))
	for i, q := range qs {
		out[i].Query = q
		if err, ok := f.Fail[q]; ok {
			out[i].Err = err
			continue
		}
		pts, ok := f.Data[q]
		if !ok {
			out[i].Missing = true
			continue
		}
		out[i].Points = append([]Point(nil), pts...)
	}
	return out, nil
}

// Exec implements Router.
func (f *Fake) Exec(ctx context.Context, cmds []string) ([]ExecResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ExecCalls = append(f.ExecCalls, append([]string(nil), cmds...))
	out := make([]ExecResult, len(cmds))
	for i, c := range cmds {
		out[i].Cmd = c
		if err, ok := f.FailCmd[c]; ok {
			out[i].Err = err
			continue
		}
		switch c {
		case "system configuration save":
			f.Saves++
			continue
		case "service ntce":
			f.St.NTCE.ServiceEnabled = true
			continue
		case "no ntce stats disable":
			f.St.NTCE.StatsEnabled = true
			continue
		}
		if IsQoSCommand(c) {
			if f.St.QoS == nil {
				f.St.QoS = map[string]int{}
			}
			out[i].Err = ApplyQoSCommand(f.St.QoS, c)
			continue
		}
		if IsShapeCommand(c) {
			if f.St.Shapes == nil {
				f.St.Shapes = map[string]Shape{}
			}
			out[i].Err = ApplyShapeCommand(f.St.Shapes, c)
			continue
		}
		if err := ApplyFilterCommand(&f.St.Filter, c); err != nil {
			out[i].Err = err
		}
	}
	return out, nil
}

// SetProxy implements Router: changes St.Proxies (ProxyErr fails the call) and counts the save.
func (f *Fake) SetProxy(ctx context.Context, name string, p *Proxy) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ProxyErr != nil {
		return f.ProxyErr
	}
	if f.St.Proxies == nil {
		f.St.Proxies = map[string]Proxy{}
	}
	if p == nil {
		delete(f.St.Proxies, name)
	} else {
		f.St.Proxies[name] = *p
	}
	f.Saves++
	return nil
}

// Hosts implements Router.
func (f *Fake) Hosts(ctx context.Context) ([]Host, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Host(nil), f.HostList...), f.StErr
}

// Catalog implements Router.
func (f *Fake) Catalog(ctx context.Context) ([]CatalogItem, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.CatalogCalls++
	if f.CatalogErr != nil {
		return nil, f.CatalogErr
	}
	return append([]CatalogItem(nil), f.Items...), nil
}

// Authenticate implements Router.
func (f *Fake) Authenticate(ctx context.Context, login, password string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.AuthErr != nil {
		return f.AuthErr
	}
	if p, ok := f.Users[login]; !ok || p != password {
		return ErrBadCredentials
	}
	return nil
}

// UserTags implements Router.
func (f *Fake) UserTags(ctx context.Context, login string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.AuthErr != nil {
		return nil, f.AuthErr
	}
	return append([]string(nil), f.Tags[login]...), nil
}

// Clone returns a deep copy.
func (fc FilterConfig) Clone() FilterConfig {
	out := FilterConfig{Profiles: map[string]*Profile{}, Hosts: map[string][]string{}, Interfaces: map[string]string{}}
	for k, p := range fc.Profiles {
		cp := *p
		cp.Applications = append([]string(nil), p.Applications...)
		cp.Groups = append([]string(nil), p.Groups...)
		out.Profiles[k] = &cp
	}
	for k, v := range fc.Hosts {
		out.Hosts[k] = append([]string(nil), v...)
	}
	for k, v := range fc.Interfaces {
		out.Interfaces[k] = v
	}
	return out
}

// ApplyFilterCommand interprets the single-line "ntce filter …" commands used by the service, mirroring
// KeeneticOS behaviour observed in M1 (profiles are created implicitly by their first command). Besides Fake, the
// service uses it to know what the filter holds after the commands of a batch that went through.
func ApplyFilterCommand(fc *FilterConfig, cmd string) error {
	f := fields(cmd)
	neg := len(f) > 0 && f[0] == "no"
	if neg {
		f = f[1:]
	}
	if len(f) < 4 || f[0] != "ntce" || f[1] != "filter" {
		return fmt.Errorf("fake: unsupported command %q", cmd)
	}
	switch f[2] {
	case "profile":
		name := f[3]
		p := fc.Profiles[name]
		if len(f) == 4 {
			if !neg {
				return fmt.Errorf("fake: incomplete command %q", cmd)
			}
			if p == nil {
				return fmt.Errorf("profile %q not found", name)
			}
			delete(fc.Profiles, name)
			for mac := range fc.Hosts {
				unassign(fc, mac, name)
			}
			return nil
		}
		if p == nil {
			if neg {
				return fmt.Errorf("profile %q not found", name)
			}
			p = &Profile{Name: name}
			fc.Profiles[name] = p
		}
		arg := ""
		if len(f) > 5 {
			arg = f[5]
		}
		switch f[4] {
		case "description":
			p.Description = arg
		case "type":
			p.Type = arg
		case "enable":
			p.Enabled = !neg
		case "schedule":
			p.Schedule = arg
		case "application":
			p.Applications = setOp(p.Applications, arg, neg)
		case "group":
			p.Groups = setOp(p.Groups, arg, neg)
		default:
			return fmt.Errorf("fake: unsupported profile command %q", cmd)
		}
		return nil
	case "assign":
		if len(f) < 5 || f[3] != "host" {
			return fmt.Errorf("fake: unsupported assign command %q", cmd)
		}
		mac := strings.ToLower(f[4])
		if neg {
			// "no … assign host MAC" removes all profiles of the host, "… MAC PROFILE" only that one (verified on 5.2)
			if len(f) == 5 {
				delete(fc.Hosts, mac)
			} else {
				unassign(fc, mac, f[5])
			}
			return nil
		}
		if len(f) < 6 {
			return fmt.Errorf("fake: incomplete command %q", cmd)
		}
		if fc.Profiles[f[5]] == nil {
			return fmt.Errorf("profile %q not found", f[5])
		}
		if !fc.HasHostProfile(mac, f[5]) {
			fc.Hosts[mac] = append(fc.Hosts[mac], f[5]) // assign adds a profile (verified on 5.2)
		}
		return nil
	}
	return fmt.Errorf("fake: unsupported command %q", cmd)
}

func unassign(fc *FilterConfig, mac, profile string) {
	var kept []string
	for _, p := range fc.Hosts[mac] {
		if p != profile {
			kept = append(kept, p)
		}
	}
	if len(kept) == 0 {
		delete(fc.Hosts, mac)
	} else {
		fc.Hosts[mac] = kept
	}
}

func setOp(list []string, v string, remove bool) []string {
	out := make([]string, 0, len(list)+1)
	found := false
	for _, x := range list {
		if x == v {
			found = true
			if remove {
				continue
			}
		}
		out = append(out, x)
	}
	if !remove && !found {
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

// Access implements Router.
func (f *Fake) Access() Access {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Acc
}

// SetAccessToken implements Router: records the call; on success access is by token.
func (f *Fake) SetAccessToken(ctx context.Context, token string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.TokenSets = append(f.TokenSets, token)
	if f.TokenErr != nil {
		return f.TokenErr
	}
	f.Acc = Access{Mode: AccessToken, Own: token == ""}
	return nil
}

// RevokeAccessToken implements Router.
func (f *Fake) RevokeAccessToken(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Revoked++
	return f.RevokeErr
}

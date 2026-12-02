package router

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// Proxy is a reverse proxy of the router's web server ("ip http proxy <name>"): KeenDNS publishes it as
// https://<name>.<KeenDNS name>.
//
// Verified on KeeneticOS 5.02: the CLI form is accepted only in the CLI context (a single-line "parse" fails),
// the JSON form of RCI works; "ssl redirect" is added by the router itself.
type Proxy struct {
	Proto    string `json:"proto"`    // upstream protocol: "http"
	Host     string `json:"host"`     // upstream address
	Port     int    `json:"port"`     // upstream port
	NDNS     bool   `json:"ndns"`     // published on the KeenDNS name
	Auth     bool   `json:"auth"`     // the router asks for a Keenetic login (browser window) before passing requests
	Security string `json:"security"` // "public" (reachable from the internet) or "private" (home network only)
}

// ParseProxies reads the "ip http proxy <name>" blocks of running-config.
func ParseProxies(lines []string) map[string]Proxy {
	out := map[string]Proxy{}
	name := ""
	for _, raw := range lines {
		f := fields(strings.TrimSpace(raw))
		if !strings.HasPrefix(raw, " ") {
			name = ""
			if len(f) == 4 && f[0] == "ip" && f[1] == "http" && f[2] == "proxy" {
				name = f[3]
				out[name] = Proxy{}
			}
			continue
		}
		if name == "" || len(f) == 0 {
			continue
		}
		p := out[name]
		switch {
		case f[0] == "upstream" && len(f) == 4:
			p.Proto, p.Host = f[1], f[2]
			p.Port, _ = strconv.Atoi(f[3])
		case f[0] == "domain" && len(f) == 2 && f[1] == "ndns":
			p.NDNS = true
		case f[0] == "auth" && len(f) == 1:
			p.Auth = true
		case f[0] == "security-level" && len(f) == 2:
			p.Security = f[1]
		}
		out[name] = p
	}
	return out
}

// proxyCommand is the RCI JSON command that creates or replaces proxy name (p = nil removes it).
func proxyCommand(name string, p *Proxy) map[string]any {
	node := map[string]any{"name": name}
	if p == nil {
		node["no"] = true
	} else {
		node["upstream"] = map[string]any{"proto": p.Proto, "upstream": p.Host, "port": strconv.Itoa(p.Port)}
		if p.NDNS {
			node["domain"] = map[string]any{"ndns": true}
		}
		if p.Auth {
			node["auth"] = true
		} else {
			node["auth"] = map[string]any{"no": true}
		}
		node["security-level"] = map[string]any{p.Security: true}
	}
	return map[string]any{"ip": map[string]any{"http": map[string]any{"proxy": node}}}
}

// SetProxy implements Router: creates, changes or (p = nil) removes a proxy and saves the configuration.
func (c *RCI) SetProxy(ctx context.Context, name string, p *Proxy) error {
	save := map[string]any{"system": map[string]any{"configuration": map[string]any{"save": true}}}
	ans, err := c.do(ctx, []any{proxyCommand(name, p), save})
	if err != nil {
		return err
	}
	for i, raw := range ans {
		if st := findError(raw); st != nil {
			what := "proxy " + name
			if i == 1 {
				what = "system configuration save"
			}
			return fmt.Errorf("%s: %s: %s", what, st.Ident, st.Message)
		}
	}
	return nil
}

// findError returns the first "error" status anywhere in an RCI answer (statuses are nested per argument).
func findError(raw json.RawMessage) *status {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return nil
	}
	var walk func(any) *status
	walk = func(v any) *status {
		switch t := v.(type) {
		case map[string]any:
			if list, ok := t["status"].([]any); ok {
				for _, e := range list {
					if m, ok := e.(map[string]any); ok && m["status"] == "error" {
						st := &status{Status: "error"}
						st.Ident, _ = m["ident"].(string)
						st.Message, _ = m["message"].(string)
						return st
					}
				}
			}
			for _, e := range t {
				if st := walk(e); st != nil {
					return st
				}
			}
		case []any:
			for _, e := range t {
				if st := walk(e); st != nil {
					return st
				}
			}
		}
		return nil
	}
	return walk(v)
}

// parseKeenDNS returns the router's KeenDNS name ("<name>.<zone>"), "" when none is registered or the
// component is missing (the answer is then an error status).
func parseKeenDNS(raw json.RawMessage) string {
	var a struct {
		Show struct {
			NDNS struct {
				Name   string `json:"name"`
				Domain string `json:"domain"`
			} `json:"ndns"`
		} `json:"show"`
	}
	if json.Unmarshal(raw, &a) != nil || a.Show.NDNS.Name == "" || a.Show.NDNS.Domain == "" {
		return ""
	}
	return a.Show.NDNS.Name + "." + a.Show.NDNS.Domain
}

// statsDisabled reports "ntce stats disable" in running-config, in either form ("ntce stats disable" or a
// " stats disable" line of the "ntce" block, as the QoS lines are written).
func statsDisabled(lines []string) bool {
	in := false
	for _, raw := range lines {
		f := fields(strings.TrimSpace(raw))
		if !strings.HasPrefix(raw, " ") {
			in = len(f) == 1 && f[0] == "ntce"
			if len(f) == 3 && f[0] == "ntce" && f[1] == "stats" && f[2] == "disable" {
				return true
			}
			continue
		}
		if in && len(f) == 2 && f[0] == "stats" && f[1] == "disable" {
			return true
		}
	}
	return false
}

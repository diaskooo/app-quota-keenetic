package router

import (
	"sort"
	"strings"
)

// Profile is an NTCE filter profile as it appears in running-config.
type Profile struct {
	Name         string
	Description  string
	Type         string // "deny" | "permit" | ""
	Enabled      bool
	Schedule     string
	Applications []string // short names, sorted
	Groups       []string // short names, sorted
}

// FilterConfig is the "ntce filter" part of running-config.
type FilterConfig struct {
	Profiles   map[string]*Profile
	Hosts      map[string][]string // MAC -> profiles assigned to the host (a host may have several)
	Interfaces map[string]string   // interface name -> profile
}

// HasHostProfile reports whether the profile is assigned to the host.
func (f FilterConfig) HasHostProfile(mac, profile string) bool {
	for _, p := range f.Hosts[strings.ToLower(mac)] {
		if p == profile {
			return true
		}
	}
	return false
}

// ParseFilter extracts the NTCE filter configuration from running-config lines.
func ParseFilter(lines []string) FilterConfig {
	fc := FilterConfig{Profiles: map[string]*Profile{}, Hosts: map[string][]string{}, Interfaces: map[string]string{}}
	in := false
	for _, raw := range lines {
		if !strings.HasPrefix(raw, " ") {
			in = strings.TrimSpace(raw) == "ntce"
			continue
		}
		if !in {
			continue
		}
		f := fields(strings.TrimSpace(raw))
		if len(f) < 4 || f[0] != "filter" {
			continue
		}
		switch f[1] {
		case "profile":
			p := fc.Profiles[f[2]]
			if p == nil {
				p = &Profile{Name: f[2]}
				fc.Profiles[f[2]] = p
			}
			switch f[3] {
			case "description":
				if len(f) > 4 {
					p.Description = f[4]
				}
			case "type":
				if len(f) > 4 {
					p.Type = f[4]
				}
			case "enable":
				p.Enabled = true
			case "schedule":
				if len(f) > 4 {
					p.Schedule = f[4]
				}
			case "application":
				if len(f) > 4 {
					p.Applications = append(p.Applications, f[4])
				}
			case "group":
				if len(f) > 4 {
					p.Groups = append(p.Groups, f[4])
				}
			}
		case "assign":
			// filter assign host <mac> <profile> | filter assign interface <name> <profile>
			if len(f) >= 5 {
				switch f[2] {
				case "host":
					mac := strings.ToLower(f[3])
					fc.Hosts[mac] = append(fc.Hosts[mac], f[4])
				case "interface":
					fc.Interfaces[f[3]] = f[4]
				}
			}
		}
	}
	for _, p := range fc.Profiles {
		sort.Strings(p.Applications)
		sort.Strings(p.Groups)
	}
	return fc
}

// fields splits a config line on spaces, keeping double-quoted strings (with \" escapes) as one field.
func fields(s string) []string {
	var out []string
	var b strings.Builder
	inQ, esc, have := false, false, false
	for _, r := range s {
		switch {
		case esc:
			b.WriteRune(r)
			esc = false
		case inQ && r == '\\':
			esc = true
		case r == '"':
			inQ = !inQ
			have = true
		case r == ' ' && !inQ:
			if have {
				out = append(out, b.String())
				b.Reset()
				have = false
			}
		default:
			b.WriteRune(r)
			have = true
		}
	}
	if have {
		out = append(out, b.String())
	}
	return out
}

// Quote returns s as a CLI double-quoted string.
func Quote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

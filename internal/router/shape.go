package router

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// Speed limits of a host (KeeneticOS "Traffic shaper" component, CLI since 2.x, "asymmetric" since 3.4):
//
//	ip traffic-shape host <mac> rate <kbit/s> [asymmetric <upload kbit/s>] [schedule <name>]
//	no ip traffic-shape host <mac>
//
// running-config prints the same line. A host has at most one such limit.

// Rate bounds of the shaper, kbit/s.
const (
	MinShapeKbps = 64
	MaxShapeKbps = 100000
)

// Shape is a host speed limit.
type Shape struct {
	Rate     int    `json:"rate"`               // download (to the host), kbit/s
	Upstream int    `json:"upstream,omitempty"` // upload, kbit/s; 0 = same as Rate
	Schedule string `json:"schedule,omitempty"` // the limit is active only within this schedule
}

// Up is the effective upload limit.
func (s Shape) Up() int {
	if s.Upstream > 0 {
		return s.Upstream
	}
	return s.Rate
}

// Normalize writes a symmetric limit without "asymmetric".
func (s Shape) Normalize() Shape {
	if s.Upstream == s.Rate {
		s.Upstream = 0
	}
	return s
}

// Command is the CLI command that sets this limit on the host.
func (s Shape) Command(mac string) string {
	b := "ip traffic-shape host " + strings.ToLower(mac) + " rate " + strconv.Itoa(s.Rate)
	if s.Upstream > 0 && s.Upstream != s.Rate {
		b += " asymmetric " + strconv.Itoa(s.Upstream)
	}
	if s.Schedule != "" {
		b += " schedule " + s.Schedule
	}
	return b
}

// UnshapeCommand removes the host's speed limit.
func UnshapeCommand(mac string) string { return "no ip traffic-shape host " + strings.ToLower(mac) }

// ParseShapes extracts host speed limits (MAC -> limit) from running-config lines.
func ParseShapes(lines []string) map[string]Shape {
	out := map[string]Shape{}
	for _, raw := range lines {
		if strings.HasPrefix(raw, " ") {
			continue
		}
		if mac, s, ok := parseShape(fields(strings.TrimSpace(raw))); ok {
			out[mac] = s
		}
	}
	return out
}

// parseShape reads "ip traffic-shape host <mac> rate <n> [asymmetric <n>] [schedule <name>]".
func parseShape(f []string) (string, Shape, bool) {
	if len(f) < 6 || f[0] != "ip" || f[1] != "traffic-shape" || f[2] != "host" || f[4] != "rate" {
		return "", Shape{}, false
	}
	var s Shape
	var err error
	if s.Rate, err = strconv.Atoi(f[5]); err != nil {
		return "", Shape{}, false
	}
	for i := 6; i+1 < len(f); i += 2 {
		switch f[i] {
		case "asymmetric":
			if s.Upstream, err = strconv.Atoi(f[i+1]); err != nil {
				return "", Shape{}, false
			}
		case "schedule":
			s.Schedule = f[i+1]
		}
	}
	return strings.ToLower(f[3]), s.Normalize(), true
}

// ApplyShapeCommand interprets the "ip traffic-shape host" commands the service issues (for fakes):
// setting replaces the host's limit as a whole, "no" without a MAC removes the limits of all hosts.
func ApplyShapeCommand(shapes map[string]Shape, cmd string) error {
	f := fields(cmd)
	neg := len(f) > 0 && f[0] == "no"
	if neg {
		f = f[1:]
		if len(f) < 3 || f[0] != "ip" || f[1] != "traffic-shape" || f[2] != "host" {
			return fmt.Errorf("fake: unsupported command %q", cmd)
		}
		if len(f) == 3 {
			clear(shapes)
			return nil
		}
		// a host without a limit is not an error on the router either ("No rate limit exists for host", check П1)
		delete(shapes, strings.ToLower(f[3]))
		return nil
	}
	mac, s, ok := parseShape(f)
	if !ok {
		return fmt.Errorf("fake: unsupported command %q", cmd)
	}
	if s.Rate < MinShapeKbps || s.Rate > MaxShapeKbps || (s.Upstream != 0 && (s.Upstream < MinShapeKbps || s.Upstream > MaxShapeKbps)) {
		return fmt.Errorf("rate out of range: %q", cmd)
	}
	shapes[mac] = s
	return nil
}

// IsShapeCommand reports whether cmd is one of the speed-limit commands.
func IsShapeCommand(cmd string) bool {
	return strings.HasPrefix(cmd, "ip traffic-shape ") || strings.HasPrefix(cmd, "no ip traffic-shape ")
}

// CloneShapes returns a copy.
func CloneShapes(m map[string]Shape) map[string]Shape {
	out := make(map[string]Shape, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// SortedMACs returns the keys of a MAC-keyed map in order.
func SortedMACs[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

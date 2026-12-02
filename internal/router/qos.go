package router

import (
	"fmt"
	"strconv"
	"strings"
)

// IntelliQoS priorities of application groupsets (the 7 large groups every NTCE category belongs to, field
// "groupset-short-id" of "show ntce groups"), for the whole network:
//
//	ntce qos category <groupset> priority <1–7>
//
// 1 is served first, 7 last; priorities matter only while the channel is congested, they do not limit speed.
// In running-config the line sits in the "ntce" block (" qos category … priority …"); a groupset at its
// default priority may have no line at all.

// QoSCategory is an IntelliQoS groupset and its factory priority.
type QoSCategory struct {
	ID      string `json:"id"`
	Default int    `json:"default"`
}

// QoSCategories are the groupsets in factory order.
var QoSCategories = []QoSCategory{
	{"calling", 1}, {"gaming", 2}, {"streaming", 3}, {"work", 4}, {"surfing", 5}, {"other", 6}, {"filetransfering", 7},
}

// QoS priority bounds.
const (
	QoSTop    = 1
	QoSBottom = 7
)

// QoSDefault returns the factory priority of a groupset; false for an unknown one.
func QoSDefault(cat string) (int, bool) {
	for _, c := range QoSCategories {
		if c.ID == cat {
			return c.Default, true
		}
	}
	return 0, false
}

// QoSPriority is the priority a groupset has: the configured one or its default.
func QoSPriority(cur map[string]int, cat string) int {
	if p, ok := cur[cat]; ok {
		return p
	}
	p, _ := QoSDefault(cat)
	return p
}

// QoSCommand sets the priority of a groupset.
func QoSCommand(cat string, priority int) string {
	return "ntce qos category " + cat + " priority " + strconv.Itoa(priority)
}

// ParseQoS extracts the configured groupset priorities from running-config lines (both the "ntce" block form
// and a single-line "ntce qos …" form are accepted).
func ParseQoS(lines []string) map[string]int {
	out := map[string]int{}
	in := false
	for _, raw := range lines {
		f := fields(strings.TrimSpace(raw))
		if !strings.HasPrefix(raw, " ") {
			in = len(f) == 1 && f[0] == "ntce"
			if len(f) > 1 && f[0] == "ntce" {
				f = f[1:] // "ntce qos category …"
			} else {
				continue
			}
		} else if !in {
			continue
		}
		if cat, p, ok := parseQoS(f); ok {
			out[cat] = p
		}
	}
	return out
}

// parseQoS reads "qos category <groupset> priority <n>".
func parseQoS(f []string) (string, int, bool) {
	if len(f) != 5 || f[0] != "qos" || f[1] != "category" || f[3] != "priority" {
		return "", 0, false
	}
	p, err := strconv.Atoi(f[4])
	if err != nil {
		return "", 0, false
	}
	return f[2], p, true
}

// IsQoSCommand reports whether cmd sets a groupset priority.
func IsQoSCommand(cmd string) bool { return strings.HasPrefix(cmd, "ntce qos ") }

// ApplyQoSCommand interprets "ntce qos category <groupset> priority <n>" (for fakes).
func ApplyQoSCommand(m map[string]int, cmd string) error {
	f := fields(cmd)
	if len(f) < 1 || f[0] != "ntce" {
		return fmt.Errorf("fake: unsupported command %q", cmd)
	}
	cat, p, ok := parseQoS(f[1:])
	if !ok {
		return fmt.Errorf("fake: unsupported command %q", cmd)
	}
	if _, known := QoSDefault(cat); !known || p < QoSTop || p > QoSBottom {
		return fmt.Errorf("invalid qos command %q", cmd)
	}
	m[cat] = p
	return nil
}

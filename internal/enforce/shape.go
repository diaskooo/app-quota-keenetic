package enforce

import (
	"strings"

	"github.com/diaskooo/app-quota-keenetic/internal/router"
	"github.com/diaskooo/app-quota-keenetic/internal/store"
)

// PlanShapes returns the commands that give every host in want its speed limit and put back the host's own
// limit everywhere appquota no longer needs one, and the leases to hold once the commands succeed.
//
// A host has a single speed limit, so appquota owns one only through a lease (store.ShapeLease) recorded
// before the command: the lease keeps the host's own limit (Orig) to put back.
//   - The host's own limit wins when it is at least as strict (no lease is taken); otherwise appquota sets the
//     stricter value in each direction. An own limit with a schedule counts as well (the owner's decision: a
//     throttled device never gets more than its own limit allows): appquota holds the stricter values all day
//     while the rule is in force, without the schedule, and puts the scheduled limit back afterwards.
//   - If the router no longer holds what appquota set (the owner changed or removed the limit meanwhile),
//     the router's current value becomes the new Orig: the owner's edit is what gets put back later. A pending
//     lease (commands sent, success not confirmed) keeps its Orig: the difference is appquota's own failed change.
func PlanShapes(cur map[string]router.Shape, want map[string]router.Shape, leases map[string]store.ShapeLease) ([]string, map[string]store.ShapeLease) {
	next := map[string]store.ShapeLease{}
	macs := map[string]bool{}
	for mac := range want {
		macs[strings.ToLower(mac)] = true
	}
	for mac := range leases {
		macs[mac] = true
	}
	var cmds []string
	for _, mac := range router.SortedMACs(macs) {
		c, has := cur[mac]
		lease, owned := leases[mac]
		var orig *router.Shape
		if owned && (lease.Pending || has && c == lease.Set) {
			orig = lease.Orig
		} else {
			owned = false // never set, or changed by the owner since
			if has {
				cc := c
				orig = &cc
			}
		}
		w, wanted := want[mac]
		target := w.Normalize()
		if wanted {
			target = stricter(target, orig)
			wanted = orig == nil || target != *orig
		}
		if !wanted {
			if owned {
				cmds = append(cmds, put(mac, c, has, orig)...)
			}
			continue
		}
		cmds = append(cmds, put(mac, c, has, &target)...)
		next[mac] = store.ShapeLease{Set: target, Orig: orig}
	}
	return cmds, next
}

// stricter is the want limit, lowered in each direction to the host's own limit when that is stricter
// (a scheduled own limit too). The result has no schedule.
func stricter(w router.Shape, own *router.Shape) router.Shape {
	if own == nil {
		return w
	}
	return router.Shape{Rate: min(w.Rate, own.Rate), Upstream: min(w.Up(), own.Up())}.Normalize()
}

// put makes the host hold s (nil = no limit) when it holds c (has = it holds any). Setting a limit replaces the
// old one, "asymmetric" included (check П1), so one command is enough: a moment without any limit between "no"
// and the new value would let the device run free if the second command failed. Only when a schedule is
// involved the old limit is removed first (whether setting drops a schedule was not checked).
func put(mac string, c router.Shape, has bool, s *router.Shape) []string {
	switch {
	case s == nil && !has:
		return nil
	case s == nil:
		return []string{router.UnshapeCommand(mac)}
	case has && c == *s:
		return nil
	case has && (c.Schedule != "" || s.Schedule != ""):
		return []string{router.UnshapeCommand(mac), s.Command(mac)}
	default:
		return []string{s.Command(mac)}
	}
}

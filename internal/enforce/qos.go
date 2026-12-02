package enforce

import (
	"maps"
	"slices"

	"github.com/diaskooo/app-quota-keenetic/internal/router"
	"github.com/diaskooo/app-quota-keenetic/internal/store"
)

// PlanQoS returns the commands that give the groupsets in want their IntelliQoS priorities, or put back the
// owner's order when nothing is wanted any more, and the lease to hold once the commands succeed (nil = none).
// cur holds the configured priorities.
//
// The priorities are a permutation and setting one swaps two groupsets, so appquota owns the whole order:
// each wanted groupset is moved to its place and the others keep their relative order (moving streaming to 7
// lifts work, surfing, other and filetransfering by one instead of swapping filetransfering up to 3).
// Ownership works as in PlanShapes: if the router no longer holds appquota's order and the lease is not
// pending, the owner changed it meanwhile. The owner's edit is kept, and the groupsets appquota placed that the
// owner did not move go back to their original places: that order is what gets put back later.
func PlanQoS(cur map[string]int, want map[string]int, lease *store.QoSLease) ([]string, *store.QoSLease) {
	c := router.QoSOrder(cur)
	orig := c
	valid := lease != nil && validOrder(lease.Orig) && validOrder(lease.Set)
	owned := valid && (lease.Pending || slices.Equal(c, lease.Set))
	switch {
	case owned:
		orig = lease.Orig
	case valid:
		orig = ownerEdit(c, lease)
	}
	target := placeQoS(orig, want)
	if slices.Equal(target, orig) {
		return reorder(c, orig), nil // nothing wanted: put back (orig differs from c only under a lease)
	}
	placed := slices.Sorted(maps.Keys(want))
	return reorder(c, target), &store.QoSLease{Set: target, Orig: slices.Clone(orig), Placed: placed}
}

// ownerEdit is the owner's order after they changed appquota's order c: groupsets appquota placed and the owner
// left where appquota put them go back to their places in the original order; the rest is the owner's.
func ownerEdit(c []string, lease *store.QoSLease) []string {
	var back []string
	for _, g := range lease.Placed {
		if i := slices.Index(c, g); i >= 0 && i == slices.Index(lease.Set, g) {
			back = append(back, g)
		}
	}
	if len(back) == 0 {
		return c
	}
	pos := map[string]int{}
	for _, g := range back {
		pos[g] = slices.Index(lease.Orig, g) + 1
	}
	return placeQoS(c, pos)
}

// placeQoS moves each wanted groupset to its priority, the others keep their order. All wanted groupsets are
// taken out first and put in from the top, so each lands on its priority whatever was moved before it; two of
// the same priority take adjacent places (the one higher in the order first).
func placeQoS(order []string, want map[string]int) []string {
	var cats []string
	rest := make([]string, 0, len(order))
	for _, g := range order {
		if _, ok := want[g]; ok {
			cats = append(cats, g)
		} else {
			rest = append(rest, g)
		}
	}
	slices.SortStableFunc(cats, func(a, b string) int { return want[a] - want[b] })
	out := rest
	for _, g := range cats {
		p := min(max(want[g], router.QoSTop), len(out)+1) - 1
		out = slices.Insert(out, p, g)
	}
	return out
}

// reorder returns the commands turning order cur into target on the router: position by position from the top,
// "category X priority p" swaps X with the groupset at p (at most 6 commands).
func reorder(cur, target []string) []string {
	sim := slices.Clone(cur)
	var cmds []string
	for p := range target {
		if sim[p] == target[p] {
			continue
		}
		j := slices.Index(sim, target[p])
		cmds = append(cmds, router.QoSCommand(target[p], p+1))
		sim[p], sim[j] = sim[j], sim[p]
	}
	return cmds
}

// validOrder reports whether o is an order of all the groupsets (a lease read from disk could be anything).
func validOrder(o []string) bool {
	if len(o) != len(router.QoSCategories) {
		return false
	}
	for _, c := range router.QoSCategories {
		if !slices.Contains(o, c.ID) {
			return false
		}
	}
	return true
}

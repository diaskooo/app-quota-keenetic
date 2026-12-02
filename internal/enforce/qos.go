package enforce

import (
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
// pending, the owner changed it meanwhile, and that order is what gets put back.
func PlanQoS(cur map[string]int, want map[string]int, lease *store.QoSLease) ([]string, *store.QoSLease) {
	c := router.QoSOrder(cur)
	orig := c
	owned := lease != nil && validOrder(lease.Orig) && (lease.Pending || slices.Equal(c, lease.Set))
	if owned {
		orig = lease.Orig
	}
	target := placeQoS(orig, want)
	if slices.Equal(target, orig) {
		if owned {
			return reorder(c, orig), nil
		}
		return nil, nil
	}
	return reorder(c, target), &store.QoSLease{Set: target, Orig: slices.Clone(orig)}
}

// placeQoS moves each wanted groupset to its priority, the others keep their order. Wants are placed from the
// highest priority down, so two wants of the same priority are resolved the same way every time.
func placeQoS(order []string, want map[string]int) []string {
	out := slices.Clone(order)
	cats := make([]string, 0, len(want))
	for cat := range want {
		if slices.Contains(out, cat) {
			cats = append(cats, cat)
		}
	}
	slices.SortFunc(cats, func(a, b string) int {
		if want[a] != want[b] {
			return want[a] - want[b]
		}
		return slices.Index(order, a) - slices.Index(order, b)
	})
	for _, cat := range cats {
		p := min(max(want[cat], router.QoSTop), len(out)) - 1
		i := slices.Index(out, cat)
		out = slices.Insert(slices.Delete(out, i, i+1), p, cat)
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

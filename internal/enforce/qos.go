package enforce

import (
	"github.com/diaskooo/app-quota-keenetic/internal/router"
	"github.com/diaskooo/app-quota-keenetic/internal/store"
)

// PlanQoS returns the commands that give every groupset in want its IntelliQoS priority and put back the
// owner's priority everywhere appquota no longer needs one, and the leases to hold once the commands succeed.
// cur holds the configured priorities (a groupset without one has its default).
//
// Ownership works as in PlanShapes: a lease records the owner's priority before appquota's command; if the
// router no longer holds appquota's value and the lease is not pending, the owner changed it meanwhile and
// that value is what gets put back. Nothing is taken when the owner's priority already is the wanted one.
func PlanQoS(cur map[string]int, want map[string]int, leases map[string]store.QoSLease) ([]string, map[string]store.QoSLease) {
	next := map[string]store.QoSLease{}
	var cmds []string
	for _, cat := range router.QoSCategories {
		c := router.QoSPriority(cur, cat.ID)
		lease, owned := leases[cat.ID]
		orig := c
		if owned && (lease.Pending || c == lease.Set) {
			orig = lease.Orig
		} else {
			owned = false
		}
		w, wanted := want[cat.ID]
		if !wanted || w == orig {
			if owned && c != orig {
				cmds = append(cmds, router.QoSCommand(cat.ID, orig))
			}
			continue
		}
		if c != w {
			cmds = append(cmds, router.QoSCommand(cat.ID, w))
		}
		next[cat.ID] = store.QoSLease{Set: w, Orig: orig}
	}
	return cmds, next
}

package enforce

import (
	"sort"
	"strings"

	"github.com/diaskooo/app-quota-keenetic/internal/router"
)

// Prefix marks profiles managed by appquota.
const Prefix = "aq_"

// Description is set on every managed profile.
const Description = "appquota: managed"

// ProfileName is the managed profile of a host.
func ProfileName(mac string) string {
	return Prefix + strings.ReplaceAll(strings.ToLower(mac), ":", "")
}

// Want is what a host must have blocked because of quotas (short names).
type Want struct {
	Apps   []string
	Groups []string
}

func (w Want) empty() bool { return len(w.Apps) == 0 && len(w.Groups) == 0 }

// Plan returns the commands that make the router hold, for every host with a non-empty Want, a managed profile
// aq_<mac> with exactly those targets, assigned to the host in addition to its own profiles; every other managed
// profile (nothing to block, host no longer managed, leftovers) is unassigned and removed.
//
// KeeneticOS keeps several filter profiles per host ("assign host" adds, "no assign host MAC PROFILE" removes
// one), so the host's original assignments are never touched and uninstall is just Plan(fc, nil).
func Plan(fc router.FilterConfig, desired map[string]Want) []string {
	var cmds []string
	keep := map[string]bool{}
	macs := make([]string, 0, len(desired))
	for mac := range desired {
		macs = append(macs, mac)
	}
	sort.Strings(macs)
	for _, mac := range macs {
		want := desired[mac]
		if want.empty() {
			continue
		}
		mac = strings.ToLower(mac)
		name := ProfileName(mac)
		keep[name] = true
		cmds = append(cmds, converge(fc, mac, name, set(want.Apps), set(want.Groups))...)
	}

	var stale []string
	for name := range fc.Profiles {
		if strings.HasPrefix(name, Prefix) && !keep[name] {
			stale = append(stale, name)
		}
	}
	// assignments of managed profiles that no longer exist in the profile list, too
	for _, profiles := range fc.Hosts {
		for _, p := range profiles {
			if strings.HasPrefix(p, Prefix) && !keep[p] && fc.Profiles[p] == nil {
				stale = append(stale, p)
			}
		}
	}
	sort.Strings(stale)
	seen := map[string]bool{}
	for _, name := range stale {
		if seen[name] {
			continue
		}
		seen[name] = true
		cmds = append(cmds, cleanup(fc, name)...)
	}
	return cmds
}

// Blocks reports whether fc blocks everything in w for the host through its managed profile: an enabled deny
// profile aq_<mac> holding w's applications and groups, assigned to the host.
func Blocks(fc router.FilterConfig, mac string, w Want) bool {
	mac = strings.ToLower(mac)
	name := ProfileName(mac)
	p := fc.Profiles[name]
	if p == nil || !p.Enabled || p.Type != "deny" || !fc.HasHostProfile(mac, name) {
		return false
	}
	return holds(p.Applications, w.Apps) && holds(p.Groups, w.Groups)
}

func holds(have, want []string) bool {
	h := set(have)
	for _, x := range want {
		if !h[x] {
			return false
		}
	}
	return true
}

// converge makes the managed profile hold exactly apps/groups and assigns it to the host.
func converge(fc router.FilterConfig, mac, name string, apps, groups map[string]bool) []string {
	var cmds []string
	p := "ntce filter profile " + name
	cur := fc.Profiles[name]
	if cur == nil {
		cur = &router.Profile{}
	}
	if cur.Description != Description {
		cmds = append(cmds, p+" description "+router.Quote(Description))
	}
	if cur.Type != "deny" {
		cmds = append(cmds, p+" type deny")
	}
	cmds = append(cmds, diff(p+" application ", "no "+p+" application ", cur.Applications, apps)...)
	cmds = append(cmds, diff(p+" group ", "no "+p+" group ", cur.Groups, groups)...)
	if !cur.Enabled {
		cmds = append(cmds, p+" enable")
	}
	if !fc.HasHostProfile(mac, name) {
		cmds = append(cmds, "ntce filter assign host "+mac+" "+name)
	}
	return cmds
}

// cleanup unassigns a managed profile from every host and deletes it.
func cleanup(fc router.FilterConfig, name string) []string {
	var cmds []string
	var macs []string
	for mac := range fc.Hosts {
		if fc.HasHostProfile(mac, name) {
			macs = append(macs, mac)
		}
	}
	sort.Strings(macs)
	for _, mac := range macs {
		cmds = append(cmds, "no ntce filter assign host "+mac+" "+name)
	}
	if fc.Profiles[name] != nil {
		cmds = append(cmds, "no ntce filter profile "+name)
	}
	return cmds
}

func set(xs []string) map[string]bool {
	m := make(map[string]bool, len(xs))
	for _, x := range xs {
		m[x] = true
	}
	return m
}

// diff emits add commands for wanted-but-missing and remove commands for present-but-unwanted, sorted.
func diff(addPrefix, delPrefix string, have []string, want map[string]bool) []string {
	h := set(have)
	var add, del []string
	for w := range want {
		if !h[w] {
			add = append(add, addPrefix+w)
		}
	}
	for x := range h {
		if !want[x] {
			del = append(del, delPrefix+x)
		}
	}
	sort.Strings(add)
	sort.Strings(del)
	return append(add, del...)
}

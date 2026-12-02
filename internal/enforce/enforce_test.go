package enforce

import (
	"reflect"
	"strings"
	"testing"

	"github.com/diaskooo/app-quota-keenetic/internal/router"
)

const (
	tablet = "02:00:00:00:0a:01"
	phone  = "02:00:00:00:0a:e1"
)

// home is the real starting point: TikTok profile on the Home segment and on the tablet directly.
func home() router.FilterConfig {
	return router.FilterConfig{
		Profiles: map[string]*router.Profile{
			"ntce-profile0": {Name: "ntce-profile0", Description: "tiktok", Type: "deny", Enabled: true, Applications: []string{"tikkie", "tiktok", "tiktok-tv"}},
		},
		Hosts:      map[string][]string{tablet: {"ntce-profile0"}},
		Interfaces: map[string]string{"Home": "ntce-profile0"},
	}
}

// apply runs commands against a copy of fc like the router would, failing on any error.
func apply(t *testing.T, fc router.FilterConfig, cmds []string) router.FilterConfig {
	t.Helper()
	out := fc.Clone()
	for _, c := range cmds {
		if err := router.ApplyFilterCommand(&out, c); err != nil {
			t.Fatalf("command %q: %v", c, err)
		}
	}
	return out
}

func managed(fc router.FilterConfig) []string {
	var out []string
	for name := range fc.Profiles {
		if strings.HasPrefix(name, Prefix) {
			out = append(out, name)
		}
	}
	return out
}

// untouched asserts the user's own configuration is exactly as in home().
func untouched(t *testing.T, fc router.FilterConfig) {
	t.Helper()
	want := home()
	if !reflect.DeepEqual(fc.Profiles["ntce-profile0"], want.Profiles["ntce-profile0"]) {
		t.Errorf("ntce-profile0 changed: %+v", fc.Profiles["ntce-profile0"])
	}
	if !fc.HasHostProfile(tablet, "ntce-profile0") {
		t.Error("tablet lost its own profile")
	}
	if fc.Interfaces["Home"] != "ntce-profile0" {
		t.Error("segment assignment changed")
	}
}

func TestBlockAddsSecondProfileAndIsIdempotent(t *testing.T) {
	fc := home()
	desired := map[string]Want{tablet: {Apps: []string{"youtube", "youtube-kids"}}}
	cmds := Plan(fc, desired)
	for _, c := range cmds {
		if strings.Contains(c, "ntce-profile0") {
			t.Errorf("command touches the user's profile: %q", c)
		}
	}
	after := apply(t, fc, cmds)
	p := after.Profiles["aq_020000000a01"]
	if p == nil || !reflect.DeepEqual(p.Applications, []string{"youtube", "youtube-kids"}) || p.Type != "deny" || !p.Enabled || p.Description != Description {
		t.Fatalf("managed profile = %+v", p)
	}
	if !reflect.DeepEqual(after.Hosts[tablet], []string{"ntce-profile0", "aq_020000000a01"}) {
		t.Errorf("tablet profiles = %v", after.Hosts[tablet])
	}
	if last := cmds[len(cmds)-1]; !strings.HasPrefix(last, "ntce filter assign host") {
		t.Errorf("last command = %q, want the assignment after the profile is complete", last)
	}
	if again := Plan(after, desired); len(again) != 0 {
		t.Errorf("not idempotent, second plan: %v", again)
	}
	untouched(t, after)
}

func TestChangingTargetsEditsProfileInPlace(t *testing.T) {
	fc := apply(t, home(), Plan(home(), map[string]Want{tablet: {Apps: []string{"youtube"}}}))
	cmds := Plan(fc, map[string]Want{tablet: {Apps: []string{"tiktok-lite"}, Groups: []string{"streaming"}}})
	want := []string{
		"ntce filter profile aq_020000000a01 application tiktok-lite",
		"no ntce filter profile aq_020000000a01 application youtube",
		"ntce filter profile aq_020000000a01 group streaming",
	}
	if !reflect.DeepEqual(cmds, want) {
		t.Errorf("cmds = %q", cmds)
	}
}

func TestUnblockRemovesManagedProfileOnly(t *testing.T) {
	blocked := apply(t, home(), Plan(home(), map[string]Want{tablet: {Apps: []string{"youtube"}}, phone: {Apps: []string{"youtube"}}}))
	if !blocked.HasHostProfile(phone, "aq_020000000ae1") {
		t.Fatal("precondition: phone blocked")
	}
	cmds := Plan(blocked, map[string]Want{tablet: {}, phone: {}})
	want := []string{
		"no ntce filter assign host 02:00:00:00:0a:01 aq_020000000a01",
		"no ntce filter profile aq_020000000a01",
		"no ntce filter assign host 02:00:00:00:0a:e1 aq_020000000ae1",
		"no ntce filter profile aq_020000000ae1",
	}
	if !reflect.DeepEqual(cmds, want) {
		t.Errorf("cmds = %q", cmds)
	}
	after := apply(t, blocked, cmds)
	if len(managed(after)) != 0 {
		t.Errorf("managed profiles left: %v", managed(after))
	}
	if _, ok := after.Hosts[phone]; ok {
		t.Error("phone keeps an assignment")
	}
	untouched(t, after)
}

func TestUninstallRemovesEveryManagedProfile(t *testing.T) {
	blocked := apply(t, home(), Plan(home(), map[string]Want{tablet: {Apps: []string{"youtube"}}, phone: {Groups: []string{"streaming"}}}))
	// a leftover from an older install, not assigned to anyone, and a dangling assignment
	blocked.Profiles["aq_dead"] = &router.Profile{Name: "aq_dead", Type: "deny"}
	blocked.Hosts["02:00:00:00:00:66"] = []string{"aq_ghost"}

	cmds := Plan(blocked, nil)
	after := blocked.Clone()
	for _, c := range cmds {
		if err := router.ApplyFilterCommand(&after, c); err != nil && !strings.Contains(c, "aq_ghost") {
			t.Fatalf("%q: %v", c, err)
		}
	}
	if len(managed(after)) != 0 || after.HasHostProfile("02:00:00:00:00:66", "aq_ghost") {
		t.Errorf("left: profiles=%v hosts=%v", managed(after), after.Hosts)
	}
	untouched(t, after)
	if again := Plan(after, nil); len(again) != 0 {
		t.Errorf("uninstall not idempotent: %v", again)
	}
}

func TestEmptyWantCreatesNothing(t *testing.T) {
	if cmds := Plan(home(), map[string]Want{tablet: {}, phone: {}}); len(cmds) != 0 {
		t.Errorf("nothing to block: commands %v (no empty profiles)", cmds)
	}
}

func TestProfileName(t *testing.T) {
	if got := ProfileName("02:00:00:00:0A:01"); got != "aq_020000000a01" {
		t.Errorf("ProfileName = %q", got)
	}
}

func TestBlocks(t *testing.T) {
	want := Want{Apps: []string{"youtube"}, Groups: []string{"games"}}
	full := apply(t, home(), Plan(home(), map[string]Want{tablet: want}))
	tests := []struct {
		name string
		fc   router.FilterConfig
		mac  string
		w    Want
		want bool
	}{
		{"profile holds everything", full, tablet, want, true},
		{"upper-case MAC", full, strings.ToUpper(tablet), want, true},
		{"part of the targets", full, tablet, Want{Apps: []string{"youtube"}}, true},
		{"a target missing", full, tablet, Want{Apps: []string{"youtube", "tiktok"}}, false},
		{"another host", full, phone, Want{Apps: []string{"youtube"}}, false},
		{"own profile only", home(), tablet, Want{Apps: []string{"tiktok"}}, false},
		{"not assigned", apply(t, full, []string{"no ntce filter assign host " + tablet + " " + ProfileName(tablet)}), tablet, want, false},
		{"disabled", apply(t, full, []string{"no ntce filter profile " + ProfileName(tablet) + " enable"}), tablet, want, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Blocks(tt.fc, tt.mac, tt.w); got != tt.want {
				t.Errorf("Blocks = %v, want %v", got, tt.want)
			}
		})
	}
}

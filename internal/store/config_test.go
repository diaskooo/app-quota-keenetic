package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/diaskooo/app-quota-keenetic/internal/router"
)

const validConfig = `{
  "version": 1,
  "enabled": true,
  "ntce_autorecover": true,
  "groups": [{"id": "kids", "name": "Дети", "hosts": ["02:00:00:00:0A:01"]}],
  "rules": [{
    "id": "youtube", "name": "YouTube", "enabled": true, "group": "kids",
    "targets": [
      {"kind": "application", "id": 28, "short": "youtube"},
      {"kind": "application", "id": 2087, "short": "youtube-kids"}
    ],
    "limit_min": {"weekday": 120, "weekend": 120},
    "windows": [{"days": ["mon","tue","wed","thu","fri","sat","sun"], "from": "07:00", "to": "22:00"}]
  }]
}`

func TestParseConfigValidAppliesDefaults(t *testing.T) {
	c, err := ParseConfig([]byte(validConfig))
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	if c.PollIntervalSec != DefaultPollIntervalSec || c.ThresholdBytes != DefaultThresholdBytes || c.Listen != DefaultListen {
		t.Errorf("defaults not applied: %+v", c)
	}
	if got := c.Groups[0].Hosts[0]; got != "02:00:00:00:0a:01" {
		t.Errorf("MAC not normalized: %q", got)
	}
	if got := c.Threshold(c.Rules[0]); got != DefaultThresholdBytes {
		t.Errorf("Threshold = %d, want default", got)
	}
	c.Rules[0].ThresholdBytes = 4096
	if got := c.Threshold(c.Rules[0]); got != 4096 {
		t.Errorf("Threshold = %d, want rule override 4096", got)
	}
}

// A hand-edited config may leave the lists out; the page reads them as arrays.
func TestParseConfigMissingListsAreEmpty(t *testing.T) {
	for _, raw := range []string{
		`{"version": 1, "enabled": true}`,
		`{"version": 1, "enabled": true, "groups": null, "rules": null}`,
		`{"version": 1, "enabled": true, "groups": [{"id": "kids", "name": "Дети"}]}`,
	} {
		c, err := ParseConfig([]byte(raw))
		if err != nil {
			t.Fatalf("ParseConfig(%s): %v", raw, err)
		}
		out, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		for _, frag := range []string{`"groups":null`, `"rules":null`, `"hosts":null`} {
			if strings.Contains(string(out), frag) {
				t.Errorf("ParseConfig(%s) serves %s: %s", raw, frag, out)
			}
		}
	}
}

func TestParseConfigRejects(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(string) string
		wantErr string
	}{
		{"unknown mode", func(s string) string { return strings.Replace(s, `"version": 1`, `"version": 1, "mode": "block"`, 1) }, "mode"},
		{"unknown field", func(s string) string { return strings.Replace(s, `"version": 1`, `"version": 1, "bogus": 1`, 1) }, "unknown field"},
		{"missing group", func(s string) string { return strings.Replace(s, `"group": "kids"`, `"group": "nope"`, 1) }, `группа "nope" не существует`},
		{"negative limit", func(s string) string { return strings.Replace(s, `"weekday": 120`, `"weekday": -1`, 1) }, "limit_min.weekday"},
		{"limit over a day", func(s string) string { return strings.Replace(s, `"weekend": 120`, `"weekend": 1441`, 1) }, "limit_min.weekend"},
		{"bad window time", func(s string) string { return strings.Replace(s, `"from": "07:00"`, `"from": "7:00"`, 1) }, "from должно быть HH:MM"},
		{"empty window", func(s string) string { return strings.Replace(s, `"to": "22:00"`, `"to": "07:00"`, 1) }, "пустое окно"},
		{"bad day", func(s string) string { return strings.Replace(s, `"mon",`, `"monday",`, 1) }, `неизвестный день "monday"`},
		{"bad mac", func(s string) string { return strings.Replace(s, `02:00:00:00:0A:01`, `02-00-00-00-0a-01`, 1) }, "некорректный MAC"},
		{"no targets", func(s string) string {
			i := strings.Index(s, `"targets": [`)
			j := strings.Index(s, `],`+"\n"+`    "limit_min"`)
			return s[:i] + `"targets": [` + s[j:]
		}, "нет ни одного приложения"},
		{"duplicate target", func(s string) string {
			return strings.Replace(s, `"id": 2087, "short": "youtube-kids"`, `"id": 28, "short": "youtube"`, 1)
		}, "повторяется"},
		{"target name unusable in CLI", func(s string) string {
			return strings.Replace(s, `"short": "youtube-kids"`, `"short": "Keenetic Cloud"`, 1)
		}, "нельзя использовать в профиле"},
		{"application inside a chosen category", func(s string) string {
			return strings.Replace(s, `{"kind": "application", "id": 2087, "short": "youtube-kids"}`,
				`{"kind": "application", "id": 2087, "short": "youtube-kids", "group": 2056}, {"kind": "group", "id": 2056, "short": "streaming"}`, 1)
		}, `приложение "youtube-kids" уже входит в выбранную категорию "streaming"`},
		{"group field on a category", func(s string) string {
			return strings.Replace(s, `{"kind": "application", "id": 2087, "short": "youtube-kids"}`,
				`{"kind": "group", "id": 2056, "short": "streaming", "group": 2056}`, 1)
		}, "не может быть поля group"},
		{"limit_mb over 1 TiB", func(s string) string {
			return strings.Replace(s, `"limit_min": {"weekday": 120, "weekend": 120}`, `"limit_mb": {"weekday": 2048, "weekend": 1048577}`, 1)
		}, "limit_mb.weekend должно быть от 0 до 1048576"},
		{"unknown action", func(s string) string {
			return strings.Replace(s, `"group": "kids",`, `"group": "kids", "action": "slow",`, 1)
		}, `неизвестное действие "slow"`},
		{"throttle without speed", func(s string) string {
			return strings.Replace(s, `"group": "kids",`, `"group": "kids", "action": "throttle",`, 1)
		}, "нужна скорость throttle_kbps"},
		{"throttle too slow", func(s string) string {
			return strings.Replace(s, `"group": "kids",`, `"group": "kids", "action": "throttle", "throttle_kbps": {"down": 32},`, 1)
		}, "throttle_kbps.down должно быть от 64 до 100000"},
		{"throttle upload too fast", func(s string) string {
			return strings.Replace(s, `"group": "kids",`, `"group": "kids", "action": "throttle", "throttle_kbps": {"down": 1024, "up": 200000},`, 1)
		}, "throttle_kbps.up должно быть 0"},
		{"speed on a blocking rule", func(s string) string {
			return strings.Replace(s, `"group": "kids",`, `"group": "kids", "throttle_kbps": {"down": 1024},`, 1)
		}, `throttle_kbps задаётся только для action "throttle"`},
		{"qos unknown group", func(s string) string {
			return withQoS(s, `{"category": "video", "priority": 7, "enabled": true, "windows": [`+workHours+`]}`)
		},
			`неизвестная группа приложений "video"`},
		{"qos priority out of range", func(s string) string {
			return withQoS(s, `{"category": "streaming", "priority": 8, "enabled": true, "windows": [`+workHours+`]}`)
		},
			"priority должно быть от 1 до 7"},
		{"qos without windows", func(s string) string {
			return withQoS(s, `{"category": "streaming", "priority": 7, "enabled": true, "windows": []}`)
		},
			"не заданы интервалы времени"},
		{"qos bad window", func(s string) string {
			return withQoS(s, `{"category": "streaming", "priority": 7, "enabled": true, "windows": [{"days": ["mon"], "from": "9:00", "to": "18:00"}]}`)
		}, "qos[0] (streaming) windows[0]: from должно быть HH:MM"},
		{"qos group twice", func(s string) string {
			e := `{"category": "streaming", "priority": 7, "enabled": true, "windows": [` + workHours + `]}`
			return withQoS(s, e+", "+e)
		}, "группа повторяется"},
		{"bad target kind", func(s string) string {
			return strings.Replace(s, `"kind": "application", "id": 28`, `"kind": "app", "id": 28`, 1)
		}, `неизвестный тип цели "app"`},
		{"poll too fast", func(s string) string {
			return strings.Replace(s, `"version": 1`, `"version": 1, "poll_interval_sec": 5`, 1)
		}, "poll_interval_sec"},
		{"listen not loopback", func(s string) string {
			return strings.Replace(s, `"version": 1`, `"version": 1, "listen": "0.0.0.0:8091"`, 1)
		}, "только 127.0.0.1"},
		{"lan_listen on all interfaces", func(s string) string {
			return strings.Replace(s, `"version": 1`, `"version": 1, "lan_listen": "0.0.0.0:8091"`, 1)
		}, "lan_listen: нужен частный IPv4"},
		{"lan_listen public address", func(s string) string {
			return strings.Replace(s, `"version": 1`, `"version": 1, "lan_listen": "203.0.113.5:8091"`, 1)
		}, "lan_listen: нужен частный IPv4"},
		{"lan_listen without port", func(s string) string {
			return strings.Replace(s, `"version": 1`, `"version": 1, "lan_listen": "192.168.1.1"`, 1)
		}, "lan_listen: ожидается \"auto\", \"off\" или адрес"},
		{"lan_listen host name", func(s string) string {
			return strings.Replace(s, `"version": 1`, `"version": 1, "lan_listen": "my.router:8091"`, 1)
		}, "lan_listen: ожидается \"auto\", \"off\" или адрес"},
		{"tiny rule threshold", func(s string) string {
			return strings.Replace(s, `"group": "kids",`, `"group": "kids", "threshold_bytes": 10,`, 1)
		}, "threshold_bytes минимум"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParseConfig([]byte(tt.mutate(validConfig)))
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("err = %v, want containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestParseConfigAllowsApplicationOfAnotherCategory(t *testing.T) {
	cfg := strings.Replace(validConfig, `{"kind": "application", "id": 2087, "short": "youtube-kids"}`,
		`{"kind": "application", "id": 2087, "short": "youtube-kids", "group": 2056}, {"kind": "group", "id": 2050, "short": "gaming"}`, 1)
	c, err := ParseConfig([]byte(cfg))
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	if got := c.Rules[0].Targets[1].Group; got != 2056 {
		t.Errorf("target group = %d, want 2056 kept", got)
	}
}

func TestParseConfigTrafficLimitWithoutTimeLimit(t *testing.T) {
	cfg := strings.Replace(validConfig, `"limit_min": {"weekday": 120, "weekend": 120}`, `"limit_mb": {"weekday": 2048, "weekend": 4096}`, 1)
	c, err := ParseConfig([]byte(cfg))
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	if r := c.Rules[0]; r.LimitMin != nil || r.LimitMB == nil || *r.LimitMB != (Limits{Weekday: 2048, Weekend: 4096}) {
		t.Errorf("limits: min %v, mb %v", r.LimitMin, r.LimitMB)
	}
}

func TestParseConfigLANListen(t *testing.T) {
	c, err := ParseConfig([]byte(validConfig))
	if err != nil || c.LANListen != LANAuto {
		t.Fatalf("default lan_listen = %q (%v), want %q", c.LANListen, err, LANAuto)
	}
	for _, addr := range []string{"192.168.1.1:8091", "10.0.0.1:80", "172.16.5.1:8091", LANAuto, LANOff} {
		raw := strings.Replace(validConfig, `"version": 1`, `"version": 1, "lan_listen": "`+addr+`"`, 1)
		c, err := ParseConfig([]byte(raw))
		if err != nil {
			t.Fatalf("%s: %v", addr, err)
		}
		if c.LANListen != addr || c.Listen != DefaultListen {
			t.Errorf("%s: lan_listen = %q, listen = %q", addr, c.LANListen, c.Listen)
		}
	}
}

func TestValidateReportsAllErrors(t *testing.T) {
	c, err := ParseConfig([]byte(validConfig))
	if err != nil {
		t.Fatal(err)
	}
	c.Rules[0].Group = "nope"
	c.Rules[0].LimitMin.Weekday = -5
	err = c.Validate()
	if err == nil || !strings.Contains(err.Error(), "nope") || !strings.Contains(err.Error(), "weekday") {
		t.Errorf("want both problems reported, got %v", err)
	}
}

func TestSaveConfigAtomicAndKeepsOldOnInvalid(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "etc", "config.json")
	c, err := ParseConfig([]byte(validConfig))
	if err != nil {
		t.Fatal(err)
	}
	if err := SaveConfig(path, c); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	back, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if back.Rules[0].LimitMin.Weekday != 120 {
		t.Errorf("round trip lost data: %+v", back.Rules[0])
	}
	before, _ := os.ReadFile(path)

	c.Rules[0].Group = "nope"
	if err := SaveConfig(path, c); err == nil {
		t.Fatal("SaveConfig accepted an invalid config")
	}
	after, _ := os.ReadFile(path)
	if string(before) != string(after) {
		t.Error("invalid save modified the existing file")
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	if len(entries) != 1 {
		t.Errorf("temp files left behind: %v", entries)
	}
}

func TestParseConfigBlockAlways(t *testing.T) {
	if c, err := ParseConfig([]byte(validConfig)); err != nil || c.Rules[0].Always() {
		t.Fatalf("a rule with a limit is not always in force: %v", err)
	}
	// a block rule without limits and windows blocks its targets all the time
	cfg := strings.Replace(validConfig, `"limit_min": {"weekday": 120, "weekend": 120},`, ``, 1)
	cfg = strings.Replace(cfg, `"windows": [{"days": ["mon","tue","wed","thu","fri","sat","sun"], "from": "07:00", "to": "22:00"}]`, `"windows": []`, 1)
	c, err := ParseConfig([]byte(cfg))
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	if r := c.Rules[0]; !r.Always() || r.Throttles() {
		t.Errorf("rule: %+v", r)
	}
}

func TestOverridesForCarriesAllowance(t *testing.T) {
	o := Overrides{Date: "2026-12-07", BonusMin: 30, BlockNow: true, AllowUntil: 1000}
	if got := o.For("2026-12-08"); got != (Overrides{Date: "2026-12-08", AllowUntil: 1000}) {
		t.Errorf("new day: %+v", got)
	}
	if !o.Allowed(999) || o.Allowed(1000) {
		t.Error("Allowed: the allowance ends at AllowUntil")
	}
}

func TestParseConfigThrottleAlways(t *testing.T) {
	// a throttle rule without limits and windows slows the devices down all the time
	cfg := strings.Replace(validConfig, `"limit_min": {"weekday": 120, "weekend": 120},`, `"action": "throttle", "throttle_kbps": {"down": 2048, "up": 512},`, 1)
	cfg = strings.Replace(cfg, `"windows": [{"days": ["mon","tue","wed","thu","fri","sat","sun"], "from": "07:00", "to": "22:00"}]`, `"windows": []`, 1)
	c, err := ParseConfig([]byte(cfg))
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	r := c.Rules[0]
	if !r.Throttles() || r.Throttle.Shape() != (router.Shape{Rate: 2048, Upstream: 512}) {
		t.Errorf("rule: %+v", r)
	}
}

func TestParseConfigAllTraffic(t *testing.T) {
	const appTargets = `{"kind": "application", "id": 28, "short": "youtube"},
      {"kind": "application", "id": 2087, "short": "youtube-kids"}`
	// "500 MB of all traffic a day, then 128 kbit/s"
	allTraffic := func(targets, action string) string {
		s := strings.Replace(validConfig, appTargets, targets, 1)
		return strings.Replace(s, `"limit_min": {"weekday": 120, "weekend": 120},`, `"limit_mb": {"weekday": 500, "weekend": 500}, `+action, 1)
	}
	const throttle = `"action": "throttle", "throttle_kbps": {"down": 128},`

	c, err := ParseConfig([]byte(allTraffic(`{"kind": "host"}`, throttle)))
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	if r := c.Rules[0]; !r.AllTraffic() || !r.Throttles() || r.Targets[0].RouterTarget() != (router.Target{Kind: router.KindHost}) {
		t.Errorf("rule: %+v", r)
	}

	tests := []struct {
		name, cfg, wantErr string
	}{
		{"with applications", allTraffic(`{"kind": "host"}, {"kind": "application", "id": 28, "short": "youtube"}`, throttle), "уберите их из правила"},
		{"block action", allTraffic(`{"kind": "host"}`, ``), `только действие "throttle"`},
		{"explicit block action", allTraffic(`{"kind": "host"}`, `"action": "block",`), `только действие "throttle"`},
		{"id or short", allTraffic(`{"kind": "host", "id": 1, "short": "all"}`, throttle), "не бывает id, short и group"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParseConfig([]byte(tt.cfg))
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("err = %v, want containing %q", err, tt.wantErr)
			}
		})
	}
}

const workHours = `{"days": ["mon","tue","wed","thu","fri"], "from": "09:00", "to": "18:00"}`

func withQoS(s, entries string) string {
	return strings.Replace(s, `"version": 1`, `"version": 1, "qos": [`+entries+`]`, 1)
}

func TestParseConfigQoS(t *testing.T) {
	c, err := ParseConfig([]byte(withQoS(validConfig, `{"category": "streaming", "priority": 7, "enabled": true, "windows": [`+workHours+`]}`)))
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	if len(c.QoS) != 1 || c.QoS[0].Category != "streaming" || c.QoS[0].Priority != 7 || !c.QoS[0].Enabled || len(c.QoS[0].Windows) != 1 {
		t.Errorf("qos: %+v", c.QoS)
	}
}

func TestEnsureConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "etc", "appquota", "config.json")
	created, err := EnsureConfig(path)
	if err != nil || !created {
		t.Fatalf("EnsureConfig on a new installation = %v, %v; want created", created, err)
	}
	c, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("created config does not load: %v", err)
	}
	if c.Mode != ModeDryRun || !c.Enabled || len(c.Groups) != 0 || len(c.Rules) != 0 {
		t.Errorf("created config = %+v, want empty, enabled, dry-run", c)
	}

	c.Mode = ModeRun
	if err := SaveConfig(path, c); err != nil {
		t.Fatal(err)
	}
	if created, err := EnsureConfig(path); err != nil || created {
		t.Fatalf("EnsureConfig over an existing config = %v, %v; want untouched", created, err)
	}
	if c, _ := LoadConfig(path); c.Mode != ModeRun {
		t.Errorf("existing config overwritten: mode %q", c.Mode)
	}
}

func TestValidateActiveWindows(t *testing.T) {
	night := []Window{{Days: []string{"mon"}, From: "23:00", To: "07:00"}}
	tests := []struct {
		name string
		edit func(*Rule)
		want string // "" = valid
	}{
		{"alone", func(r *Rule) { r.LimitMin, r.LimitMB, r.Windows = nil, nil, nil }, ""},
		{"with a limit", func(r *Rule) { r.LimitMin, r.Windows = &Limits{Weekday: 10}, nil }, "active_windows нельзя сочетать"},
		{"with allowed hours", func(r *Rule) { r.LimitMin, r.LimitMB, r.Windows = nil, nil, night }, "active_windows нельзя сочетать"},
		{"bad time", func(r *Rule) {
			r.LimitMin, r.LimitMB, r.Windows = nil, nil, nil
			r.ActiveWindows = []Window{{Days: []string{"mon"}, From: "25:00", To: "07:00"}}
		}, "active_windows[0]: from должно быть HH:MM"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, err := ParseConfig([]byte(validConfig))
			if err != nil {
				t.Fatal(err)
			}
			c.Rules[0].ActiveWindows = night
			tt.edit(&c.Rules[0])
			err = c.Validate()
			if tt.want == "" && err != nil || tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)) {
				t.Errorf("err = %v, want %q", err, tt.want)
			}
		})
	}
}

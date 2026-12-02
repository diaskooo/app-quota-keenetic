package service

import (
	"context"
	"errors"
	"io"
	"log"
	"path/filepath"
	"sort"
	"strconv"
	"testing"
	"time"

	"github.com/diaskooo/app-quota-keenetic/internal/router"
)

const pc = "00:00:5e:00:53:01"

var (
	trafficNow   = time.Date(2026, 12, 1, 16, 0, 30, 0, zone)
	appYT        = router.Target{Kind: router.KindApplication, ID: 28}
	appPin       = router.Target{Kind: router.KindApplication, ID: 89}
	appWA        = router.Target{Kind: router.KindApplication, ID: 438}
	grpSocial    = router.Target{Kind: router.KindGroup, ID: 2069}
	grpStreaming = router.Target{Kind: router.KindGroup, ID: 2056}
)

const trafficUptime = 10000.0

// ago returns the rrd stamp of a bucket `d` before trafficNow.
func ago(d time.Duration) float64 { return trafficUptime - d.Seconds() }

func newTrafficService(t *testing.T, f *router.Fake) *Service {
	t.Helper()
	dir := t.TempDir()
	svc, err := New(Options{Router: f, Config: testConfig(t, tablet), Now: func() time.Time { return trafficNow },
		Paths: Paths{Config: filepath.Join(dir, "c.json"), State: filepath.Join(dir, "s.json"), History: filepath.Join(dir, "h.json")},
		Log:   log.New(io.Discard, "", 0)})
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

func trafficFake() *router.Fake {
	f := router.NewFake()
	f.St.Uptime, f.St.Synced = trafficUptime, true
	f.St.Present = map[string]map[router.Target]bool{
		tablet: {appYT: true, appPin: true, grpSocial: true},
		phone:  {appYT: true},
	}
	f.HostList = []router.Host{{MAC: tablet, Name: "TAB-01"}, {MAC: phone, Name: "Телефон"}, {MAC: pc, Name: "home pc"}}
	f.Items = []router.CatalogItem{
		{Kind: router.KindApplication, ID: 28, Short: "youtube", Long: "YouTube", Group: "Streaming"},
		{Kind: router.KindApplication, ID: 89, Short: "pinterest", Long: "Pinterest (encrypted)", Group: "Social", GroupID: 2069},
		{Kind: router.KindApplication, ID: 438, Short: "whatsapp", Long: "WhatsApp (application) (chat)", Group: "Messaging"},
		{Kind: router.KindGroup, ID: 2069, Short: "social", Long: "Social"},
		{Kind: router.KindGroup, ID: 2056, Short: "streaming", Long: "Streaming"},
	}
	return f
}

func queried(f *router.Fake) []string {
	var out []string
	for _, batch := range f.Calls {
		for _, q := range batch {
			out = append(out, q.MAC+" "+targetKey(q.Target))
		}
	}
	sort.Strings(out)
	return out
}

func seriesByKey(tr Traffic) map[string]TrafficSeries {
	out := map[string]TrafficSeries{}
	for _, s := range tr.Series {
		out[s.Key] = s
	}
	return out
}

func TestTrafficByAppQueriesOnlySeenPairs(t *testing.T) {
	f := trafficFake()
	q := func(mac string, tg router.Target) router.Query { return router.Query{MAC: mac, Target: tg, Detail: 1} }
	f.Data[q(tablet, appYT)] = []router.Point{{Uptime: ago(2 * time.Minute), Bytes: 1000}, {Uptime: ago(90 * time.Minute), Bytes: 7}}
	f.Data[q(phone, appYT)] = []router.Point{{Uptime: ago(2 * time.Minute), Bytes: 500}}
	f.Data[q(tablet, appPin)] = []router.Point{{Uptime: ago(10 * time.Minute), Bytes: 300}}
	f.Data[q(pc, appWA)] = []router.Point{{Uptime: ago(30 * time.Minute), Bytes: 40}}
	svc := newTrafficService(t, f)
	// pc left the host list 30 min ago (still in range); phone's WhatsApp is older than the range
	svc.st.Seen = map[string]map[string]int64{
		pc:    {targetKey(appWA): trafficNow.Add(-30 * time.Minute).Unix()},
		phone: {targetKey(appWA): trafficNow.Add(-5 * time.Hour).Unix()},
	}

	tr, err := svc.Traffic(context.Background(), TrafficQuery{By: ByApp, Range: "1h"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{pc + " application/438", tablet + " application/28", tablet + " application/89", phone + " application/28"}
	if got := queried(f); !equalStrings(got, want) {
		t.Errorf("queries:\n got %v\nwant %v", got, want)
	}
	if tr.Step != 60 || tr.Total != 1840 {
		t.Errorf("step=%d total=%d, want 60 and 1840 (the 90-min-old point is outside the hour)", tr.Step, tr.Total)
	}
	got := seriesByKey(tr)
	yt := got["application/28"]
	if yt.Total != 1500 || yt.Name != "YouTube" || yt.Sub != "Streaming" {
		t.Errorf("youtube: %+v", yt)
	}
	if tr.Series[0].Key != "application/28" {
		t.Errorf("series not sorted by total: first %s", tr.Series[0].Key)
	}
	if p := got["application/89"]; p.Name != "Pinterest" || p.Values[len(p.Values)-1-10] != 300 {
		t.Errorf("pinterest name/bin: %q, bins %v", p.Name, p.Values)
	}
	if w := got["application/438"]; w.Name != "WhatsApp" {
		t.Errorf("whatsapp name %q", w.Name)
	}
	// rows: one per (device, application) with traffic in range, largest first
	var rows []string
	for _, r := range tr.Rows {
		rows = append(rows, r.HostName+" "+r.Name+" "+itoa64(r.Total))
	}
	if want := []string{"TAB-01 YouTube 1000", "Телефон YouTube 500", "TAB-01 Pinterest 300", "home pc WhatsApp 40"}; !equalStrings(rows, want) {
		t.Errorf("rows:\n got %v\nwant %v", rows, want)
	}
	if len(tr.Hosts) != 3 || tr.Hosts[0].Name != "home pc" || len(tr.Apps) != 3 {
		t.Errorf("filter options: hosts %+v apps %+v", tr.Hosts, tr.Apps)
	}
}

func TestTrafficByHostForOneApp(t *testing.T) {
	f := trafficFake()
	f.Data[router.Query{MAC: tablet, Target: appYT, Detail: 2}] = []router.Point{{Uptime: ago(time.Hour), Bytes: 9000}}
	f.Data[router.Query{MAC: phone, Target: appYT, Detail: 2}] = []router.Point{{Uptime: ago(time.Hour), Bytes: 1000}}
	tr, err := newTrafficService(t, f).Traffic(context.Background(), TrafficQuery{By: ByHost, App: 28, Range: "3h"})
	if err != nil {
		t.Fatal(err)
	}
	if got := queried(f); !equalStrings(got, []string{tablet + " application/28", phone + " application/28"}) {
		t.Errorf("queries %v", got)
	}
	if len(tr.Series) != 2 || tr.Series[0].Key != tablet || tr.Series[0].Name != "TAB-01" || tr.Series[1].Total != 1000 {
		t.Errorf("series %+v", tr.Series)
	}
}

func TestTrafficOneHostByGroup(t *testing.T) {
	f := trafficFake()
	f.Data[router.Query{MAC: tablet, Target: grpSocial, Detail: 3}] = []router.Point{{Uptime: ago(3 * time.Hour), Bytes: 77}}
	tr, err := newTrafficService(t, f).Traffic(context.Background(), TrafficQuery{MAC: "02:00:00:00:0A:01", By: ByGroup, Range: "1d"})
	if err != nil {
		t.Fatal(err)
	}
	if got := queried(f); !equalStrings(got, []string{tablet + " group/2069"}) {
		t.Errorf("queries %v", got)
	}
	if len(tr.Series) != 1 || tr.Series[0].Name != "Social" || tr.Total != 77 {
		t.Errorf("series %+v", tr.Series)
	}
}

func TestTrafficFilterByCategory(t *testing.T) {
	f := trafficFake()
	f.St.Present[tablet][grpStreaming] = true
	f.Data[router.Query{MAC: tablet, Target: appPin, Detail: 1}] = []router.Point{{Uptime: ago(time.Minute), Bytes: 300}}
	f.Data[router.Query{MAC: tablet, Target: grpSocial, Detail: 1}] = []router.Point{{Uptime: ago(time.Minute), Bytes: 350}}
	svc := newTrafficService(t, f)

	// applications of one category: YouTube (another category) is not even queried
	tr, err := svc.Traffic(context.Background(), TrafficQuery{By: ByApp, Group: 2069, Range: "1h"})
	if err != nil {
		t.Fatal(err)
	}
	if got := queried(f); !equalStrings(got, []string{tablet + " application/89"}) {
		t.Errorf("queries %v", got)
	}
	if len(tr.Series) != 1 || tr.Series[0].Key != "application/89" {
		t.Errorf("series %+v", tr.Series)
	}
	// options: every category seen, applications carry their category for the client-side narrowing
	var groups []string
	for _, g := range tr.Groups {
		groups = append(groups, g.ID+" "+g.Name)
	}
	if !equalStrings(groups, []string{"2069 Social", "2056 Streaming"}) {
		t.Errorf("group options %v", groups)
	}
	appGroup := map[string]string{}
	for _, a := range tr.Apps {
		appGroup[a.ID] = a.Group
	}
	if appGroup["89"] != "2069" || appGroup["28"] != "" {
		t.Errorf("app options' groups %v (YouTube has no catalog group id in this fixture)", appGroup)
	}

	// breakdown by category: just the chosen one
	f.Calls = nil
	tr, err = svc.Traffic(context.Background(), TrafficQuery{By: ByGroup, Group: 2069, Range: "1h"})
	if err != nil {
		t.Fatal(err)
	}
	if got := queried(f); !equalStrings(got, []string{tablet + " group/2069"}) {
		t.Errorf("queries %v", got)
	}
	if tr.Total != 350 {
		t.Errorf("total %d, want 350", tr.Total)
	}
}

func TestTrafficFoldsTailIntoOther(t *testing.T) {
	f := trafficFake()
	f.St.Present = map[string]map[router.Target]bool{tablet: {}}
	for id := 1; id <= 9; id++ {
		tg := router.Target{Kind: router.KindApplication, ID: id}
		f.St.Present[tablet][tg] = true
		f.Data[router.Query{MAC: tablet, Target: tg, Detail: 1}] = []router.Point{{Uptime: ago(time.Minute), Bytes: int64(100 * id)}}
	}
	tr, err := newTrafficService(t, f).Traffic(context.Background(), TrafficQuery{By: ByApp, Range: "1h"})
	if err != nil {
		t.Fatal(err)
	}
	if len(tr.Series) != TrafficTop+1 {
		t.Fatalf("%d series, want %d", len(tr.Series), TrafficTop+1)
	}
	other := tr.Series[TrafficTop]
	if other.Key != OtherKey || other.Total != 300 || other.Name != "Другие (2)" || tr.Total != 4500 {
		t.Errorf("other %+v total %d", other, tr.Total)
	}
	// rows keep their own application; folded ones point at the "other" layer
	last := tr.Rows[len(tr.Rows)-1]
	if len(tr.Rows) != 9 || last.Key != "application/1" || last.Series != OtherKey || tr.Rows[0].Series != "application/9" {
		t.Errorf("rows %+v", tr.Rows)
	}
}

func TestTrafficErrors(t *testing.T) {
	f := trafficFake()
	svc := newTrafficService(t, f)
	for _, q := range []TrafficQuery{
		{By: ByApp, Range: "2h"},
		{By: "os", Range: "1h"},
		{By: ByGroup, App: 28, Range: "1h"},
	} {
		if _, err := svc.Traffic(context.Background(), q); !errors.Is(err, ErrBadTrafficQuery) {
			t.Errorf("%+v: err %v, want ErrBadTrafficQuery", q, err)
		}
	}
	f.St.Synced = false
	if _, err := svc.Traffic(context.Background(), TrafficQuery{By: ByApp, Range: "1h"}); err == nil || errors.Is(err, ErrBadTrafficQuery) {
		t.Errorf("unsynced clock: err %v", err)
	}
	if len(f.Calls) != 0 {
		t.Errorf("no rrd queries expected, got %v", f.Calls)
	}
}

func itoa64(n int64) string { return strconv.FormatInt(n, 10) }

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

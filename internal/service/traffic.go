package service

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/diaskooo/app-quota-keenetic/internal/router"
)

// Traffic breakdowns (TrafficQuery.By).
const (
	ByApp   = "app"   // one series per application
	ByGroup = "group" // one series per application group (category)
	ByHost  = "host"  // one series per device
)

// TrafficRanges maps a range name to the rrd detail that covers it with 64 buckets.
var TrafficRanges = map[string]int{"3m": 0, "1h": 1, "3h": 2, "1d": 3}

const (
	// TrafficTop is how many series a breakdown shows; the rest fold into "other" (fixed categorical slots).
	TrafficTop = 7
	// maxTrafficQueries caps the rrd queries of one chart; the most recently active (host, target) pairs win.
	maxTrafficQueries = 480
	// trafficBatch is the number of rrd queries per RCI request (keeps each answer and its parse small).
	trafficBatch = 120
	trafficBins  = 64
	OtherKey     = "other"
)

// ErrBadTrafficQuery wraps invalid traffic query parameters.
var ErrBadTrafficQuery = errors.New("неверный запрос трафика")

// TrafficQuery selects what the traffic chart shows. Empty MAC = all devices, App 0 = all applications,
// Group 0 = all categories. Group narrows applications to those of the category (by the catalog) and, in the
// breakdown by category, selects that one category.
type TrafficQuery struct {
	MAC   string
	App   int
	Group int
	By    string
	Range string
}

// TrafficSeries is one stacked layer of the chart: bytes per bin, oldest first.
type TrafficSeries struct {
	Key    string  `json:"key"` // "app/89", "group/2056", a MAC, or "other"
	Name   string  `json:"name"`
	Sub    string  `json:"sub,omitempty"` // application: its group; device: its MAC
	Total  int64   `json:"total"`
	Values []int64 `json:"values"`
}

// TrafficOption is a choice for the device, application or category filter.
type TrafficOption struct {
	ID    string `json:"id"` // MAC, application or category id
	Name  string `json:"name"`
	Sub   string `json:"sub,omitempty"`
	Group string `json:"group,omitempty"` // application: its category id, when the catalog is available
}

// Traffic is the chart data: bins of Step seconds starting at Start (unix seconds), the last one still filling.
type Traffic struct {
	Range     string          `json:"range"`
	By        string          `json:"by"`
	Step      int             `json:"step"`
	Start     int64           `json:"start"`
	Now       int64           `json:"now"`
	Total     int64           `json:"total"`
	Series    []TrafficSeries `json:"series"`
	Hosts     []TrafficOption `json:"hosts"`
	Apps      []TrafficOption `json:"apps"`
	Groups    []TrafficOption `json:"groups"`
	Truncated bool            `json:"truncated,omitempty"` // too many pairs: the least recently active were skipped
	Failed    int             `json:"failed,omitempty"`    // rrd queries that failed (their traffic is missing)
	// Rows is the traffic of every (device, application or group) pair, largest first.
	Rows []TrafficRow `json:"rows"`
}

// TrafficRow is one device's traffic of one application (or group) within the range.
type TrafficRow struct {
	Key      string `json:"key"` // "application/89" or "group/2056"
	Name     string `json:"name"`
	Sub      string `json:"sub,omitempty"`
	MAC      string `json:"mac"`
	HostName string `json:"host_name"`
	Series   string `json:"series"` // key of the chart layer the row is part of ("other" when folded)
	Total    int64  `json:"total"`
}

type trafficPair struct {
	mac  string
	t    router.Target
	seen int64
}

// Traffic reads the rrd history of the (device, application) pairs the router saw within the range and
// sums it per application, group or device. Only pairs seen on the host are queried: a query for an
// absent pair is an error line in the router's system log.
func (s *Service) Traffic(ctx context.Context, q TrafficQuery) (Traffic, error) {
	detail, ok := TrafficRanges[q.Range]
	if !ok {
		return Traffic{}, fmt.Errorf("%w: range: одно из 3m, 1h, 3h, 1d", ErrBadTrafficQuery)
	}
	switch q.By {
	case ByApp, ByHost:
	case ByGroup:
		if q.App != 0 {
			return Traffic{}, fmt.Errorf("%w: разбивка по категориям не сочетается с выбранным приложением", ErrBadTrafficQuery)
		}
	default:
		return Traffic{}, fmt.Errorf("%w: by: одно из app, group, host", ErrBadTrafficQuery)
	}
	q.MAC = strings.ToLower(q.MAC)

	ctx, cancel := context.WithTimeout(ctx, cycleTimeout)
	defer cancel()
	rs, err := s.r.State(ctx)
	if err != nil {
		return Traffic{}, fmt.Errorf("состояние роутера: %w", err)
	}
	now := s.now()
	if !rs.Synced {
		return Traffic{}, errors.New("часы роутера ещё не синхронизированы — время трафика неизвестно")
	}
	step := router.StepSeconds(router.KindApplication, detail) // NTCE rrd
	stepS := int64(step)
	end := (now.Unix()/stepS + 1) * stepS // the bin holding "now" is the last one
	out := Traffic{Range: q.Range, By: q.By, Step: int(stepS), Start: end - trafficBins*stepS, Now: now.Unix(),
		Series: []TrafficSeries{}, Hosts: []TrafficOption{}, Apps: []TrafficOption{}, Groups: []TrafficOption{}, Rows: []TrafficRow{}}

	kind := router.KindApplication
	if q.By == ByGroup {
		kind = router.KindGroup
	}
	since := out.Start - int64(s.pollInterval().Seconds()) // Seen is refreshed once per poll
	pairs := s.trafficPairs(rs.Present, now.Unix(), since)

	want := map[router.Target]bool{}
	for _, p := range pairs {
		want[p.t] = true
	}
	names := s.trafficNames(ctx, want)
	hostNames := map[string]string{}
	if list, err := s.r.Hosts(ctx); err == nil {
		for _, h := range list {
			hostNames[strings.ToLower(h.MAC)] = h.Name
		}
	}

	// filter options come from all pairs, independent of the current filter
	hostOpt, appOpt, groupOpt := map[string]bool{}, map[int]bool{}, map[int]bool{}
	for _, p := range pairs {
		if p.t.Kind == router.KindGroup {
			if !groupOpt[p.t.ID] {
				groupOpt[p.t.ID] = true
				out.Groups = append(out.Groups, TrafficOption{ID: strconv.Itoa(p.t.ID), Name: names.of(p.t).name})
			}
			continue
		}
		if !hostOpt[p.mac] {
			hostOpt[p.mac] = true
			out.Hosts = append(out.Hosts, TrafficOption{ID: p.mac, Name: orDefault(hostNames[p.mac], p.mac), Sub: p.mac})
		}
		if !appOpt[p.t.ID] {
			appOpt[p.t.ID] = true
			n := names.of(p.t)
			opt := TrafficOption{ID: strconv.Itoa(p.t.ID), Name: n.name, Sub: n.sub}
			if n.group != 0 {
				opt.Group = strconv.Itoa(n.group)
			}
			out.Apps = append(out.Apps, opt)
		}
	}
	byName := func(o []TrafficOption) {
		sort.Slice(o, func(i, j int) bool { return strings.ToLower(o[i].Name) < strings.ToLower(o[j].Name) })
	}
	byName(out.Hosts)
	byName(out.Apps)
	byName(out.Groups)

	inGroup := func(t router.Target) bool {
		switch {
		case q.Group == 0:
			return true
		case t.Kind == router.KindGroup:
			return t.ID == q.Group
		default:
			return names.of(t).group == q.Group
		}
	}
	var sel []trafficPair
	for _, p := range pairs {
		if p.t.Kind != kind || (q.MAC != "" && p.mac != q.MAC) || (q.App != 0 && p.t.ID != q.App) || !inGroup(p.t) {
			continue
		}
		sel = append(sel, p)
	}
	if len(sel) > maxTrafficQueries {
		sort.Slice(sel, func(i, j int) bool { return sel[i].seen > sel[j].seen })
		sel, out.Truncated = sel[:maxTrafficQueries], true
	}
	if len(sel) == 0 {
		return out, nil
	}
	qs := make([]router.Query, len(sel))
	for i, p := range sel {
		qs[i] = router.Query{MAC: p.mac, Target: p.t, Detail: detail}
	}
	var series []router.Series
	for i := 0; i < len(qs); i += trafficBatch {
		part, err := s.r.Series(ctx, qs[i:min(i+trafficBatch, len(qs))])
		if err != nil {
			return Traffic{}, fmt.Errorf("история трафика: %w", err)
		}
		series = append(series, part...)
	}

	layers := map[string]*TrafficSeries{}
	for _, sr := range series {
		if sr.Err != nil {
			out.Failed++
			continue
		}
		key := targetKey(sr.Query.Target)
		if q.By == ByHost {
			key = sr.Query.MAC
		}
		n := names.of(sr.Query.Target)
		row := TrafficRow{Key: targetKey(sr.Query.Target), Name: n.name, Sub: n.sub, MAC: sr.Query.MAC,
			HostName: orDefault(hostNames[sr.Query.MAC], sr.Query.MAC), Series: key}
		for _, p := range sr.Points {
			// point stamps are router uptimes; map them to wall time through the current uptime
			at := now.Unix() - int64(math.Round(rs.Uptime-p.Uptime))
			bin := (at - out.Start) / stepS
			if at < out.Start || bin >= trafficBins || p.Bytes <= 0 {
				continue
			}
			l := layers[key]
			if l == nil {
				l = &TrafficSeries{Key: key, Values: make([]int64, trafficBins)}
				if q.By == ByHost {
					l.Name, l.Sub = row.HostName, key
				} else {
					l.Name, l.Sub = n.name, n.sub
				}
				layers[key] = l
			}
			l.Values[bin] += p.Bytes
			l.Total += p.Bytes
			row.Total += p.Bytes
		}
		if row.Total > 0 {
			out.Rows = append(out.Rows, row)
		}
	}
	if out.Failed == len(series) {
		return Traffic{}, fmt.Errorf("история трафика: все %d запросов к роутеру завершились ошибкой", out.Failed)
	}

	all := make([]TrafficSeries, 0, len(layers))
	for _, l := range layers {
		all = append(all, *l)
		out.Total += l.Total
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].Total != all[j].Total {
			return all[i].Total > all[j].Total
		}
		return all[i].Key < all[j].Key
	})
	if len(all) > TrafficTop {
		other := TrafficSeries{Key: OtherKey, Name: fmt.Sprintf("Другие (%d)", len(all)-TrafficTop), Values: make([]int64, trafficBins)}
		for _, l := range all[TrafficTop:] {
			for i, v := range l.Values {
				other.Values[i] += v
			}
			other.Total += l.Total
		}
		all = append(all[:TrafficTop], other)
	}
	out.Series = all
	shown := map[string]bool{}
	for _, l := range all {
		shown[l.Key] = true
	}
	for i := range out.Rows {
		if !shown[out.Rows[i].Series] {
			out.Rows[i].Series = OtherKey
		}
	}
	sort.Slice(out.Rows, func(i, j int) bool {
		a, b := out.Rows[i], out.Rows[j]
		if a.Total != b.Total {
			return a.Total > b.Total
		}
		return a.MAC+a.Key < b.MAC+b.Key
	})
	return out, nil
}

// trafficPairs lists the (host, target) pairs present now or seen since `since` (unix seconds).
func (s *Service) trafficPairs(present map[string]map[router.Target]bool, now, since int64) []trafficPair {
	idx := map[string]int{}
	var out []trafficPair
	add := func(mac string, t router.Target, seen int64) {
		k := mac + "|" + targetKey(t)
		if i, ok := idx[k]; ok {
			out[i].seen = max(out[i].seen, seen)
			return
		}
		idx[k] = len(out)
		out = append(out, trafficPair{mac: mac, t: t, seen: seen})
	}
	for mac, ts := range present {
		for t := range ts {
			add(mac, t, now)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for mac, m := range s.st.Seen {
		for k, ts := range m {
			if ts < since {
				continue
			}
			if t, ok := parseTargetKey(k); ok {
				add(mac, t, ts)
			}
		}
	}
	return out
}

func parseTargetKey(k string) (router.Target, bool) {
	kind, id, ok := strings.Cut(k, "/")
	n, err := strconv.Atoi(id)
	if !ok || err != nil || (kind != string(router.KindApplication) && kind != string(router.KindGroup)) {
		return router.Target{}, false
	}
	return router.Target{Kind: router.TargetKind(kind), ID: n}, true
}

type itemName struct {
	name, sub string
	group     int // application: catalog category id
}

type trafficNameIndex map[router.Target]itemName

func (n trafficNameIndex) of(t router.Target) itemName {
	if x, ok := n[t]; ok {
		return x
	}
	if t.Kind == router.KindGroup {
		return itemName{name: fmt.Sprintf("Категория %d", t.ID)}
	}
	return itemName{name: fmt.Sprintf("Приложение %d", t.ID)}
}

// trafficNames looks up catalog names of the wanted targets; without the catalog the chart still works
// with numeric names.
func (s *Service) trafficNames(ctx context.Context, want map[router.Target]bool) trafficNameIndex {
	out := trafficNameIndex{}
	items, err := s.catalogItems(ctx)
	if err != nil {
		s.log.Printf("трафик: %v", err)
		return out
	}
	for _, it := range items {
		t := router.Target{Kind: it.Kind, ID: it.ID}
		if want[t] {
			out[t] = itemName{name: displayName(it), sub: it.Group, group: it.GroupID}
		}
	}
	return out
}

// displayName drops classifier remarks: "TikTok (encrypted)" -> "TikTok".
func displayName(it router.CatalogItem) string {
	name := it.Long
	if i := strings.Index(name, " ("); i > 0 {
		name = name[:i]
	}
	if name == "" {
		name = it.Short
	}
	return name
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

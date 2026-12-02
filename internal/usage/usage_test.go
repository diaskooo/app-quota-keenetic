package usage

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/diaskooo/app-quota-keenetic/internal/router"
)

const (
	thr     = 512 * 1024
	mac1    = "02:00:00:00:0a:01"
	mac2    = "02:00:00:00:0a:e1"
	yt      = 28
	ytKids  = 2087
	boot    = int64(1_800_000_000) // router boot, unix seconds (multiple of 60)
	minuteS = 60.0
)

// series builds a detail-1 series for one target whose bucket i (0 = newest) is stamped at
// newest - i*60 and carries bytes[i].
func series(mac string, app int, newest float64, bytes ...int64) router.Series {
	s := router.Series{Query: router.Query{MAC: mac, Target: router.Target{Kind: router.KindApplication, ID: app}, Detail: 1}}
	for i, b := range bytes {
		s.Points = append(s.Points, router.Point{Uptime: newest - float64(i)*minuteS, Bytes: b})
	}
	return s
}

func missing(mac string, app int) router.Series {
	return router.Series{Query: router.Query{MAC: mac, Target: router.Target{Kind: router.KindApplication, ID: app}, Detail: 1}, Missing: true}
}

// in builds an Input at router uptime `up` (now = boot + up).
func in(mac string, up float64, ss ...router.Series) Input {
	return Input{Rule: "youtube", MAC: mac, Threshold: thr, Detail: 1, Series: ss, UptimeNow: up, NowEpoch: boot + int64(up)}
}

func minuteAt(uptime float64) Minute { return Minute((boot + int64(uptime)) / 60) }

func TestIngestCountsOnlyClosedBucketsAboveThreshold(t *testing.T) {
	l := NewLedger()
	// newest bucket stamped 600 at uptime 630: still open (needs uptime >= 660) -> ignored.
	// buckets 540, 480: active; 420: below threshold (pause); 360: exactly threshold -> active.
	got := l.Ingest(in(mac1, 630, series(mac1, yt, 600, 4_000_000, 3_000_000, 2_000_000, 100_000, thr)))
	if got != 3 {
		t.Fatalf("added = %d, want 3", got)
	}
	for _, up := range []float64{540, 480, 360} {
		if _, ok := l.Rule["youtube"][minuteAt(up)]; !ok {
			t.Errorf("minute at uptime %v missing", up)
		}
	}
	if _, ok := l.Rule["youtube"][minuteAt(420)]; ok {
		t.Error("paused minute (below threshold) counted")
	}
	if _, ok := l.Rule["youtube"][minuteAt(600)]; ok {
		t.Error("open bucket counted")
	}
	if wm := l.Watermark("youtube", mac1); wm != 540 {
		t.Errorf("watermark = %v, want 540 (newest closed bucket)", wm)
	}
}

func TestIngestSumsTargetsOfRule(t *testing.T) {
	l := NewLedger()
	// each target alone is below the threshold, together above it
	half := int64(thr/2 + 1)
	got := l.Ingest(in(mac1, 700, series(mac1, yt, 600, half), series(mac1, ytKids, 600, half)))
	if got != 1 {
		t.Errorf("added = %d, want 1 (sum of targets crosses threshold)", got)
	}
}

func TestIngestIsIdempotent(t *testing.T) {
	l := NewLedger()
	s := series(mac1, yt, 600, 4_000_000, 4_000_000)
	first := l.Ingest(in(mac1, 700, s))
	second := l.Ingest(in(mac1, 700, s))
	third := l.Ingest(in(mac1, 760, s)) // later poll, same history
	if first != 2 || second != 0 || third != 0 {
		t.Errorf("added = %d, %d, %d; want 2, 0, 0", first, second, third)
	}
	if n := len(l.Rule["youtube"]); n != 2 {
		t.Errorf("rule minutes = %d, want 2", n)
	}
}

func TestIngestAfterGapWithinHourLosesNothing(t *testing.T) {
	l := NewLedger()
	l.Ingest(in(mac1, 700, series(mac1, yt, 600, 4_000_000)))
	// next poll 50 minutes later: 50 new closed buckets, all active
	bytes := make([]int64, 51)
	for i := range bytes {
		bytes[i] = 1_000_000
	}
	got := l.Ingest(in(mac1, 700+50*60, series(mac1, yt, 600+50*60, bytes...)))
	if got != 50 { // closed horizon 3640 covers the newest stamp 3600: 50 new buckets, 600 already counted
		t.Errorf("added = %d, want 50", got)
	}
}

func TestIngestPartialFailureKeepsWatermark(t *testing.T) {
	l := NewLedger()
	failed := missing(mac1, ytKids)
	failed.Missing, failed.Err = false, errors.New("timeout")
	got := l.Ingest(in(mac1, 700, series(mac1, yt, 600, 4_000_000), failed))
	if got != 0 || l.Watermark("youtube", mac1) != 0 {
		t.Fatalf("partial batch ingested: added=%d wm=%v", got, l.Watermark("youtube", mac1))
	}
	// retry with complete data counts the minute once
	if got := l.Ingest(in(mac1, 700, series(mac1, yt, 600, 4_000_000), missing(mac1, ytKids))); got != 1 {
		t.Errorf("retry added = %d, want 1", got)
	}
}

func TestIngestAllMissingAdvancesToClosedHorizon(t *testing.T) {
	l := NewLedger()
	l.Ingest(in(mac1, 1000, missing(mac1, yt)))
	if wm := l.Watermark("youtube", mac1); wm != 940 {
		t.Errorf("watermark = %v, want 940 (uptime - step)", wm)
	}
	// no targets present at all -> same
	l2 := NewLedger()
	l2.Ingest(in(mac1, 1000))
	if wm := l2.Watermark("youtube", mac1); wm != 940 {
		t.Errorf("no series: watermark = %v, want 940", wm)
	}
}

func TestIngestUnionAcrossHostsOfGroup(t *testing.T) {
	l := NewLedger()
	// both devices watch during the same two minutes, mac2 also one minute earlier
	l.Ingest(in(mac1, 700, series(mac1, yt, 600, 4_000_000, 4_000_000)))
	l.Ingest(in(mac2, 700, series(mac2, yt, 600, 4_000_000, 4_000_000, 4_000_000)))
	if got := l.Used("youtube", minuteAt(0), minuteAt(10_000)); got != 3 {
		t.Errorf("rule used = %d, want 3 (simultaneous minutes count once)", got)
	}
	by := l.UsedByHost("youtube", minuteAt(0), minuteAt(10_000))
	if by[mac1] != 2 || by[mac2] != 3 {
		t.Errorf("per host = %v, want mac1=2 mac2=3", by)
	}
}

func TestIngestSkipsBlockedMinutes(t *testing.T) {
	l := NewLedger()
	in := in(mac1, 700, series(mac1, yt, 600, 4_000_000, 4_000_000))
	blockedM := minuteAt(600)
	in.Blocked = func(m Minute) bool { return m == blockedM }
	if got := l.Ingest(in); got != 1 {
		t.Errorf("added = %d, want 1 (blocked minute skipped)", got)
	}
}

func TestIngestCoarseBucketsEstimateMinutes(t *testing.T) {
	l := NewLedger()
	s := router.Series{Query: router.Query{MAC: mac1, Target: router.Target{Kind: router.KindApplication, ID: yt}, Detail: 2}}
	// 180 s buckets at uptime 5400 (open at 5500), 5220 (10 MB -> capped 3), 5040 (2 x thr -> 2), 4860 (below)
	for i, b := range []int64{9_000_000, 10_000_000, 2 * thr, thr - 1} {
		s.Points = append(s.Points, router.Point{Uptime: 5400 - float64(i)*180, Bytes: b})
	}
	got := l.Ingest(Input{Rule: "youtube", MAC: mac1, Threshold: thr, Detail: 2, Series: []router.Series{s}, UptimeNow: 5500, NowEpoch: boot + 5500})
	if got != 5 {
		t.Errorf("added = %d, want 5 (3 + 2)", got)
	}
	// minutes of one bucket are distinct and end at the bucket stamp
	last := minuteAt(5220)
	for k := Minute(0); k < 3; k++ {
		if _, ok := l.Rule["youtube"][last-k]; !ok {
			t.Errorf("coarse minute %d missing", last-k)
		}
	}
}

func TestIngestHostChartCoarseStep(t *testing.T) {
	// 1440 s buckets at detail 3: the newest bucket is taken a step late (1400 s after its stamp it is not yet)
	host := router.Target{Kind: router.KindHost}
	mk := func() router.Series {
		s := router.Series{Query: router.Query{MAC: mac1, Target: host, Detail: 3}}
		s.Points = []router.Point{{Uptime: 10000, Bytes: 24 * 1_000_000}, {Uptime: 8560, Bytes: 48 * 1_000_000}}
		return s
	}
	l := NewLedger()
	l.Ingest(Input{Rule: "all", MAC: mac1, Threshold: thr, Detail: 3, Series: []router.Series{mk()},
		UptimeNow: 11400, NowEpoch: boot + 11400})
	var got int64
	for _, n := range l.RuleBytes["all"] {
		got += n
	}
	if got != 48*1_000_000 {
		t.Errorf("bytes = %d, want only the closed bucket (48 MB)", got)
	}
	if wm := l.Watermark("all", mac1); wm != 8560 {
		t.Errorf("watermark = %v, want 8560", wm)
	}
	// a closed 1440 s bucket spreads over 24 minutes
	if n := len(l.Rule["all"]); n != 24 {
		t.Errorf("active minutes = %d, want 24", n)
	}
}

func TestDetailFor(t *testing.T) {
	tests := []struct {
		wm, up float64
		want   int
	}{
		{0, 5000, 1},
		{5000 - 60*30, 5000, 1},
		{5000 - 60*62, 5000, 1},
		{10000 - 60*90, 10000, 2},  // 90 min gap
		{20000 - 60*200, 20000, 3}, // 200 min gap
	}
	for _, tt := range tests {
		if got := DetailFor(tt.wm, tt.up); got != tt.want {
			t.Errorf("DetailFor(wm=%v, up=%v) = %d, want %d", tt.wm, tt.up, got, tt.want)
		}
	}
}

func TestObserveBootResetsWatermarksOnlyOnReboot(t *testing.T) {
	l := NewLedger()
	if l.ObserveBoot(boot+1000, 1000) {
		t.Error("first observation reported as reboot")
	}
	l.Ingest(in(mac1, 1000, series(mac1, yt, 900, 4_000_000)))
	if l.ObserveBoot(boot+2000+30, 2000) { // 30 s jitter
		t.Error("jitter reported as reboot")
	}
	if l.Watermark("youtube", mac1) == 0 {
		t.Fatal("watermark dropped without reboot")
	}
	// router rebooted at boot+5000; service has run longer than the new uptime (R17 case)
	if !l.ObserveBoot(boot+5000+300, 300) {
		t.Error("reboot not detected")
	}
	if l.Watermark("youtube", mac1) != 0 {
		t.Error("watermarks kept after reboot")
	}
	if l.Used("youtube", minuteAt(0), minuteAt(1_000_000)) != 1 {
		t.Error("already counted minutes lost on reboot")
	}
}

func TestObserveBootClockStepKeepsWatermarks(t *testing.T) {
	// a step forward longer than the uptime looks like a reboot after a long stop (both: the router "booted" after
	// the last observation); counting starts only after NTP sync, so such steps are not expected
	for _, step := range []int64{600, -600, -3 * 3600} {
		l := NewLedger()
		l.ObserveBoot(boot+1000, 1000)
		l.Ingest(in(mac1, 1000, series(mac1, yt, 900, 4_000_000)))
		bytes := l.UsedBytes("youtube", 0, minuteAt(1_000_000))
		// 60 s later the wall clock is stepped (NTP): the boot estimate moves, the uptime does not go back
		if l.ObserveBoot(boot+1060+step, 1060) {
			t.Errorf("step %d: clock step reported as reboot", step)
		}
		// the same rrd answer again must not be counted twice
		l.Ingest(in(mac1, 1060, series(mac1, yt, 900, 4_000_000)))
		if got := l.UsedBytes("youtube", 0, minuteAt(1_000_000)); got != bytes {
			t.Errorf("step %d: bytes %d after the step, want %d", step, got, bytes)
		}
	}
}

func TestObserveBootRebootAfterLongStop(t *testing.T) {
	// the service was stopped, the router rebooted and ran longer than before: still a reboot
	l := NewLedger()
	l.ObserveBoot(boot+1000, 1000)
	if !l.ObserveBoot(boot+100_000, 5000) {
		t.Error("reboot not detected")
	}
}

func TestPruneAndJSONRoundTrip(t *testing.T) {
	l := NewLedger()
	l.Ingest(in(mac1, 700, series(mac1, yt, 600, 4_000_000, 4_000_000, 4_000_000)))
	l.Prune(minuteAt(540))
	if got := l.Used("youtube", 0, minuteAt(1_000_000)); got != 2 {
		t.Errorf("after prune used = %d, want 2", got)
	}
	raw, err := json.Marshal(l)
	if err != nil {
		t.Fatal(err)
	}
	var back Ledger
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if back.Used("youtube", 0, minuteAt(1_000_000)) != 2 || back.Watermark("youtube", mac1) != 600 || back.BootEpoch != l.BootEpoch {
		t.Errorf("round trip mismatch: %s", raw)
	}
}

func TestIngestCountsTrafficOfEveryClosedBucket(t *testing.T) {
	l := NewLedger()
	// bytes count even below the activity threshold; the open bucket (600) waits; a second host adds up
	l.Ingest(in(mac1, 630, series(mac1, yt, 600, 9_000, 4_000_000, 100_000), series(mac1, ytKids, 600, 0, 1_000)))
	l.Ingest(in(mac2, 630, series(mac2, yt, 600, 0, 50_000)))
	day := minuteAt(0) - minuteAt(0)%SlotMinutes
	if got := l.UsedBytes("youtube", day, day+1440); got != 4_151_000 {
		t.Errorf("rule bytes = %d, want 4151000", got)
	}
	if got := l.UsedBytesByHost("youtube", day, day+1440); got[mac1] != 4_101_000 || got[mac2] != 50_000 {
		t.Errorf("host bytes = %v", got)
	}
	// idempotent: the same buckets again add nothing
	l.Ingest(in(mac1, 630, series(mac1, yt, 600, 9_000, 4_000_000, 100_000)))
	if got := l.UsedBytes("youtube", day, day+1440); got != 4_151_000 {
		t.Errorf("after re-ingest = %d, want unchanged", got)
	}
}

func TestIngestSkipsTrafficWhileBlocked(t *testing.T) {
	l := NewLedger()
	blockedAt := minuteAt(540)
	input := in(mac1, 630, series(mac1, yt, 600, 0, 1_000_000, 2_000_000))
	input.Blocked = func(m Minute) bool { return m == blockedAt }
	l.Ingest(input)
	day := minuteAt(0) - minuteAt(0)%SlotMinutes
	if got := l.UsedBytes("youtube", day, day+1440); got != 2_000_000 {
		t.Errorf("bytes = %d, want 2000000 (the blocked minute's 1000000 are retries, not usage)", got)
	}
}

func TestSpreadBytesOfCoarseBucket(t *testing.T) {
	tests := []struct {
		name    string
		bytes   int64
		blocked func(Minute) bool
		want    int64
	}{
		{"no blocks", 3_000, nil, 3_000},
		{"2 of 3 minutes blocked", 3_000, func(m Minute) bool { return m >= 100 && m < 102 }, 1_000},
		{"all blocked", 3_000, func(Minute) bool { return true }, 0},
		{"remainder kept", 3_001, nil, 3_001},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l := NewLedger()
			l.spreadBytes("r", mac1, 102, 3, tt.bytes, tt.blocked) // minutes 100..102
			if got := l.UsedBytes("r", 0, 1_000_000); got != tt.want {
				t.Errorf("bytes = %d, want %d", got, tt.want)
			}
		})
	}
}

// A 24-minute bucket (detail 3) across midnight: each day gets the share of its minutes, the next day's quota is
// not charged with the traffic of the evening before.
func TestIngestCoarseBucketAcrossMidnight(t *testing.T) {
	host := router.Target{Kind: router.KindHost}
	// the bucket's minutes (stamped as in Ingest: the last one is its end) are 6 of the new day and 18 of the day
	// before
	midnight := (boot/86400 + 1) * 86400
	end := float64(midnight-boot) + 5*60
	s := router.Series{Query: router.Query{MAC: mac1, Target: host, Detail: 3},
		Points: []router.Point{{Uptime: end, Bytes: 24_000_000}}}
	l := NewLedger()
	l.Ingest(Input{Rule: "all", MAC: mac1, Threshold: thr, Detail: 3, Series: []router.Series{s},
		UptimeNow: end + 1440, NowEpoch: boot + int64(end) + 1440})
	day := Minute(midnight / 60)
	if before, after := l.UsedBytes("all", day-1440, day), l.UsedBytes("all", day, day+1440); before != 18_000_000 || after != 6_000_000 {
		t.Errorf("before midnight %d, after %d, want 18000000 and 6000000", before, after)
	}
}

func TestByteLogSlotsAndPrune(t *testing.T) {
	l := NewLedger()
	l.addBytes("r", mac1, 1000, 5)  // slot 990
	l.addBytes("r", mac1, 1004, 7)  // slot 990
	l.addBytes("r", mac1, 1005, 11) // slot 1005
	if got := l.RuleBytes["r"]; len(got) != 2 || got[990] != 12 || got[1005] != 11 {
		t.Fatalf("slots = %v", got)
	}
	if got := l.UsedBytes("r", 1005, 2000); got != 11 {
		t.Errorf("from the slot boundary: %d, want 11", got)
	}
	l.Prune(1005)
	if got := l.UsedBytes("r", 0, 2000); got != 11 {
		t.Errorf("after prune: %d, want 11", got)
	}
	if got := l.UsedBytesByHost("r", 0, 2000); got[mac1] != 11 {
		t.Errorf("host after prune: %v", got)
	}
	// round trip through JSON (the state file)
	raw, err := json.Marshal(l)
	if err != nil {
		t.Fatal(err)
	}
	back := &Ledger{}
	if err := json.Unmarshal(raw, back); err != nil {
		t.Fatal(err)
	}
	if got := back.UsedBytes("r", 0, 2000); got != 11 {
		t.Errorf("after JSON: %d", got)
	}
}

// After an outage of over an hour the detail gets coarser: the first coarse bucket starts before the watermark and
// holds minutes already accounted from minute buckets. They must not be counted twice (checked on the router:
// a point is stamped with the end of its bucket, detail 1 and 3 share the grid).
func TestIngestCoarserDetailCountsOnlyTheRest(t *testing.T) {
	l := NewLedger()
	// watching in (12960, 13860]: 15 active minutes of thr bytes; the service sees the first 10 at detail 1
	fine := series(mac1, yt, 13560, thr, thr, thr, thr, thr, thr, thr, thr, thr, thr, 0)
	if got := l.Ingest(in(mac1, 13620, fine)); got != 10 {
		t.Fatalf("minute buckets: added = %d, want 10", got)
	}
	if wm := l.Watermark("youtube", mac1); wm != 13560 {
		t.Fatalf("watermark = %v, want 13560", wm)
	}

	// back after 3.3 hours: detail 3, the bucket (12960, 14400] holds all 15 minutes
	up := 13560.0 + 12000
	if d := DetailFor(13560, up); d != 3 {
		t.Fatalf("detail = %d, want 3", d)
	}
	coarse := router.Series{Query: router.Query{MAC: mac1, Target: router.Target{Kind: router.KindApplication, ID: yt}, Detail: 3}}
	for stamp := 14400.0; stamp <= up-1440; stamp += 1440 { // the 1440 s grid of the minute buckets' stamps
		b := int64(0)
		if stamp == 14400 {
			b = 15 * thr
		}
		coarse.Points = append([]router.Point{{Uptime: stamp, Bytes: b}}, coarse.Points...) // newest first
	}
	in3 := in(mac1, up, coarse)
	in3.Detail = 3
	if got := l.Ingest(in3); got != 5 {
		t.Errorf("coarse bucket: added = %d, want 5 (15 active minutes, 10 already accounted)", got)
	}
	if n := l.Used("youtube", 0, minuteAt(up)+1); n != 15 {
		t.Errorf("used = %d minutes, want 15", n)
	}
	// a coarse bucket's minutes are placed back from its end, here within the part after the watermark
	if n := l.Used("youtube", minuteAt(13560)+1, minuteAt(14400)+1); n != 5 {
		t.Errorf("minutes after the watermark = %d, want 5", n)
	}
	// the rest of the bucket (14 of 24 minutes) takes its share of the bytes, not the whole bucket again
	want := int64(10*thr) + 15*thr*14/24
	if got := l.UsedBytes("youtube", 0, minuteAt(up)+1); got != want {
		t.Errorf("bytes = %d, want %d", got, want)
	}
}

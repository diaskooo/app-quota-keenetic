package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/diaskooo/app-quota-keenetic/internal/usage"
)

func TestStateRoundTripAndMissingFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	st, err := LoadState(path)
	if err != nil || st.Ledger == nil || st.Day != "" {
		t.Fatalf("missing file: st=%+v err=%v", st, err)
	}
	st.Day = "2026-11-30"
	st.Ledger.Rule["youtube"] = usage.MinuteSet{100: {}, 101: {}}
	if err := SaveState(path, st); err != nil {
		t.Fatal(err)
	}
	back, err := LoadState(path)
	if err != nil {
		t.Fatal(err)
	}
	if back.Day != "2026-11-30" || back.Ledger.Used("youtube", 0, 1000) != 2 {
		t.Errorf("round trip: %+v", back)
	}
}

func TestLoadStateCorruptIsError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	os.WriteFile(path, []byte(`{"version":1,"ledger":`), 0o644)
	if _, err := LoadState(path); err == nil || !strings.Contains(err.Error(), "decode state") {
		t.Errorf("err = %v, want decode error", err)
	}
}

func TestAppendHistoryReplacesSortsAndTrims(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.json")
	for _, d := range []string{"2026-11-28", "2026-11-30", "2026-11-29"} {
		if err := AppendHistory(path, DayRecord{Date: d, Rules: map[string]RuleDay{"youtube": {Minutes: 10}}}, 2); err != nil {
			t.Fatal(err)
		}
	}
	// replace an existing day
	if err := AppendHistory(path, DayRecord{Date: "2026-11-30", Rules: map[string]RuleDay{"youtube": {Minutes: 99}}}, 2); err != nil {
		t.Fatal(err)
	}
	h, err := LoadHistory(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(h) != 2 || h[0].Date != "2026-11-29" || h[1].Date != "2026-11-30" || h[1].Rules["youtube"].Minutes != 99 {
		t.Errorf("history = %+v", h)
	}
}

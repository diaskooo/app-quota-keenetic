package store

import "testing"

func TestAddJournalDropsOldAndCaps(t *testing.T) {
	const day = 24 * 3600
	const now = 1_800_000_000
	tests := []struct {
		name      string
		ats       []int64 // existing entries
		wantFirst int64
		wantLen   int
	}{
		{"keeps the last 7 days", []int64{now - 8*day, now - 7*day - 1, now - 7*day, now - day}, now - 7*day, 3},
		{"empty", nil, now, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			st := NewState()
			for _, at := range tt.ats {
				st.Journal = append(st.Journal, JournalEntry{At: at})
			}
			st.AddJournal(JournalEntry{At: now})
			if len(st.Journal) != tt.wantLen || st.Journal[0].At != tt.wantFirst {
				t.Errorf("len=%d first=%d, want %d entries from %d", len(st.Journal), st.Journal[0].At, tt.wantLen, tt.wantFirst)
			}
		})
	}

	st := NewState()
	for i := range journalMax + 10 {
		st.AddJournal(JournalEntry{At: now + int64(i)})
	}
	if len(st.Journal) != journalMax || st.Journal[0].At != now+10 {
		t.Errorf("cap: len=%d first=%d, want the newest %d", len(st.Journal), st.Journal[0].At, journalMax)
	}
}
